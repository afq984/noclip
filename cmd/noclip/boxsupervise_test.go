package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// starting makes a box whose hub ended while its unit was starting.
func (e *creationEnv) starting(t *testing.T, key string) string {
	t.Helper()
	e.q.Key = key
	id := e.done(t, "").ID
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := e.setup(t)
	s.Unit = func(_ context.Context, _, op string) (string, error) {
		if op == "start" {
			e.m.Bar()
			cancel()
		}
		return "", nil
	}
	if e.m.SetRunning(ctx, id, s, true) == nil {
		t.Fatal("started")
	}
	e.restart(t)
	e.row(t, id, "starting", 1)
	return id
}

// A hub that starts opens the box that runs, notes the one that has ended, and
// ends in time while a third never answers.
func TestServeSupervisesBoxes(t *testing.T) {
	e := createEnv(t)
	well, gone, deaf := e.starting(t, "well"), e.starting(t, "gone"), e.starting(t, "deaf")
	e.close()
	s := serveAt(t, e.root)
	s.unit(gone, "dead")
	asked := make(chan struct{}, 9)
	for _, id := range []string{well, deaf} {
		s.unit(id, "running")
		fd, err := launch.Listen(e.root+"/run", id)
		createCheck(t, err)
		file := os.NewFile(uintptr(fd), "box.sock")
		l, err := net.FileListener(file)
		createCheck(t, errors.Join(err, file.Close()))
		defer l.Close()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				if id == deaf {
					asked <- struct{}{}
					continue
				}
				go func() { // an empty box
					defer c.Close()
					var hello wire.Hello
					err := errors.Join(wire.Write(c, wire.Hello{Version: wire.Version, Instance: "one"}), wire.Read(c, &hello))
					for err == nil {
						var q wire.Request
						if err = wire.Read(c, &q); err == nil {
							err = wire.Write(c, wire.Reply{Counter: 1})
						}
					}
				}()
			}
		}()
	}
	s.up()
	want := []string{well + " running  ", gone + " stopped  start_failed", deaf + " starting  start_unconfirmed"}
	slices.Sort(want)
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, snapshot := s.app(t)
		var all []hub.Box
		createCheck(t, json.Unmarshal(snapshot["boxes"], &all))
		var got []string
		for _, b := range all {
			got = append(got, fmt.Sprintf("%s %s %s %s", b.Box, b.Phase, b.Router, b.Reason))
		}
		if slices.Sort(got); slices.Equal(got, want) {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("the app has %q, want %q\n%s", got, want, s.out)
		}
	}
	<-asked
	begun := time.Now()
	s.stop()
	if took := time.Since(begun); took > 5*time.Second {
		t.Errorf("shutdown took %v", took)
	}
	s.noUnitChanges()
}
