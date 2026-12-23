package claude

// What an agent doesn't know of its own session. Two programs that have one
// session open both write to its file, but don't read what the other writes.
// Each row names the one it goes on from, so the file then has two branches,
// and the agent knows only its own.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

const (
	// sidesWithin is how far back from a file's end is read, however long ago the
	// agent started.
	sidesWithin = 16 << 20
	// sidesRow is the longest row that is read.
	sidesRow = 8 << 20
)

// Sides follows the file of the session that Own has open. A second program with
// Own's entrypoint can't be told from it.
type Sides struct {
	Own Holder
	// From is where reading begins at the latest, for words that are older than
	// Own; without any it's -1.
	From int64
	// Wrote is when Own last wrote, 0 if it hasn't since it started.
	Wrote int64

	off  int64           // read up to here
	tip  string          // what Own wrote last
	rows map[string]*row // the other programs', by ID
	said []*row          // those with words
}

// Said is what another program's user or Claude said in one row.
type Said struct {
	ID      string
	Off, At int64  // At in Unix milliseconds
	By      string // the program's entrypoint
	// Apart says that it doesn't go on from what Own wrote last, so Own has gone
	// on without it.
	Apart bool
}

type row struct {
	Said
	parent string
	base   string // the first row before it that isn't another program's
	known  bool   // Own goes on from it
}

// Read takes in what was added to the file. Of a file that was made anew, it
// begins again.
func (s *Sides) Read(path string) error {
	if s.Own.Entrypoint == "" || s.Own.Started == 0 {
		return nil // it can't be told
	}
	r, err := jsonl.Open(path)
	if err != nil {
		return err
	}
	defer r.Close()
	r.Max = sidesRow
	if s.rows == nil || r.End < s.off {
		off, err := s.begin(r)
		if err != nil {
			return err
		}
		*s = Sides{Own: s.Own, From: s.From, off: off, rows: make(map[string]*row)}
	}
	return s.read(r, "")
}

// begin finds where Own's time begins, by the rows' dates.
func (s *Sides) begin(r *jsonl.Reader) (int64, error) {
	least := max(0, r.End-sidesWithin)
	lo, hi := least, r.End
	for hi-lo > 64<<10 {
		mid := lo + (hi-lo)/2
		at := int64(0)
		for off := mid; at == 0; {
			line, ok, err := r.Next(off)
			if err != nil {
				return 0, err
			} else if !ok {
				break
			}
			if w := readRow(line); w != nil {
				at = w.At
			}
			off = line.Next
		}
		if at == 0 || at >= s.Own.Started {
			hi = mid
		} else {
			lo = mid
		}
	}
	if s.From >= 0 {
		lo = min(lo, max(least, s.From))
	}
	return lo, nil
}

// read reads on, up to the row with the ID last if there is one.
func (s *Sides) read(r *jsonl.Reader, last string) error {
	var own jsonl.Row // the last one, which is parsed only if it has to be
	for {
		line, ok, err := r.Next(s.off)
		if err != nil {
			return err
		} else if !ok {
			break
		}
		s.off = line.Next
		if !bytes.Contains(line.Data, []byte(`"parentUuid":`)) {
			continue // it isn't part of the conversation
		}
		if len(s.rows) == 0 && bytes.Contains(line.Data, []byte(`"entrypoint":"`+s.Own.Entrypoint+`"`)) {
			own = line // most are Own's, and nothing can hang on another's yet
			continue
		}
		s.take(own)
		own = jsonl.Row{}
		s.take(line)
		if last != "" && s.rows[last] != nil {
			return nil
		}
	}
	s.take(own)
	return nil
}

func (s *Sides) take(line jsonl.Row) {
	w := readRow(line)
	if w == nil {
		return
	}
	on := s.rows[w.parent]
	if w.By == "" || w.By == s.Own.Entrypoint {
		for ; on != nil && !on.known; on = s.rows[on.parent] {
			on.known = true
		}
		if w.At >= s.Own.Started {
			s.tip, s.Wrote = w.ID, w.At
		}
		return
	}
	if w.base = w.parent; on != nil {
		w.base = on.base
	}
	s.rows[w.ID] = w
	if len(wordsOf(line)) > 0 {
		s.said = append(s.said, w)
	}
}

// readRow is nil for a row that is no part of the main conversation.
func readRow(line jsonl.Row) *row {
	var v struct {
		UUID, ParentUUID, LogicalParentUUID string // the last after a compaction, which has no parent
		Entrypoint, Timestamp               string
		IsSidechain                         bool
	}
	if json.Unmarshal(line.Data, &v) != nil || v.UUID == "" || v.IsSidechain {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, v.Timestamp)
	if err != nil {
		return nil
	}
	return &row{Said: Said{ID: v.UUID, Off: line.Off, At: at.UnixMilli(), By: v.Entrypoint}, parent: cmp.Or(v.ParentUUID, v.LogicalParentUUID)}
}

// wordsOf is what the user or Claude says in a row. What Claude Code writes by
// itself as it opens a session or ends, a slash command and a tool's result are
// nobody's words.
func wordsOf(line jsonl.Row) []transcript.Event {
	v, err := transcript.Decode(line.Data)
	if err != nil {
		return nil
	}
	parsing.Lock()
	defer parsing.Unlock()
	switch v.Get("type").String() {
	case "assistant":
		return rows.Parse(v, transcript.Context{})
	case "user", "attachment": // the latter is a prompt that was written while Claude worked
		return slices.DeleteFunc(rows.Parse(v, transcript.Context{}), func(e transcript.Event) bool { return e.Kind != "user" || e.User.Source != "prompt" })
	}
	return nil
}

// Unknown is what other programs said and Own doesn't know, oldest first.
func (s *Sides) Unknown() (all []Said) {
	for _, w := range s.said {
		if !w.known {
			w.Apart = s.tip != "" && w.base != s.tip
			all = append(all, w.Said)
		}
	}
	return all
}

// Knows says that Own's conversation goes on from what was said in the row id.
func (s *Sides) Knows(id string) bool { return s.rows[id] != nil && s.rows[id].known }

// Words are one text of the user's, or of Claude's.
type Words struct {
	Agent bool
	Text  string
}

// ReadWords reads what a session's file has from the offset from up to the row
// last that a program with the entrypoint own doesn't know, oldest first, without
// tools and their results.
func ReadWords(path, own string, from int64, last string) (all []Words, err error) {
	r, err := jsonl.Open(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	r.Max = sidesRow
	s := &Sides{Own: Holder{Entrypoint: own}, off: from, rows: make(map[string]*row)}
	if err := s.read(r, last); err != nil {
		return nil, err
	} else if s.rows[last] == nil {
		return nil, errors.New("the file doesn't have them where they were")
	}
	for _, w := range s.Unknown() {
		line, _, err := r.Next(w.Off)
		if err != nil {
			return nil, err
		}
		for _, e := range wordsOf(line) {
			if e.User != nil && e.User.Text != "" {
				all = append(all, Words{Text: e.User.Text})
			} else if e.Text != nil && e.Text.Text != "" {
				all = append(all, Words{Agent: true, Text: e.Text.Text})
			}
		}
	}
	return all, nil
}
