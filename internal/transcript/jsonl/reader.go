// Package jsonl reads complete JSONL rows at byte-exact positions. A Reader is
// a bounded snapshot; later appends are observed by opening a new Reader.
package jsonl

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const MaxRow = 64 << 20
const RawBudget = 16 << 20

// OpenRegular opens a file for reading, and refuses what isn't a regular one.
// It doesn't wait for a FIFO's writer, which may never come.
func OpenRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("not a regular file")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// CompleteEnd samples at most 32 KiB at the tail. A larger unfinished row
// leaves the position unknown.
func CompleteEnd(path string) (int64, error) {
	f, err := OpenRegular(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	start := max(0, info.Size()-(32<<10))
	buf := make([]byte, info.Size()-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return 0, err
	}
	if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
		return start + int64(i) + 1, nil
	}
	return 0, nil
}

type Row struct {
	Off, Next int64
	Data      []byte
	TooLarge  bool
}
type Reader struct {
	f         *os.File
	Info      os.FileInfo
	ReadBytes int64
	OnRead    func(int64) // optional accounting hook, invoked for each successful read
	next      *bufio.Reader
	nextOff   int64
	Size, End int64
	Gen       string
	Max       int
}

func Open(path string) (*Reader, error) {
	f, e := OpenRegular(path)
	if e != nil {
		return nil, e
	}
	r := &Reader{f: f, Max: MaxRow}
	info, e := f.Stat()
	if e != nil {
		f.Close()
		return nil, e
	}
	r.Size = info.Size()
	r.Info = info
	r.End, e = r.lastNewline(r.Size)
	if e != nil {
		f.Close()
		return nil, e
	}
	if r.End > 0 {
		n := r.End
		if n > 64<<10 {
			n = 64 << 10
		}
		b := make([]byte, n)
		if _, e = r.readAt(b, 0); e != nil {
			f.Close()
			return nil, e
		}
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[:i+1]
		}
		inode := info.Sys().(*syscall.Stat_t).Ino
		sum := sha256.Sum256(append([]byte(strconv.FormatUint(inode, 10)+"\n"), b...))
		r.Gen = fmt.Sprintf("%x", sum[:8])
	}
	return r, nil
}
func (r *Reader) Close() error { return r.f.Close() }

// SameSnapshot includes ctime so same-size rewrites and restored mtimes still
// invalidate callers' cached data. Append checks also validate generation/anchor.
func SameSnapshot(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() &&
		a.ModTime() == b.ModTime() && a.Sys().(*syscall.Stat_t).Ctim == b.Sys().(*syscall.Stat_t).Ctim
}

func (r *Reader) readAt(b []byte, off int64) (int, error) {
	n, e := r.f.ReadAt(b, off)
	r.ReadBytes += int64(n)
	if r.OnRead != nil {
		r.OnRead(int64(n))
	}
	return n, e
}

// ReadAt implements io.ReaderAt and counts actual bytes read, including read-ahead.
func (r *Reader) ReadAt(b []byte, off int64) (int, error) { return r.readAt(b, off) }

// lastNewline returns the position just after the last newline before limit.
func (r *Reader) lastNewline(limit int64) (int64, error) {
	if limit > r.Size {
		limit = r.Size
	}
	b := make([]byte, 32<<10)
	for limit > 0 {
		start := limit - int64(len(b))
		if start < 0 {
			start = 0
		}
		part := b[:limit-start]
		n, e := r.readAt(part, start)
		if e != nil && e != io.EOF {
			return 0, e
		}
		if i := bytes.LastIndexByte(part[:n], '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		limit = start
	}
	return 0, nil
}
func (r *Reader) boundary(off int64) bool {
	if off == 0 {
		return true
	}
	var b [1]byte
	n, _ := r.readAt(b[:], off-1)
	return n == 1 && b[0] == '\n'
}
func (r *Reader) Next(off int64) (Row, bool, error) {
	if off < 0 {
		return Row{}, false, fmt.Errorf("negative offset")
	}
	if off >= r.End {
		return Row{}, false, nil
	}
	br := r.next
	sequential := br != nil && r.nextOff == off
	if !sequential {
		br = bufio.NewReaderSize(io.NewSectionReader(r, off, r.End-off), 32<<10)
	}
	if !sequential && !r.boundary(off) {
		for {
			b, e := br.ReadSlice('\n')
			off += int64(len(b))
			if e == nil {
				break
			}
			if e != bufio.ErrBufferFull {
				return Row{}, false, e
			}
		}
	}
	if off >= r.End {
		return Row{}, false, nil
	}
	row := Row{Off: off}
	max := r.Max
	if max <= 0 {
		max = MaxRow
	}
	for {
		b, e := br.ReadSlice('\n')
		row.Next += int64(len(b))
		if !row.TooLarge {
			if len(row.Data)+len(b) > max+1 {
				row.TooLarge = true
				row.Data = nil
			} else {
				row.Data = append(row.Data, b...)
			}
		}
		if e == nil {
			break
		}
		if e != bufio.ErrBufferFull {
			return Row{}, false, e
		}
	}
	row.Next += off
	r.next, r.nextOff = br, row.Next
	if !row.TooLarge {
		row.Data = bytes.TrimSuffix(row.Data, []byte{'\n'})
		row.Data = bytes.TrimSuffix(row.Data, []byte{'\r'})
		if len(row.Data) > max {
			row.TooLarge = true
			row.Data = nil
		}
	}
	return row, true, nil
}
func (r *Reader) Prev(before int64) (Row, bool, error) {
	if before < 0 {
		return Row{}, false, fmt.Errorf("negative offset")
	}
	if before > r.End {
		before = r.End
	}
	// If before points inside a row, ignore that incomplete prefix.
	if !r.boundary(before) {
		var e error
		before, e = r.lastNewline(before)
		if e != nil {
			return Row{}, false, e
		}
	}
	if before == 0 {
		return Row{}, false, nil
	}
	start, e := r.lastNewline(before - 1)
	if e != nil {
		return Row{}, false, e
	}
	return r.Next(start)
}
func (r *Reader) Anchor(off int64) (uint32, error) {
	if off < 0 || off > r.Size {
		return 0, fmt.Errorf("anchor outside file")
	}
	start := off - 64
	if start < 0 {
		start = 0
	}
	b := make([]byte, off-start)
	if len(b) > 0 {
		if _, e := r.readAt(b, start); e != nil {
			return 0, e
		}
	}
	return crc32.ChecksumIEEE(b), nil
}

// Contained resolves symlinks for both root and candidate. An escaping target is
// indistinguishable from a missing file to callers.
func Contained(root, path string) (string, error) {
	root, e := filepath.EvalSymlinks(root)
	if e != nil {
		return "", os.ErrNotExist
	}
	path, e = filepath.EvalSymlinks(path)
	if e != nil {
		return "", os.ErrNotExist
	}
	root, _ = filepath.Abs(root)
	path, _ = filepath.Abs(path)
	rel, e := filepath.Rel(root, path)
	if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", os.ErrNotExist
	}
	return path, nil
}

// IsBoundary reports whether off is a complete row boundary in this snapshot.
func (r *Reader) IsBoundary(off int64) bool { return off >= 0 && off <= r.End && r.boundary(off) }

// Dense says that a tree of this JSON would have limit values or more, though it can be short.
func Dense(b []byte, limit int) bool {
	if len(b) <= limit {
		return false
	}
	quoted, n := false, 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case '[', '{', ',', ':':
			if !quoted {
				n++
				if n >= limit {
					return true
				}
			}
		}
	}
	return false
}
