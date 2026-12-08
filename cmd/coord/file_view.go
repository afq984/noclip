package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/hub/blob"
)

var errUnknownSizeLimit = errors.New("file with unknown size exceeds the 1 MiB download limit")

type fileReader interface {
	io.Reader
	io.ReaderAt
	Stat() (os.FileInfo, error)
}

func readFile(request coordapi.FileRead) coordapi.FileContents {
	out, err := openFile(request)
	if errors.Is(err, os.ErrNotExist) {
		out.Error = "gone"
	} else if errors.Is(err, errUnknownSizeLimit) {
		out.Error, out.Reason = "too_large", err.Error()
	} else if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		out.Error, out.Reason = "unreadable", err.Error()
	}
	return out
}

func openFile(request coordapi.FileRead) (coordapi.FileContents, error) {
	file, info, err := filelink.OpenRegular(request.Path)
	if err != nil {
		return coordapi.FileContents{}, err
	}
	defer file.Close()
	if request.Offset != nil {
		return fileDownload(file, info, *request.Offset)
	}
	return filePreview(file, info, request.Path)
}

func fileDownload(file fileReader, info os.FileInfo, offset int64) (coordapi.FileContents, error) {
	out := coordapi.FileContents{Size: info.Size(), Modified: info.ModTime().UnixMilli()}
	if offset < 0 || offset > out.Size {
		return out, errors.New("download offset is outside the file")
	}
	if out.Size == 0 {
		data, err := io.ReadAll(io.LimitReader(file, coordapi.FileUnknownSizeDownloadLimit+1))
		if err != nil {
			return out, err
		}
		if len(data) > coordapi.FileUnknownSizeDownloadLimit {
			return out, errUnknownSizeLimit
		}
		out.Whole, out.Data, out.Size = true, data, int64(len(data))
	} else {
		data := make([]byte, min(int64(coordapi.FileChunkSize), out.Size-offset))
		n, err := file.ReadAt(data, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return out, err
		}
		out.Data = data[:n]
	}
	before := fileRevision(info)
	after, err := file.Stat()
	if err != nil {
		return out, err
	}
	if before != fileRevision(after) || info.Size() != after.Size() {
		return out, errors.New("file changed during download")
	}
	out.Revision = &before
	if offset == 0 && out.Size <= coordapi.FilePreviewLimit {
		out.Media, _ = blob.SniffImage(out.Data)
	}
	return out, nil
}

func fileRevision(info os.FileInfo) coordapi.FileRevision {
	stat := info.Sys().(*syscall.Stat_t)
	return coordapi.FileRevision{
		Device: uint64(stat.Dev), Inode: uint64(stat.Ino),
		ModifiedNS: info.ModTime().UnixNano(), ChangedNS: stat.Ctim.Nano(),
	}
}

func filePreview(file fileReader, info os.FileInfo, path string) (coordapi.FileContents, error) {
	out := coordapi.FileContents{Size: info.Size(), Modified: info.ModTime().UnixMilli(), Kind: "large"}
	if out.Size > coordapi.FilePreviewLimit {
		return out, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, coordapi.FilePreviewLimit+1))
	if err != nil {
		return out, err
	}
	current, err := file.Stat()
	if err != nil {
		return out, err
	}
	out.Size = current.Size()
	if out.Size == 0 && info.Size() == 0 {
		out.Size = int64(len(data))
	}
	out.Modified = current.ModTime().UnixMilli()
	if out.Size > coordapi.FilePreviewLimit || len(data) > coordapi.FilePreviewLimit {
		return out, nil
	}
	if media, _ := blob.SniffImage(data); media != "" {
		out.Kind, out.Media = "image", media
	} else if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || svg(data, path) {
		out.Kind = "binary"
	} else {
		out.Kind, out.Data = "text", data
	}
	return out, nil
}

func svg(data []byte, path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".svg", ".svgz":
		return true
	}
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if len(data) == 0 || data[0] != '<' {
		return false
	}
	reader := xml.NewDecoder(bytes.NewReader(data))
	for {
		token, err := reader.Token()
		if err != nil {
			return false
		}
		if root, ok := token.(xml.StartElement); ok {
			return root.Name.Local == "svg"
		}
	}
}
