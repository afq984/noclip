package wire

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxFileChunk = 96 << 10

func (q Request) ValidFile() bool {
	return strings.HasPrefix(q.Path, "/") && len(q.Path) <= 4096 && utf8.ValidString(q.Path) &&
		!strings.ContainsFunc(q.Path, unicode.IsControl) && q.Count >= 0 && q.Count <= MaxFileChunk &&
		q.Offset >= 0 && q.Offset <= math.MaxInt64-int64(q.Count)
}

// FileReply deliberately has no process list. Never decode a file frame
// into Reply, even to check for an error.
type FileReply struct {
	Error string     `json:"error,omitempty"`
	Chunk *FileChunk `json:"chunk,omitempty"`
}

// Size and revision are from before the read. A growing text can still
// be previewed, but a download must stop. Size zero can mean a virtual file.
type FileChunk struct {
	Offset     int64  `json:"offset"`
	Size       int64  `json:"size"`
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	ModifiedNS int64  `json:"modifiedNs"`
	ChangedNS  int64  `json:"changedNs"`
	Grew       bool   `json:"grew,omitempty"`
	Data       []byte `json:"data"`
	EOF        bool   `json:"eof"`
}
