// Package history reads local Claude Code, Codex and Antigravity conversations by key.
package history

import (
	"context"
	"github.com/afq984/noclip/internal/transcript/conv"
	"sync"
)

type Computer struct {
	conv.Resolver
	summaries conv.SummaryCache
	mu        sync.Mutex
	heads     map[string]headEntry // by path
	folders   map[string]string    // and the folder each file started in
}

// Home is the user's, below which the files are read.
func (c *Computer) Home() string { return c.Resolver.Home }

// New reads below home, the user's.
func New(home string) *Computer {
	return &Computer{Resolver: conv.Resolver{Home: home}}
}

func (c *Computer) Summaries(ctx context.Context, keys []string) ([]conv.Summary, error) {
	return c.Resolver.Summaries(ctx, &c.summaries, keys)
}
