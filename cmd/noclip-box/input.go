package main

import (
	"crypto/sha256"
	"io"
	"sync"

	"github.com/afq984/noclip/internal/box/wire"
)

const historyLimit = 128

type result struct {
	id    uint64
	sum   *[32]byte // nil for an ID reserved by query
	reply wire.Reply
}

type input struct {
	mu      sync.Mutex
	pipe    io.WriteCloser
	history []result
	last    uint64
	stopped bool
	changed func()
}

func (in *input) request(q wire.Request) wire.Reply {
	in.mu.Lock()
	defer in.mu.Unlock()
	if q.Op == "close" {
		if !in.stopped {
			in.stopped = true
			in.pipe.Close()
			in.changed()
		}
		return wire.Reply{}
	}
	if q.ID == 0 {
		return wire.Reply{Error: "missing input ID"}
	}
	if q.ID <= in.last {
		for _, r := range in.history {
			if r.id == q.ID {
				if q.Op == "write" && (r.sum == nil || *r.sum != sha256.Sum256(q.Data)) {
					return wire.Reply{Error: "input ID reused"}
				}
				return r.reply
			}
		}
		return wire.Reply{Outcome: "unknown"}
	}
	if n := len(in.history); n > 0 && in.history[n-1].reply.Outcome == "pending" {
		return wire.Reply{Error: "input busy"}
	}
	if len(in.history) == historyLimit {
		in.history = in.history[1:]
	}
	in.last = q.ID
	in.history = append(in.history, result{id: q.ID})
	r := &in.history[len(in.history)-1]
	in.changed()
	if q.Op == "query" {
		r.reply.Outcome = "notWritten"
		return r.reply
	}
	sum := sha256.Sum256(q.Data)
	r.sum = &sum
	if in.stopped {
		r.reply = wire.Reply{Outcome: "notWritten", Error: "input stopped"}
		return r.reply
	}

	// Pending prevents appends to history, so r stays valid across the unlock.
	r.reply.Outcome = "pending"
	in.mu.Unlock()
	n, err := wire.WriteAll(in.pipe, q.Data)
	in.mu.Lock()
	r.reply.Outcome = "written"
	if err != nil {
		in.stopped = true
		in.pipe.Close()
		r.reply = wire.Reply{Outcome: "unknown", Error: "input stopped: " + err.Error()}
		if n == 0 {
			r.reply.Outcome = "notWritten"
		}
	}
	in.changed()
	return r.reply
}
