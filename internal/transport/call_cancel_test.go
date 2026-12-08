package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/proto"
)

type cancelCallWriter struct {
	cancel context.CancelFunc
	sent   chan<- proto.Request
}

func (w cancelCallWriter) Write(data []byte) (int, error) {
	var request proto.Request
	if err := json.Unmarshal(data, &request); err != nil {
		return 0, err
	}
	if request.Method == "files.read" {
		// Cancel before Open's watcher starts so Call can return first.
		w.cancel()
	}
	w.sent <- request
	return len(data), nil
}

func TestCanceledCallStillSendsRemoteCancellation(t *testing.T) {
	for range 32 {
		ctx, cancel := context.WithCancel(t.Context())
		sent := make(chan proto.Request, 2)
		c := &Client{
			pending: make(map[string]*Stream),
			writer:  proto.Writer{Encoder: json.NewEncoder(cancelCallWriter{cancel, sent})},
		}
		err := c.Call(ctx, "files.read", nil, nil)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("call: %v", err)
		}
		request := <-sent
		select {
		case abort := <-sent:
			var params struct{ ID string }
			if err := json.Unmarshal(abort.Params, &params); err != nil || abort.Method != "cancel" || params.ID != request.ID {
				t.Fatalf("expected cancellation of %q, got %+v (%v)", request.ID, abort, err)
			}
		case <-time.After(time.Second):
			t.Fatal("call returned without notifying the coordinator")
		}
	}
}
