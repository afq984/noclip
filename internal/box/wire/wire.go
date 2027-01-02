// Package wire frames JSON with a four-byte big-endian length. Data is base64.
// The box sends Hello first. The hub answers with Hello. A mismatch gets an
// error Reply and disconnect. Otherwise each Request gets one Reply, in order.
// An attach ends the frames of its connection: after the Reply "accepted" the
// stream is the process's stdin and stdout, until the process ends or the hub
// closes it.
// Use a write connection per child and a separate watcher. A blocked write
// can outlive its connection. Use another connection to query or close it.
package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
)

const Version = 1
const MaxFrame = 1 << 20    // Hello and Reply
const MaxRequest = 20 << 20 // encoded JSON, never split an input across requests

// Send the previous Instance on reconnect.
type Hello struct {
	Version  int    `json:"version"`
	Instance string `json:"instance,omitempty"`
	// Can, in the box's Hello, names what it does beyond version 1's first
	// operations; a box is never tried to find out. It is a list of plain
	// words for ever, and a word's meaning never changes: a corrected
	// operation is a new word.
	Can []string `json:"can,omitempty"`
}

// CanAttach in Hello.Can says the box does attach.
const CanAttach = "attach"

// ValidInstance reports whether the box sent a name in the form of rand.Text().
// Only the client's first Hello may omit the instance.
func (h Hello) ValidInstance() bool {
	if len(h.Instance) != 26 {
		return false
	}
	for _, c := range h.Instance {
		if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// Process numbers, request IDs and byte offsets are local to one instance.
// close ends stdin only and can be repeated. forget discards an exited child's
// record and output, closing the pipes even for descendants (SIGPIPE).
// stop ends the box.
//
// attach takes Args, Env and Dir, which mean what they mean for start, and no
// other field. The box checks the program and the folder, answers accepted, and
// only then starts the program, so that nothing of the program's comes before
// the answer; the hub sends nothing until it has it. A refusal is one of
// AttachBusy, AttachNotFound, AttachBadFolder and AttachInvalid. There is no
// ID, record or exit status: the program says itself that it succeeded, and it
// may never have started. The hub closes the connection to end it, never one
// half; the program gets SIGTERM then, and SIGKILL a second later. It must not
// rely on being handed the connection itself, and may be "/bin/sh -c" but not
// bash, which reads its rc file when its input is a socket. A box without
// CanAttach answers with an Error.
// As for start, the hub rejects invalid UTF-8 in Args, Env and Dir before
// encoding, or another name is sent than was meant. A program that ends without
// reading all its input leaves "connection reset" after its output, which alone
// doesn't say that it failed.
//
// left and endLeft are about what an exited process left running, where the box
// gives each process a cgroup (the host box). left pages with After, as list
// does, and answers with Left and More. endLeft takes Process and a row's PID
// and Start, and its Outcome is signalled or gone. A box from before them
// answers with an Error, which says nothing about the process.
type Request struct {
	Op      string `json:"op"`
	Process int    `json:"process,omitempty"`

	// ID is nonzero for start, queryStart, write and query.
	// One issuer serializes all starts, including helpers. Increase ID per
	// instance, independently of input. Save the instance, job and ID before
	// start, then the outcome before advancing. Recover with queryStart.
	// A fresh queryStart bars that start. Higher IDs get "start busy" while
	// pending. Only the latest result survives, even through forget.
	ID uint64 `json:"id,omitempty"`

	// start. The hub rejects invalid UTF-8 in Args, Env and Dir before encoding.
	// Bare commands use the box's PATH. Use an absolute path to select a binary.
	Args []string `json:"args,omitempty"`
	Env  []string `json:"env"` // nil inherits, [] clears
	Dir  string   `json:"dir,omitempty"`

	// write and query. Serialize writes and increase ID per process.
	// Query after a disconnect. A query above LastID reserves that ID and
	// rules out any later write under it. While input is pending, a higher
	// ID gets "input busy". Never resend unknown input.
	Data []byte `json:"data,omitempty"`

	// read. Acknowledge both streams even after exit. Consumed explicitly
	// releases bytes before that offset.
	Stream   string `json:"stream,omitempty"` // stdout or stderr
	Offset   int64  `json:"offset,omitempty"`
	Consumed int64  `json:"consumed,omitempty"`

	// file reads Count bytes at Offset. Zero asks only for metadata.
	Path  string `json:"path,omitempty"`
	Count int    `json:"count,omitempty"`

	// Group signalling uses pidfd_send_signal(2) on Linux 6.9 or newer.
	// It reaches surviving members after the leader exits, until forget.
	// It can't reach a descendant that moved to another process group or session.
	Signal int  `json:"signal,omitempty"`
	Group  bool `json:"group,omitempty"` // signal the child's process group

	// list waits up to 60 seconds for Counter > Since on page one only.
	// Page with the last process number. Keep page one's counter for the next wait.
	After     int    `json:"after,omitempty"`
	Since     uint64 `json:"since,omitempty"`
	TimeoutMS int64  `json:"timeoutMs,omitempty"` // zero returns immediately

	// endLeft names a row of left.
	PID   int    `json:"pid,omitempty"`
	Start uint64 `json:"start,omitempty"`
}

// Left is what one exited process left running: a row per command, the oldest
// first, and how many more there are.
type Left struct {
	Process int       `json:"process"`
	Rows    []LeftRow `json:"rows"`
	More    int       `json:"more,omitempty"`
}

// LeftRow is a process whose parent isn't left too. PID and Start name it.
// Since is when it started, in Unix milliseconds. Command may hold secrets.
// Folder is where the processes that Command shows run, "" where they aren't all
// in one; a box from before it sends none.
type LeftRow struct {
	PID     int    `json:"pid"`
	Start   uint64 `json:"start"`
	Since   int64  `json:"since"`
	Command string `json:"command"`
	Folder  string `json:"folder,omitempty"`
}

type Stream struct {
	End  int64 `json:"end"`
	EOF  bool  `json:"eof,omitempty"`
	Gap  bool  `json:"gap,omitempty"`
	Full bool  `json:"full,omitempty"` // reading paused at the cap of all streams or for a storage retry

	// Reading paused at this stream's own cap, which leaves the others room.
	Paused bool `json:"paused,omitempty"`
}

type Process struct {
	Number      int    `json:"number"`
	Exit        *int   `json:"exit,omitempty"`        // negative for signals
	ExitUnknown bool   `json:"exitUnknown,omitempty"` // exited without a status
	LastID      uint64 `json:"lastId,omitempty"`
	Stopped     bool   `json:"inputStopped,omitempty"`
	Stdout      Stream `json:"stdout"`
	Stderr      Stream `json:"stderr"`
}

// For start and queryStart, Outcome is started (with Process), notStarted
// (with Error on failure), pending or unknown. Rejected IDs get only Error.
// Input uses written, notWritten, pending or unknown.
type Reply struct {
	Error     string    `json:"error,omitempty"`
	Process   int       `json:"process,omitempty"`
	Processes []Process `json:"processes,omitempty"`
	More      bool      `json:"more,omitempty"`
	Counter   uint64    `json:"counter,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Data      []byte    `json:"data,omitempty"`  // up to 64 KiB per read
	First     int64     `json:"first,omitempty"` // earliest available offset
	Full      bool      `json:"full,omitempty"`  // same as Stream.Full
	EOF       bool      `json:"eof,omitempty"`
	Left      []Left    `json:"left,omitempty"`
}

var ErrSize = errors.New("invalid frame size")

// What a box says to an attach it refuses.
const (
	AttachBusy      = "busy"
	AttachNotFound  = "not found" // the program, or it may not be run
	AttachBadFolder = "bad folder"
	AttachInvalid   = "invalid"
)

func limit(v any) int {
	switch v.(type) {
	case Request, *Request:
		return MaxRequest
	}
	return MaxFrame
}

func Read(r io.Reader, v any) error {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return err
	}
	if n == 0 || n > uint32(limit(v)) {
		return ErrSize
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err == io.EOF {
		return io.ErrUnexpectedEOF
	} else if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return err
	}
	// Only the box and its hub speak file. Require the exact wire encoding,
	// including zero fields, to catch duplicates, omitted fields, invalid
	// Unicode and non-string encodings of bytes.
	_, reply := v.(*FileReply)
	if q, ok := v.(*Request); reply || ok && q.Op == "file" {
		want, err := json.Marshal(v)
		if err != nil || !bytes.Equal(b, want) {
			return errors.New("invalid file frame")
		}
	}
	// attach refuses what it doesn't know or can't use: a newer field, ignored,
	// would start the wrong thing.
	if q, ok := v.(*Request); ok && q.Op == "attach" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return err
		}
		for name := range fields {
			if name != "op" && name != "args" && name != "env" && name != "dir" {
				return errors.New("attach: unknown field")
			}
		}
	}
	return nil
}

func Write(w io.Writer, v any) error {
	// Reject inputs whose base64 alone would fill the frame before encoding.
	if q, ok := v.(*Request); ok && q != nil {
		v = *q
	}
	if q, ok := v.(Request); ok && len(q.Data) >= MaxRequest/4*3 {
		return ErrSize
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > limit(v) {
		return ErrSize
	}
	if _, err := WriteAll(w, binary.BigEndian.AppendUint32(nil, uint32(len(b)))); err != nil {
		return err
	}
	_, err = WriteAll(w, b)
	return err
}

// WriteAll finishes short writes and counts bytes accepted before an error.
func WriteAll(w io.Writer, data []byte) (int, error) {
	total := 0
	for total < len(data) {
		n, err := w.Write(data[total:])
		total += n
		if err != nil && err != io.ErrShortWrite {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}
