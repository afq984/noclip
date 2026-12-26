package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func TestFrame(t *testing.T) {
	q := Request{Op: "write", ID: 32, Data: []byte{0, 0xff, 0x80, '\n'}}
	var b bytes.Buffer
	if err := Write(&b, q); err != nil {
		t.Fatal(err)
	}
	if n := binary.BigEndian.Uint32(b.Bytes()); int(n) != b.Len()-4 {
		t.Fatalf("length %d, frame %d", n, b.Len())
	}
	for i := 0; i < b.Len(); i++ {
		var got Request
		err := Read(bytes.NewReader(b.Bytes()[:i]), &got)
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) || got.Op != "" {
			t.Fatalf("prefix %d decoded as %+v, err %v", i, got, err)
		}
	}
	var got Request
	if err := Read(&b, &got); err != nil || !bytes.Equal(q.Data, got.Data) || q.ID != got.ID {
		t.Fatalf("got %+v, err %v", got, err)
	}
}

func TestInvalidFrame(t *testing.T) {
	for _, n := range []uint32{0, MaxRequest + 1, 1<<32 - 1} {
		b := binary.BigEndian.AppendUint32(nil, n)
		if err := Read(bytes.NewReader(b), new(Request)); err != ErrSize {
			t.Errorf("length %d: %v", n, err)
		}
	}
	var b bytes.Buffer
	if err := Write(&b, Reply{Data: make([]byte, MaxFrame)}); err != ErrSize || b.Len() != 0 {
		t.Fatalf("oversize write produced %d bytes, err %v", b.Len(), err)
	}
	if err := Read(bytes.NewReader([]byte{0, 0, 0, 3, '{', '}', 'x'}), new(Request)); err == nil {
		t.Fatal("accepted trailing garbage")
	}
}

func TestFrameLimits(t *testing.T) {
	for _, v := range []any{new(Request), new(Hello), new(Reply), new(FileReply)} {
		max := uint32(1 << 20)
		if _, ok := v.(*Request); ok {
			max = 20 << 20
		}
		for _, n := range []uint32{max, max + 1} {
			want := io.ErrUnexpectedEOF // A legal header requires a complete body.
			if n > max {
				want = ErrSize
			}
			if err := Read(bytes.NewReader(binary.BigEndian.AppendUint32(nil, n)), v); err != want {
				t.Fatalf("%T length %d: got %v, want %v", v, n, err, want)
			}
		}
	}
	// Base64 alone fills the allowance, leaving no space for the JSON fields.
	var b bytes.Buffer
	if err := Write(&b, Request{Op: "write", Data: make([]byte, 15<<20)}); err != ErrSize || b.Len() != 0 {
		t.Fatalf("oversized request sent %d bytes, err %v", b.Len(), err)
	}
}
