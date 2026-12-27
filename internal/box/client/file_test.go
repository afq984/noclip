package client

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

func TestFileFrames(t *testing.T) {
	good := wire.FileChunk{Offset: 1, Size: 3, Data: []byte("bc"), EOF: true}
	allowed := wire.FileReply{Chunk: &good}
	var buf bytes.Buffer
	if err := wire.Write(&buf, allowed); err != nil {
		t.Fatal(err)
	}
	raw := buf.String()[4:]
	bad := map[string]any{
		"truncated": buf.Bytes()[:buf.Len()-1],
		"too big":   binary.BigEndian.AppendUint32(nil, wire.MaxFrame+1),
		"mixed":     wire.FileReply{Error: "gone", Chunk: &good},
		"missing":   wire.FileReply{},
		"unknown":   wire.FileReply{Error: "my diagnostic"},
		"processes": json.RawMessage(`{"processes":[` + strings.Repeat("{},", 320000) + `{}]}`),
		"duplicate": json.RawMessage(strings.Replace(raw, `"size":3`, `"size":1,"size":3`, 1)),
	}
	for _, field := range []string{`"inode":0,`, `"device":0,`, `"modifiedNs":0,`, `"changedNs":0,`} {
		bad[field] = json.RawMessage(strings.Replace(raw, field, "", 1))
	}
	for name, mutate := range map[string]func(*wire.FileChunk){
		"offset":      func(c *wire.FileChunk) { c.Offset++ },
		"negative":    func(c *wire.FileChunk) { c.Size = -1 },
		"extra":       func(c *wire.FileChunk) { c.Data = []byte("bcd") },
		"short":       func(c *wire.FileChunk) { c.Data = []byte("b") },
		"no progress": func(c *wire.FileChunk) { c.Size = 0; c.Data = nil; c.EOF = false },
		"early EOF":   func(c *wire.FileChunk) { c.Size = 4 },
		"missing EOF": func(c *wire.FileChunk) { c.EOF = false },
		"past end":    func(c *wire.FileChunk) { c.Offset = 4; c.Data = nil },
	} {
		c := good
		mutate(&c)
		bad[name] = wire.FileReply{Chunk: &c}
	}
	for name, v := range bad {
		t.Run(name, func(t *testing.T) {
			a, b := net.Pipe()
			f := &Files{New("", ""), a}
			defer f.Close()
			go func() {
				defer b.Close()
				if wire.Read(b, new(wire.Request)) != nil {
					return
				}
				if raw, ok := v.([]byte); ok {
					b.Write(raw)
				} else {
					wire.Write(b, v)
				}
			}()
			if c, err := f.Read(testContext(t), "/a", 1, 2); err == nil || c != nil || strings.Contains(err.Error(), "my diagnostic") {
				t.Fatal(c, err)
			}
		})
	}
}

func TestFileConnection(t *testing.T) {
	ctx := testContext(t)
	instance := strings.Repeat("A", 26)
	path, n := fake(t, wire.Hello{Version: 1, Instance: instance}, func(wire.Request) wire.Reply { return wire.Reply{Error: "unknown process"} })
	if _, err := open(t, path, strings.Repeat("B", 26)).Files(ctx); err == nil {
		t.Fatal("changed instance")
	}
	f, err := open(t, path, instance).Files(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, q := range []wire.Request{{Path: "relative"}, {Path: "/p", Offset: math.MaxInt64, Count: 1}, {Path: "/p", Count: wire.MaxFileChunk + 1}} {
		if _, err := f.Read(ctx, q.Path, q.Offset, q.Count); err != ErrProtocol {
			t.Fatal(err)
		}
	}
	if _, err = f.Read(ctx, "/p", 0, 0); !unknownProcess(err) || n.Load() != 1 {
		t.Fatal(err, n.Load())
	}

	a, b := net.Pipe()
	defer b.Close()
	f = &Files{New("", ""), a}
	defer f.Close()
	done := make(chan error, 1)
	go func() { _, err := f.Read(ctx, "/p", 0, 2); done <- err }()
	if err := wire.Read(b, new(wire.Request)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, ErrProtocol) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not end read")
	}
}
