package main

import (
	"bytes"
	"io"
	"testing"

	"github.com/afq984/noclip/internal/box/wire"
)

type shortPipe struct {
	data   bytes.Buffer
	fail   bool
	closed bool
}

func (w *shortPipe) Write(b []byte) (int, error) {
	n, _ := w.data.Write(b[:min(2, len(b))])
	if w.fail {
		return n, io.ErrClosedPipe
	}
	if len(b) > 3 {
		return n, io.ErrShortWrite
	}
	return n, nil
}

func (w *shortPipe) Close() error {
	w.closed = true
	return nil
}

func TestShortWritesAndStoppedInput(t *testing.T) {
	w := &shortPipe{}
	in := input{pipe: w, changed: func() {}}
	q := wire.Request{Op: "write", ID: 1, Data: []byte("12345")}
	if got := in.request(q); got.Outcome != "written" || w.data.String() != "12345" {
		t.Fatalf("short writes: %+v, %q", got, w.data.String())
	}
	w.fail = true
	q.ID++
	got := in.request(q)
	if got.Outcome != "unknown" || got.Error == "" || !w.closed {
		t.Fatalf("partial write: %+v, closed %t", got, w.closed)
	}
	if query := in.request(wire.Request{Op: "query", ID: q.ID}); query.Error != got.Error || query.Outcome != got.Outcome {
		t.Fatalf("lost failure: %+v", query)
	}
	q.ID++
	if got := in.request(q); got.Error != "input stopped" || w.data.String() != "1234512" {
		t.Fatalf("wrote after failure: %+v, %q", got, w.data.String())
	}
}

func TestPendingWrite(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	in := input{pipe: w, changed: func() {}}
	q := wire.Request{Op: "write", ID: 12, Data: []byte("ab")}
	done := make(chan wire.Reply, 1)
	go func() { done <- in.request(q) }()
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil || b[0] != 'a' {
		t.Fatal(b, err)
	}
	if in.request(q).Outcome != "pending" || in.request(wire.Request{Op: "query", ID: 12}).Outcome != "pending" {
		t.Fatal("duplicate or query lost pending status")
	}
	if got := in.request(wire.Request{Op: "write", ID: 13}); got.Error != "input busy" {
		t.Fatal(got)
	}
	if got := in.request(wire.Request{Op: "query", ID: 13}); got.Error != "input busy" {
		t.Fatal(got)
	}
	if _, err := io.ReadFull(r, b[:]); err != nil || b[0] != 'b' {
		t.Fatal(b, err)
	}
	if got := <-done; got.Outcome != "written" {
		t.Fatal(got)
	}
}

func TestExpiredInputIsNeverRepeated(t *testing.T) {
	w := &shortPipe{}
	in := input{pipe: w, changed: func() {}}
	q := wire.Request{Op: "write", Data: []byte("x")}
	for q.ID = 1; q.ID <= historyLimit+1; q.ID++ {
		if got := in.request(q); got.Outcome != "written" {
			t.Fatal(got)
		}
	}
	q.ID = 1
	if got := in.request(q); got.Outcome != "unknown" || w.data.Len() != historyLimit+1 {
		t.Fatalf("expired ID: %+v, wrote %d bytes", got, w.data.Len())
	}
}
