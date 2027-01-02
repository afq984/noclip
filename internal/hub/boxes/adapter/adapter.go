// Package adapter has what the hub and the package of a harness exchange: the
// bytes that an agent's process wrote, and what they say. The hub saves, orders and
// writes. A harness's package makes the lines and reads them, and keeps nothing.
package adapter

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	MaxLine  = 32 << 20 // a stdout line, newline included
	MaxState = 64 << 10 // the encoded state
)

// Checkpoint is the saved decoding position: both streams' consumed byte
// counts and the decoder state, version zero for none.
type Checkpoint struct {
	Stdout, Stderr int64
	Version        int
	State          []byte
}

// Input is everything one call reads. Decoding depends on nothing else.
type Input struct {
	Checkpoint
	Harness              string // the agent's, which says whose package decodes this
	Session              string // the run's session, read with version zero
	Stdout, Stderr       []byte // the bytes after each saved position
	StdoutEOF, StderrEOF bool   // whether each stream has ended after those bytes
}

// Observation is one fact from one stdout frame, ending at End, the absolute
// exclusive end of that frame, with Ordinal its place among the frame's facts.
type Observation struct {
	End                               int64
	Ordinal                           int
	Kind, Turn, Question, Correlation string
	Payload                           json.RawMessage
}

// Fault reports a stream that can't advance past Offset: an oversized line,
// or a state that can't be used. It isn't an observation, since no frame ends.
type Fault struct {
	Stream string
	Offset int64
	Code   string
}

// Live is a frame for clients only, sent after the commit covering End.
type Live struct {
	End          int64
	Type         string
	Frame        []byte // shares Input.Stdout
	Unrecognized bool
}

// Output is one call's result. Stdout and Stderr count the bytes consumed;
// the next call starts there with Version and State.
type Output struct {
	Stdout, Stderr int64
	Observations   []Observation
	Faults         []Fault
	Live           []Live
	Version        int
	State          []byte
	Recounted      bool // the work in the background, or how full the context is, changed
	// Moved is the session that Claude Code went on with after a /clear. The frame
	// that says so is the last one read: the next ones are that session's.
	Moved string
	// Said has the last message of each turn that ended, by the End of its result, for
	// a harness whose results don't have it. It isn't saved.
	Said map[int64]Said
}

// Context is how full an agent's context is, in tokens: at Limit its harness compacts it.
// Both are the harness's figures, and zero if either isn't known.
type Context struct {
	Used  int64 `json:"used"`
	Limit int64 `json:"limit"`
}

// Said is the start of a message, of so many bytes in all.
type Said struct {
	Text  string
	Bytes int
}

// Line is one input: its exact bytes, ending in a newline, and its line ID.
type Line struct {
	ID    string
	Bytes []byte
}

// lineSpace is the namespace of CLI line IDs.
var lineSpace = [16]byte{0x6f, 0x7e, 0x1d, 0x2c, 0x0b, 0x5a, 0x4c, 0x3e, 0x9d, 0x8f, 0x1a, 0x2b, 0x3c, 0x4d, 0x5e, 0x6f}

// lineIDVersion is the fixed prefix hashed by LineID, preserved from Claude Code's
// first line encoding so saved line IDs never change across harnesses or restarts.
const lineIDVersion = "noclip-claude-line/1"

// LineID derives a request's CLI line ID: a version 5 UUID in lineSpace of
// the netstrings of lineIDVersion, the box, the source and the key. It is
// separate from the hub ID and the child input ID.
func LineID(box, source, key string) string {
	h := sha1.New()
	h.Write(lineSpace[:])
	for _, p := range []string{lineIDVersion, box, source, key} {
		fmt.Fprintf(h, "%d:%s,", len(p), p)
	}
	var b [16]byte
	copy(b[:], h.Sum(nil))
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Range is one read of a session file: which file it was, how long it was,
// and the bytes. ID is empty if the session has no file.
type Range struct {
	ID   string
	Size int64
	Data []byte
}

var (
	// ErrNoFile reports a session without a file.
	// Keep the historical "claude:" prefix so diagnostic strings do not change.
	ErrNoFile = errors.New("claude: the session has no file")
	// ErrOtherFile reports that the file isn't the one that a window is of, or got shorter.
	ErrOtherFile = errors.New("claude: the session's file was replaced")
	// ErrReplaced means that a reader's entry isn't in the conversation any more, or
	// not under that ID. What the view says next replaces all the reader has.
	ErrReplaced = errors.New("claude: the conversation was numbered anew")
)

// UID names what a harness, or noclip, gave the ID id, a prompt's line for example, on
// the screen. An event's uid has its number after it.
func UID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%x", sum[:8])
}

// Optional treats an explicit JSON null like an omitted field, as
// encoding/json already does for pointer fields.
func Optional(raw json.RawMessage) json.RawMessage {
	if string(raw) == "null" {
		return nil
	}
	return raw
}
