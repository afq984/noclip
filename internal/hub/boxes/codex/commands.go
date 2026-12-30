package codex

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Codex's protocol has no commands, but requests that do what some of its terminal's do. Two begin
// a turn of their own, and end the one that is open. A skill goes along with a message.
const (
	Compact = "compact"
	Review  = "review"
)

const compactStart, reviewStart, skillsList = "thread/compact/start", "review/start", "skills/list"

// Skill is one that a message uses, by where its SKILL.md is.
type Skill struct{ Name, Path string }

func (s *Skill) good() bool { return s == nil || goodName(s.Name) && directory(s.Path) }

func goodName(name string) bool {
	return name != "" && len(name) <= 128 && utf8.ValidString(name) && !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// CompactLine begins a turn that shortens what the model gets of the conversation so far. The
// answer doesn't name the turn.
func CompactLine(id, thread string) (adapter.Line, error) {
	if !uuid.MatchString(thread) {
		return adapter.Line{}, ErrInput
	}
	return request(id, compactStart, object{"threadId": thread})
}

// ReviewLine begins a turn that reviews the changes which aren't committed, or what of says.
func ReviewLine(id, thread, of string) (adapter.Line, error) {
	if !uuid.MatchString(thread) || !utf8.ValidString(of) {
		return adapter.Line{}, ErrInput
	}
	target := object{"type": "uncommittedChanges"}
	if of = strings.TrimSpace(of); of != "" {
		target = object{"type": "custom", "instructions": of}
	}
	return request(id, reviewStart, object{"threadId": thread, "target": target})
}

// SkillsLine asks which skills there are in a folder, after so many changes. The answer tells that
// number again: one from before the last change says nothing of now.
func SkillsLine(id, folder string, changes int) (adapter.Line, error) {
	if !directory(folder) || changes < 0 || !uuid.MatchString(id) {
		return adapter.Line{}, ErrInput
	}
	b, err := json.Marshal(object{"id": fmt.Sprintf("%s/%d:%s", skillsList, changes, id), "method": skillsList, "params": object{"cwds": []string{folder}}})
	return adapter.Line{ID: id, Bytes: append(b, '\n')}, err
}

// maxAsks is how often Codex is asked for its skills, if it fails to say them.
const maxAsks = 3

// skills takes the answer to a SkillsLine. ok is false for one that's out of date, or is no use
// and is asked for again. Once that was tried enough, no skill can be used: what noclip had may be
// gone, and Codex would leave it out without a word.
func (s *state) skills(changes string, result json.RawMessage) (list []SlashCommand, ok bool) {
	if changes != fmt.Sprint(s.Changes) || s.Listed {
		return nil, false
	}
	if list, ok = commands(result); !ok {
		if s.Unsaid++; s.Unsaid < maxAsks {
			s.Changes++
			return nil, false
		}
		list = Commands()
	}
	s.Listed, s.Unsaid = true, 0
	return list, true
}

// SlashCommand is what an agent takes as a command, in the hub's words.
type SlashCommand struct {
	Name        string `json:"name"`
	Hint        string `json:"hint,omitempty"`
	Description string `json:"description,omitempty"`
	Own         bool   `json:"own,omitempty"`   // of the user's or the folder's, not of Codex's
	Files       bool   `json:"files,omitempty"` // the user's files and comments can go with it
	Bare        bool   `json:"bare,omitempty"`  // it takes no words
	Alone       bool   `json:"alone,omitempty"` // it has a turn of its own, which takes no message
	Path        string `json:"path,omitempty"`  // of a skill
	Gone        bool   `json:"gone,omitempty"`  // it was such a skill, and isn't any more
}

// KeepGone adds to a new list the skills that only the old one has, as gone: a message can still
// name one, which Codex would take for plain words.
func KeepGone(old, now []SlashCommand) []SlashCommand {
	gone := 0
	for _, c := range old {
		if c.Path != "" && gone < maxGone && !slices.ContainsFunc(now, func(n SlashCommand) bool { return n.Name == c.Name }) {
			now = append(now, SlashCommand{Name: c.Name, Path: c.Path, Gone: true})
			gone++
		}
	}
	return now
}

// Lists says whether noclip has the agent's skills as they are now, and how often Codex has said
// that they changed, or couldn't say them.
func Lists(saved []byte) (listed bool, changes int) {
	var s state
	json.Unmarshal(saved, &s)
	return s.Listed, s.Changes
}

// Commands are those that each Codex has.
func Commands() []SlashCommand {
	return []SlashCommand{
		{Name: Compact, Bare: true, Alone: true, Description: "Shorten the conversation so far, to free up context."},
		{Name: Review, Hint: "[what to look at]", Alone: true, Description: "Review the uncommitted changes, or what you name."},
	}
}

// TerminalOnly are the commands of Codex's terminal that its protocol has nothing for, or that noclip
// doesn't do yet: all that the menu of 0.180.0 has but /model, which is noclip's picker, and some
// that it hides (measured).
var TerminalOnly = strings.Fields(`agents approve apps archive btw cd clear config copy daemon debug-config delete diff exit
	experimental export fast feedback fork goal hooks ide import init keymap logout mcp memories mention new permissions
	persistent personality pets plan plugins ps pwd quit raw rc recap rename resume side skills status statusline stop
	subagents theme title tui usage vim voice warnings worktree`)

const maxSkills = 200

// maxGone is far more than go while a draft is open. The longest gone are forgotten first, and the
// name of one is a plain word again.
const maxGone = 5000

// commands has the user's skills and the folder's first, then Codex's own. Of two with one name the
// first counts, and Codex's commands before any skill, as in its terminal.
func commands(result json.RawMessage) ([]SlashCommand, bool) {
	var said struct {
		Data []struct {
			Skills []struct {
				Name, Description, Path, Scope string
				Enabled                        bool
				Interface                      struct{ ShortDescription string }
			}
		}
	}
	if json.Unmarshal(result, &said) != nil {
		return nil, false
	}
	own, theirs, had := []SlashCommand(nil), Commands(), map[string]bool{Compact: true, Review: true}
	for _, d := range said.Data {
		for _, s := range d.Skills {
			if !s.Enabled || had[s.Name] || !(&Skill{s.Name, s.Path}).good() || len(had) == maxSkills {
				continue
			}
			had[s.Name] = true
			c := SlashCommand{Name: s.Name, Description: head(oneLine(cmp.Or(s.Interface.ShortDescription, s.Description)), 200), Files: true, Path: s.Path}
			if c.Own = s.Scope != "system"; c.Own {
				own = append(own, c)
			} else {
				theirs = append(theirs, c)
			}
		}
	}
	return slices.Concat(own, theirs), true
}

func oneLine(text string) string {
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

// Slash is the word that a text begins with as a command does, as "review" for "/review the tests",
// and what follows. A path has another slash, and is none.
func Slash(text string) (name, rest string, ok bool) {
	text, ok = strings.CutPrefix(text, "/")
	name = text
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		name, rest = text[:i], strings.TrimSpace(text[i:])
	}
	return name, rest, ok && goodName(name) && !strings.Contains(name, "/")
}

// TurnOf is the command of Codex's that a text is, if that begins a turn of its own, or "". A
// /compact takes no words, so with some it's none.
func TurnOf(text string) string {
	switch name, rest, ok := Slash(text); {
	case ok && name == Compact && rest == "", ok && name == Review:
		return name
	}
	return ""
}

// compaction is the type of the item that is a compact turn's first.
const compaction = "contextCompaction"

// begunBy says whether the last turn can be that of a /compact with no turn yet: its first item is
// this, and no other request began it.
func (s *state) begunBy(first string) bool {
	return s.Turn != "" && s.Turn != s.Claimed && s.First == first
}

// compacts says that Codex took the /compact with its last turn.
func (s *state) compacts(end int64) adapter.Observation {
	o := adapter.Observation{Kind: "receipt", Correlation: s.Compacts, Turn: strings.Clone(s.Turn), End: end, Payload: payload(object{"command": Compact})}
	if s.Compacts, s.Claimed = "", s.Turn; s.Turn != s.Ended {
		s.Alone = s.Turn
	}
	return o
}

// OpenTurn is what an Interrupt of this turn has to name. A review has another turn within its
// own, and only that one can be interrupted (measured). It isn't told yet if a moment later
// Codex will have named it.
func OpenTurn(saved []byte, turn string) (names string, told bool) {
	var s state
	if json.Unmarshal(saved, &s) != nil || s.Alone != turn || !s.Reviews {
		return turn, true
	}
	return cmp.Or(s.Inner, turn), s.Inner != ""
}

// Said is what Codex told noclip of a conversation, and its file doesn't have.
type Said struct {
	Asked []Asked          // all, in order
	Begun map[string]Begun // by the turn
}

// Begun is the user's command that began a turn, and the ID of the line that it went as.
type Begun struct{ Line, Command string }

func (s Said) with(rows []conv.Entry) []conv.Entry {
	return withAsked(withBegun(rows, s.Begun), s.Asked)
}

// withBegun names the row that shows a command by the line that it went as. Of a /compact that is
// what it did. Where it did nothing, only the end of the turn is filed, so the command goes above.
func withBegun(rows []conv.Entry, begun map[string]Begun) []conv.Entry {
	for i, e := range rows {
		what, rest, _ := strings.Cut(keyOf(e), ":")
		turn, _, _ := strings.Cut(rest, ":")
		b, ok := begun[turn]
		switch {
		case !ok || what != map[string]string{Compact: rowCompacted, Review: rowReview}[b.Command] && (what != rowEnd || b.Command != Compact):
			continue
		case what == rowEnd:
			e.Events = slices.Insert(slices.Clone(e.Events), 0, transcript.Event{ID: e.Events[0].ID, TS: e.Events[0].TS, Kind: "user",
				User: &transcript.UserMsg{Source: "command", Clip: transcript.Clip{Text: "/" + Compact}}})
		default:
			e.Events = slices.Clone(e.Events)
		}
		e.Events[0].UID = b.Line
		if u := e.Events[0].User; u != nil {
			// What the records say of the line, they say of this message.
			sent := *u
			sent.Sends = []string{b.Line}
			e.Events[0].User = &sent
		}
		rows[i] = e
	}
	return rows
}

// What a row says of its turn, with which its name begins: that it's a review, that it compacted,
// or that it ended early.
const rowReview, rowCompacted, rowEnd = "review", "compacted", "end"

// turnRow names such a row by its turn, or is "" for another.
func turnRow(v *transcript.Value, id int64) string {
	p := v.Get("payload")
	turn := p.Get("turn_id").String()
	switch typ := p.Get("type").String(); {
	case v.Get("type").String() == "compacted":
		if turn = p.Get("resume_metadata", "last_started_turn_id").String(); turn != "" {
			return fmt.Sprintf("%s:%s:%d", rowCompacted, turn, id) // Codex compacts by itself, too, and more than once in a turn
		}
	case turn == "":
	case typ == "turn_aborted", typ == "task_complete":
		return rowEnd + ":" + turn
	case typ == "item_completed" && p.Get("item", "type").String() == "EnteredReviewMode":
		return rowReview + ":" + turn
	}
	return ""
}
