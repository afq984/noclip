package boxes

import (
	"context"
	"errors"
	"os"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// codexView is a Codex agent's conversation on the host, whose files the hub reads itself.
type codexView struct{ *codex.View }

func (v codexView) Refresh(ctx context.Context, _ rangeReader) (waiting, unfinished bool, err error) {
	waiting, unfinished, err = v.View.Refresh(ctx)
	return waiting, unfinished, viewError(err)
}

func (v codexView) Older(ctx context.Context, gen string, id int64, _ rangeReader) ([]conv.Entry, bool, error) {
	out, fromStart, err := v.View.Older(ctx, gen, id)
	return out, fromStart, viewError(err)
}

func (v codexView) OlderEntry(ctx context.Context, gen string, id int64, _ rangeReader) (conv.Entry, error) {
	e, err := v.View.OlderEntry(ctx, gen, id)
	return e, viewError(err)
}

// viewError has the errors that readers know, those of a Claude Code conversation.
func viewError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return claude.ErrNoFile
	case errors.Is(err, codex.ErrGone):
		return claude.ErrReplaced
	case errors.Is(err, codex.ErrReplaced):
		return claude.ErrOtherFile
	}
	return err
}
