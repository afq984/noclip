package client

import (
	"context"
	"errors"
	"io"
	"syscall"

	"github.com/afq984/noclip/internal/box/wire"
)

// CanAttach reports the capability advertised by this instance.
func (b *Box) CanAttach() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.canAttach
}

var ErrNoAttach = errors.New("box does not support attach")

// Attach runs a command that knows how much input to read and answers on
// stdout. The answer, not an exit status, says what happened. A command
// may answer without consuming all the input. Never half-close the socket.
func (b *Box) Attach(ctx context.Context, cmd Command, input []byte, maxOutput int32) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok || maxOutput < 0 || !cmd.validUTF8() {
		return nil, errors.New("box attach: need a deadline, output limit and UTF-8 command")
	}
	c, err := b.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer b.disown(c)
	if !b.CanAttach() {
		return nil, ErrNoAttach
	}
	var out []byte
	err = exchange(ctx, c, func() error {
		q := wire.Request{Op: "attach", Args: cmd.Args, Env: cmd.Env, Dir: cmd.Dir}
		if err := wire.Write(c, q); err != nil {
			return err
		}
		var reply wire.Reply
		if err := wire.Read(c, &reply); err != nil {
			return err
		}
		if err := refused(q.Op, reply); err != nil {
			return err
		}
		if reply.Outcome != "accepted" {
			return ErrProtocol
		}
		// Drain even after a failed write. The process can fill stdout
		// before it reads stdin, or leave a reset behind its final reply.
		done := make(chan struct{})
		go func() { defer close(done); c.Write(input) }()
		var readErr error
		out, readErr = io.ReadAll(io.LimitReader(c, int64(maxOutput)+1))
		if len(out) > int(maxOutput) {
			c.Close()
			readErr = ErrProtocol
		}
		<-done
		if errors.Is(readErr, syscall.ECONNRESET) {
			return nil
		}
		return readErr
	})
	return out, err
}
