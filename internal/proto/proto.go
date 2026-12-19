// Package proto defines the newline-delimited coordinator protocol.
package proto

import (
	"encoding/json"
	"fmt"
	"sync"
)

// Version is the coordinator protocol. Hub and coordinator must agree on it
// exactly: version 3 forwards agent text attachments in chunks, unchanged.
const Version = 3
const MaxFrame = 8 << 20

type Request struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

type Frame struct {
	ID     string          `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	Stream string          `json:"stream,omitempty"`
	Seq    uint64          `json:"seq,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Done   bool            `json:"done,omitempty"`
}

func JSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Writer serializes whole frames from concurrent request handlers.
type Writer struct {
	Mu      sync.Mutex
	Encoder *json.Encoder
}

func (w *Writer) Send(v any) error { w.Mu.Lock(); defer w.Mu.Unlock(); return w.Encoder.Encode(v) }
