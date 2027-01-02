package history

// Antigravity's conversations. Each is a database, so its page is made as that of an agent
// (boxes.Reader) and not from the rows of a file.

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// steps is where the conversation of a key is, if it's one of Antigravity's in the folder for them.
func (c *Computer) steps(key string) (agy.Stored, error) {
	session, ok := strings.CutPrefix(key, "agy/")
	if !ok || !transcript.ValidSession(session) {
		return agy.Stored{}, agy.ErrInput
	}
	root := filepath.Join(c.Resolver.Home, agy.Folder)
	_, err := jsonl.Contained(root, filepath.Join(root, session+".db"))
	return agy.Stored{Home: c.Resolver.Home, Session: session, Others: true}, err
}

// stepsHead is readHead for one of Antigravity's.
func (c *Computer) stepsHead(s Session) (out Head, err error) {
	from, err := c.steps(s.Key)
	if err != nil {
		return out, err
	}
	file, err := from.File()
	if err != nil {
		return out, err
	}
	from.Running = file.InUse
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	title, folder, err := from.Head(ctx, titleOf)
	return Head{Title: transcript.Chars(transcript.FirstLine(title), 160), Cwd: folder}, err
}

// lookEvery is how often an open conversation's file is looked at.
const lookEvery = time.Second

// Steps reads one of Antigravity's conversations, and goes on as it grows. One goroutine uses it.
type Steps struct {
	c      *Computer
	at     conv.Located
	from   agy.Stored
	reader *agy.Reader
	gen    string
	due    atomic.Int64 // when the reader wants to look again, or 0
	news   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
}

// Converse opens the conversation of a key.
func (c *Computer) Converse(key string) (*Steps, error) {
	from, err := c.steps(key)
	if err != nil {
		return nil, err
	}
	file, err := from.File()
	if err != nil {
		return nil, err
	}
	s := &Steps{c: c, from: from, reader: agy.NewReader(from.Source()), news: make(chan struct{}, 1),
		at: conv.Located{Key: key, Path: filepath.Join(from.Home, agy.Folder, from.Session+".db")}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.news <- struct{}{}
	go s.look(file)
	return s, nil
}

// look says that there may be news: the file isn't as it was last, or the reader is due.
func (s *Steps) look(last agy.File) {
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
		case <-s.ctx.Done():
			return
		}
		file, err := s.from.File()
		due := s.due.Load()
		if err == nil && file != last || due != 0 && time.Now().UnixNano() >= due {
			last = file
			select {
			case s.news <- struct{}{}:
			default:
			}
		}
	}
}

func (s *Steps) News() <-chan struct{} { return s.news }

func (s *Steps) Next() conv.Update {
	if file, err := s.from.File(); err == nil {
		s.reader.InUse(file.InUse)
	}
	s.reader.Result() // so that it's due if this is too soon after the last look
	u, err := s.reader.Refresh(s.ctx)
	s.follow()
	if s.gen = u.Gen; s.gen == "" && u.State == "" {
		if u.State = conv.Reading; err != nil {
			u.State = conv.Unread
		}
	}
	s.mark(s.ctx, u.Entries)
	return u
}

// follow is due after each use of the reader.
func (s *Steps) follow() {
	if at := s.reader.NextRead(); at.IsZero() {
		s.due.Store(0)
	} else {
		s.due.Store(at.UnixNano())
	}
}

// mark has the entries as the hub knows them. Who wrote a message in a terminal isn't in doubt.
func (s *Steps) mark(ctx context.Context, entries []conv.Entry) {
	for _, e := range entries {
		for _, event := range e.Events {
			if event.User != nil {
				event.User.From = nil
			}
		}
	}
	if s.c.Resolver.Decorate == nil || len(entries) == 0 {
		return
	}
	shown, done := s.c.Resolver.Decorate(ctx, s.at)
	defer done()
	for i := range entries {
		entries[i].Events = shown(entries[i].Events)
	}
}

func (s *Steps) Before(ctx context.Context, id int64) (entries []conv.Entry, fromStart bool, err error) {
	if id == 0 { // before all that Next gave, which was nothing
		return nil, true, nil
	}
	entries, fromStart, err = s.reader.Before(ctx, s.gen, id)
	s.follow()
	s.mark(ctx, entries)
	return entries, fromStart, readError(err)
}

func (s *Steps) Entry(ctx context.Context, id int64) (conv.Entry, error) {
	e, err := s.reader.Entry(ctx, s.gen, id)
	s.follow()
	if err != nil {
		return e, readError(err)
	}
	entries := []conv.Entry{e}
	s.mark(ctx, entries)
	return entries[0], nil
}

// readError has the error of a page that was replaced as the other readers have it.
func readError(err error) error {
	if errors.Is(err, agy.ErrReplaced) || errors.Is(err, agy.ErrInput) {
		return adapter.ErrReplaced
	}
	return err
}

func (s *Steps) Close() { s.cancel() }
