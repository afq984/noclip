package codex

import (
	"encoding/json"
	"reflect"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// Codex ends no command with its turn, nor with an Interrupt of that, and says as each ends.
// So its items alone tell what goes on after a turn. (docs/design/adapter-codex.md)

// command is one that runs, as the app gets it (hub.BoxTask).
type command struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Description string `json:"description,omitempty"`
	StartedAt   int64  `json:"startedAt,omitempty"` // ms, by Codex's clock
	// InTurn says that no turn has ended since it began.
	InTurn bool `json:"inTurn,omitempty"`
}

// background is the commands that go on after a turn (hub.BoxBackground).
type background struct {
	Commands int       `json:"commands"`
	Tasks    []command `json:"tasks"` // as many as fit into maxTasks
}

const (
	maxTasks = 3 << 10  // the encoded background.Tasks
	maxWords = 6 << 10  // the encoded state.Runs, to take another with its words
	maxRuns  = 16 << 10 // and without. Codex has no more than 64 commands run
)

// ran follows the thread's commands by an item that begins or ends.
func (s *state) ran(out *adapter.Output, params json.RawMessage, ended bool) {
	var p struct {
		StartedAtMS int64
		Item        struct{ ID, Type, Command string }
	}
	json.Unmarshal(params, &p) // An end counts whatever form the other fields have.
	if p.Item.Type != "commandExecution" {
		return
	}
	s.Runs = slices.DeleteFunc(s.Runs, func(c command) bool { return c.ID == p.Item.ID })
	if !ended {
		c := command{ID: p.Item.ID, Kind: "command", Description: head(script(p.Item.Command), 200), StartedAt: p.StartedAtMS, InTurn: true}
		if !add(&s.Runs, c, maxWords) {
			c.Description = ""
			add(&s.Runs, c, maxRuns)
		}
	}
	s.recount(out)
}

// outlast has the commands go on without the turn that ends, and says how many do. Codex ends
// those of a review with it and doesn't say so.
func (s *state) outlast(out *adapter.Output, review bool) int {
	if review {
		s.Runs = slices.DeleteFunc(s.Runs, func(c command) bool { return c.InTurn })
	}
	for i := range s.Runs {
		s.Runs[i].InTurn = false
	}
	s.recount(out)
	if s.Background == nil {
		return 0
	}
	return s.Background.Commands
}

func (s *state) recount(out *adapter.Output) {
	var b *background
	for _, c := range s.Runs {
		if c.InTurn {
			continue
		}
		if b == nil {
			b = new(background)
		}
		if len(b.Tasks) == b.Commands { // else one that is listed could have to go for an older one
			add(&b.Tasks, c, maxTasks)
		}
		b.Commands++
	}
	out.Recounted = out.Recounted || !reflect.DeepEqual(s.Background, b)
	s.Background = b
}

// add lists c if the encoded list is no longer than most then.
func add(list *[]command, c command, most int) bool {
	all := append(slices.Clone(*list), c)
	if b, _ := json.Marshal(all); len(b) > most {
		return false
	}
	*list = all
	return true
}
