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

func readFile(request coordapi.FileRead) coordapi.FileContents {
	out, err := openFile(request)
	if errors.Is(err, os.ErrNotExist) {
		out.Error = "gone"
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
	out := coordapi.FileContents{Size: info.Size(), Modified: info.ModTime().UnixMilli()}
	if request.Offset != nil {
		offset := *request.Offset
		if offset < 0 || offset > out.Size {
			return out, errors.New("download offset is outside the file")
		}
		data := make([]byte, min(int64(coordapi.FileChunkSize), out.Size-offset))
		n, err := file.ReadAt(data, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return out, err
		}
		out.Data = data[:n]
		before := fileRevision(info)
		after, err := file.Stat()
		if err != nil {
			return out, err
		}
		if before != fileRevision(after) || out.Size != after.Size() {
			return out, errors.New("file changed during download")
		}
		out.Revision = &before
		if offset == 0 && out.Size <= coordapi.FilePreviewLimit {
			out.Media, _ = blob.SniffImage(out.Data)
		}
		return out, nil
	}

	out.Kind = "large"
	if out.Size <= coordapi.FilePreviewLimit {
		out.Kind, out.Media, out.Data, err = filePreview(file, request.Path)
		if out.Kind == "large" {
			if current, statErr := file.Stat(); statErr == nil {
				out.Size = max(current.Size(), coordapi.FilePreviewLimit+1)
				out.Modified = current.ModTime().UnixMilli()
			}
		}
	}
	return out, err
}

func fileRevision(info os.FileInfo) coordapi.FileRevision {
	stat := info.Sys().(*syscall.Stat_t)
	return coordapi.FileRevision{
		Device: uint64(stat.Dev), Inode: uint64(stat.Ino),
		ModifiedNS: info.ModTime().UnixNano(), ChangedNS: stat.Ctim.Nano(),
	}
}

func filePreview(r io.Reader, path string) (kind, media string, text []byte, err error) {
	data, err := io.ReadAll(io.LimitReader(r, coordapi.FilePreviewLimit+1))
	switch {
	case err != nil:
		return "", "", nil, err
	case len(data) > coordapi.FilePreviewLimit:
		return "large", "", nil, nil
	}
	if media, _ := blob.SniffImage(data); media != "" {
		return "image", media, nil, nil
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || svg(data, path) {
		return "binary", "", nil, nil
	}
	return "text", "", data, nil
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
