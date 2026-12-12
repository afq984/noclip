package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
)

func TestCancelAndEOF(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "tail")
	if err = os.WriteFile(path, []byte("seed"), 0600); err != nil {
		t.Fatal(err)
	}
	in, write := io.Pipe()
	read, out := io.Pipe()
	s := &server{debug: true, client: herdrsock.Client{Socket: dir + "/missing.sock"}, writer: proto.Writer{Encoder: json.NewEncoder(out)}, active: map[string]context.CancelFunc{}, build: "test"}
	result := make(chan error, 1)
	go func() { result <- s.serve(t.Context(), in); out.Close() }()
	t.Cleanup(func() { write.Close(); read.Close(); in.Close(); out.Close() })
	frames := make(chan proto.Frame, 16)
	go func() {
		defer close(frames)
		dec := json.NewDecoder(read)
		for {
			var f proto.Frame
			if dec.Decode(&f) != nil {
				return
			}
			frames <- f
		}
	}()
	next := func() proto.Frame {
		t.Helper()
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatal("unexpected EOF")
			}
			return f
		case <-time.After(3 * time.Second):
			t.Fatal("frame timeout")
			return proto.Frame{}
		}
	}
	enc := json.NewEncoder(write)
	request := func(id, method string, params any) {
		t.Helper()
		if e := enc.Encode(proto.Request{ID: id, Method: method, Params: proto.JSON(params)}); e != nil {
			t.Fatal(e)
		}
	}
	request("tail", "file.tail", map[string]any{"path": path})
	if f := next(); f.Stream != "tail" || f.Seq != 1 || !strings.Contains(string(f.Data), "c2VlZA==") {
		t.Fatalf("tail: %+v", f)
	}
	// Ordinary calls must complete while a tail stream is still open.
	request("hello", "hello", map[string]any{})
	if f := next(); f.ID != "hello" || !strings.Contains(string(f.Result), `"running":false`) {
		t.Fatalf("hello: %+v", f)
	}
	request("cancel", "cancel", map[string]string{"id": "tail"})
	ended, ack := false, false
	for i := 0; i < 2; i++ {
		f := next()
		if f.Stream == "tail" && f.Done && f.Seq == 2 {
			ended = true
		}
		if f.ID == "cancel" && strings.Contains(string(f.Result), "true") {
			ack = true
		}
	}
	if !ended || !ack {
		t.Fatalf("cancel ended=%t ack=%t", ended, ack)
	}
	request("bad-tail", "file.tail", map[string]any{"offset": -1})
	if f := next(); !f.Done || f.Error == nil || f.Stream != "bad-tail" {
		t.Fatalf("invalid tail did not end with error: %+v", f)
	}
	// EOF must also stop a different active stream without an explicit cancel.
	request("tail2", "file.tail", map[string]any{"path": path})
	if f := next(); f.Stream != "tail2" {
		t.Fatalf("second tail: %+v", f)
	}
	write.Close()
	select {
	case e := <-result:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("EOF did not stop active stream")
	}
}

func TestMalformedAndMethodErrors(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hb")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	var out bytes.Buffer
	s := &server{debug: true, client: herdrsock.Client{Socket: dir + "/missing.sock"}, writer: proto.Writer{Encoder: json.NewEncoder(&out)}, active: map[string]context.CancelFunc{}}
	input := "not-json\n" + `{"id":"method","method":"missing","params":{}}` + "\n"
	if err = s.serve(t.Context(), strings.NewReader(input)); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&out)
	codes := map[string]bool{}
	for {
		var f proto.Frame
		err = dec.Decode(&f)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if f.Error != nil {
			codes[f.Error.Code] = true
		}
	}
	if !codes["invalid_request"] || !codes["method_not_found"] {
		t.Fatalf("missing errors: %v", codes)
	}
}
