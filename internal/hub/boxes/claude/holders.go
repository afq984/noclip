package claude

// Who has a session of the user's own open on this computer. The hub reads this
// in the user's home itself, as often as it likes: a helper's run in the box
// costs a process and several saves.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// Holder is a live process that Claude Code lists with the session it has open.
// It wrote the entry itself, so Entrypoint and Started are only its word.
type Holder struct {
	PID        int
	Session    string
	Entrypoint string // how it was started: Terminal, or for one with -p "sdk-cli"
	Started    int64  // Unix milliseconds
}

// Terminal is the entrypoint of a Claude Code in a terminal.
const Terminal = "cli"

// Holders reads the registry in home by ParseRegistry's rules, for processes in
// the hub's own PID domain. bad has, by PID, why the entry of a live process
// can't be judged, as while Claude Code writes it.
func Holders(home string) (all []Holder, bad map[int]string, err error) {
	dir := filepath.Join(home, ".claude", "sessions")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	machine, _ := os.ReadFile("/etc/machine-id") // left empty by the CLI too
	space, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return nil, nil, err
	}
	bad = make(map[int]string)
	domain := "linux:" + strings.TrimSpace(string(machine)) + ":" + space
	for _, f := range files {
		m := entryName.FindStringSubmatch(f.Name())
		if m == nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + m[1] + "/stat")
		if err != nil {
			continue // no such process, or it ended meanwhile
		}
		entry, err := readEntry(filepath.Join(dir, f.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		session, why := "", "unreadable"
		if err == nil {
			session, why = judge(domain, m[1], entry, stat)
		}
		pid, _ := strconv.Atoi(m[1]) // its form is checked
		if why != "" {
			bad[pid] = why
			continue
		} else if session == "" {
			continue
		}
		var said struct {
			Entrypoint string
			StartedAt  int64
		}
		json.Unmarshal(entry, &said) // what isn't in this form stays zero
		all = append(all, Holder{pid, session, said.Entrypoint, said.StartedAt})
	}
	return all, bad, nil
}

// readEntry reads one byte more than an entry may have, so that judge sees it.
func readEntry(path string) ([]byte, error) {
	f, err := jsonl.OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxEntry+1))
}

// Others splits the holders of session into noclip's own run and the rest. Its
// own isn't in a terminal, and was there first: a start is refused while another
// has the session. One holder alone is taken for its own, also a terminal: if a
// later Claude Code calls noclip's runs that too, no message must wait for it.
func Others(all []Holder, session string) (own Holder, others []Holder) {
	for _, h := range all {
		if h.Session == session {
			others = append(others, h)
		}
	}
	if len(others) == 0 {
		return Holder{}, nil
	}
	slices.SortFunc(others, func(a, b Holder) int {
		if t := a.Entrypoint == Terminal; t != (b.Entrypoint == Terminal) {
			if t {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.Started, b.Started), cmp.Compare(a.PID, b.PID))
	})
	return others[0], others[1:]
}

const (
	// saidWithin is how far back from a file's end the last words are looked for.
	saidWithin = 16 << 20
	// saidRow is the longest row that is read for them.
	saidRow = 8 << 20
)

// SaidElsewhere says whether the last words in a session's file, the user's or
// Claude's, are of a program with another entrypoint than own, and newer than it.
// Then own doesn't know them, and a Resume goes on from them. by is that
// entrypoint, or empty. A second program with own's can't be told from it. What
// Claude Code writes by itself when it opens a session or ends is nobody's words.
func SaidElsewhere(path string, own Holder) (by string, err error) {
	if own.Entrypoint == "" || own.Started == 0 {
		return "", nil // it can't be told
	}
	r, err := jsonl.Open(path)
	if err != nil {
		return "", err
	}
	defer r.Close()
	r.Max = saidRow
	for off := r.End; r.End-off < saidWithin; {
		row, ok, err := r.Prev(off)
		if err != nil || !ok {
			return "", err
		}
		off = row.Off
		if !bytes.Contains(row.Data, []byte(`"type":"user"`)) && !bytes.Contains(row.Data, []byte(`"type":"assistant"`)) {
			continue // most of a file's bytes are in other rows
		}
		v, err := transcript.Decode(row.Data)
		if err != nil || !spoken(v) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, v.Get("timestamp").String())
		if by = v.Get("entrypoint").String(); err != nil || at.UnixMilli() < own.Started || by == own.Entrypoint {
			by = ""
		}
		return by, nil
	}
	return "", nil
}

// spoken says whether a row is the user's words or Claude's, of the main conversation.
func spoken(v *transcript.Value) bool {
	typ := v.Get("type").String()
	if typ != "user" && typ != "assistant" {
		return false
	}
	parsing.Lock()
	defer parsing.Unlock()
	events := rows.Parse(v, transcript.Context{})
	if typ == "assistant" {
		return len(events) > 0
	}
	return slices.ContainsFunc(events, func(e transcript.Event) bool { return e.Kind == "user" && e.User.Source == "prompt" })
}
