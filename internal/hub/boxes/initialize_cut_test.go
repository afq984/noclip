package boxes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/pprof"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func (p *outputPeer) outcome(t *testing.T) (got string) {
	t.Helper()
	check(t, p.db.DB.QueryRow(`SELECT coalesce(group_concat(outcome),'none') FROM box_inputs`).Scan(&got))
	return got
}

// Once its save has begun, an Initialize is saved and written, whoever cancels:
// a Start that cuts off an opening, or the hub as it ends. A saved one that
// isn't written would fail the agent.
func TestInitializeCut(t *testing.T) {
	for _, sender := range []string{"opening", "loop"} {
		for _, moment := range []string{"save", "write"} {
			for _, by := range []string{"caller", "hub"} {
				t.Run(sender+"/"+moment+"/"+by, func(t *testing.T) {
					p := newOutputPeer(t)
					ctx, cut := context.WithCancel(t.Context())
					defer cut()
					if by == "hub" {
						cut = p.r.stop
					}
					var done <-chan error
					if sender == "loop" {
						admit(p.r)
						w := initialization(p.k)
						done = attempt(func() error {
							_, err := p.r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
								if moment == "save" {
									cut()
								}
								s, send, err := w.saveInit(ctx, db)
								cut()
								return s, send, err
							})
							return err
						})
					} else {
						// The save needs the store's only connection.
						held, err := p.db.DB.Conn(t.Context())
						check(t, err)
						waits := p.db.DB.Stats().WaitCount
						done = attempt(func() error { return p.r.firstInput(ctx, p.k, p.r.epoch) })
						until(t, "the save", func() bool { return p.db.DB.Stats().WaitCount > waits })
						if moment == "save" {
							cut()
						}
						check(t, held.Close())
						if moment == "write" {
							until(t, "the write", func() bool { return p.outcome(t) == "pending" })
							cut()
						}
					}
					line, err := claude.InitializeLine(claude.LineID(p.k.Box, "hub", "init:"+p.k.Job))
					check(t, err)
					c := startPeer(t, p.l, p.b.Instance)
					inputFrame(t, c, "write", p.k, 1, line.Bytes)
					check(t, wire.Write(c, wire.Reply{Outcome: string(client.Written)}))
					check(t, receive(t, done))
					if got := p.outcome(t); got != "written" {
						t.Fatal("saved as", got)
					}
					if by == "hub" {
						startEOF(t, c) // it's closed right after
					}
				})
			}
		}
	}
}

// Without a cancel it has no time limit, and after one it ends soon.
func TestInitializeSlow(t *testing.T) {
	p := newOutputPeer(t)
	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	done := attempt(func() error { return p.r.firstInput(ctx, p.k, p.r.epoch) })
	startPeer(t, p.l, p.b.Instance) // it never answers
	select {
	case err := <-done:
		t.Fatal("gave up by itself:", err)
	case <-time.After(1200 * time.Millisecond):
	}
	cut()
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	within(t, 15*time.Second, what, ok)
}

// within is for what much work comes before: on a busy machine that takes long.
// When it gives up it prints what every goroutine is doing.
func within(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			fmt.Fprintln(os.Stderr, "goroutines when", t.Name(), "gave up waiting for", what)
			pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
			t.Fatal("waited too long for", what)
		}
	}
}
