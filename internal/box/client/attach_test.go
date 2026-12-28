package client

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

func TestAttach(t *testing.T) {
	b := open(t, boxPath(t), "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	input := make([]byte, 2<<20)
	shell := func(script string) Command {
		return Command{Args: []string{"/bin/sh", "-c", script}, Env: []string{"PATH=/usr/bin:/bin"}}
	}
	for _, test := range []struct{ script, want string }{
		{"head -c 1048576 /dev/zero; head -c 2097152 | wc -c", strings.Repeat("\x00", 1<<20) + "2097152\n"},
		{"echo refused", "refused\n"},
		{"head -c 1 >/dev/null; echo early", "early\n"},
	} {
		got, err := b.Attach(ctx, shell(test.script), input, 2<<20)
		if err != nil || string(got) != test.want || !b.CanAttach() {
			t.Fatal(test.script, len(got), err)
		}
	}
	if _, err := b.Attach(ctx, shell("echo long"), nil, 2); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if _, err := b.Attach(short, shell("cat >/dev/null"), input, 3); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestAttachRefused(t *testing.T) {
	path, n := fake(t, wire.Hello{Version: 1, Instance: strings.Repeat("A", 26)}, func(wire.Request) wire.Reply { return wire.Reply{} })
	b := open(t, path, "")
	for _, cmd := range []Command{{Args: []string{"\xff"}}, {Env: []string{"x=\xff"}}, {Dir: "\xff"}} {
		if _, err := b.Attach(testContext(t), cmd, nil, 3); err == nil || errors.Is(err, ErrNoAttach) {
			t.Fatal(err)
		}
	}
	if _, err := b.Attach(context.Background(), Command{}, nil, 3); err == nil || errors.Is(err, ErrNoAttach) {
		t.Fatal(err)
	}
	if _, err := b.Attach(testContext(t), Command{}, nil, 3); !errors.Is(err, ErrNoAttach) || b.CanAttach() || n.Load() != 0 {
		t.Fatal(err, n.Load())
	}
}
