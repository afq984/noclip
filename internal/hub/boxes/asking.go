package boxes

// The hub asks a harness for its models when somebody is about to pick one, so a new model shows
// without an agent that tells it. It runs the host's program, as for an agent there, but in a new
// home that has a copy of the login and nothing else. So none of the user's hooks and MCP servers
// start, and the user's home stays as it is.

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/creds"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

const listHolds = 5 * time.Minute // for so long a harness isn't asked again for what its server told

// Of one asking: when it's ended, and how long Claude Code can take to hear from its server. Only
// tests change them.
var askLimit, hearLimit = 20 * time.Second, 5 * time.Second

// ErrNotTold means that a harness was asked for its models and told none.
var ErrNotTold = errors.New("the harness told no models")

// question is how a harness is asked for its models.
type question struct {
	// begin is the program in the user's home, and what it's sent at once, which has so many answers.
	begin   func(home, folder string) (client.Command, []byte, error)
	answers int
	env     string
	// heard is a file in its home and the word that is in it once its server has told the models.
	// None: its list is never another one. (Measured with 2.1.358, 0.180.0 and 1.6.7.)
	heard [2]string
	// again asks once more when it has heard, as its first answer doesn't wait for that. nil: it does.
	again func(id string) (adapter.Line, error)
}

// askID is the ID of a line that asks.
func askID(n int) string { return adapter.LineID("", "models", fmt.Sprint(n)) }

var questions = map[string]question{
	"claude": {
		begin: func(home, folder string) (client.Command, []byte, error) {
			cmd, err := claude.Command(home, claude.Start{Operation: claude.Create, Snapshot: claude.SnapshotDefault,
				Session: askID(0), Folder: folder, Mode: claude.ModeNoAsk, StockText: " "}) // no model reads it
			hello, bad := claude.InitializeLine(askID(0))
			return cmd, hello.Bytes, errors.Join(err, bad)
		},
		answers: 1,
		// Or it connects to the MCP servers of the user's account on claude.ai.
		env:   "ENABLE_CLAUDEAI_MCP_SERVERS=false",
		heard: [2]string{".claude.json", "additionalModelOptionsAnsweredAt"},
		again: func(id string) (adapter.Line, error) { return claude.ModelLine(id, "models", "") },
	},
	"codex": {
		begin: func(home, folder string) (client.Command, []byte, error) {
			cmd, err := codex.Command(home, codex.Start{Folder: folder})
			hello, bad := codex.InitializeLine(askID(0))
			list, worse := codex.ModelsLine(askID(1))
			return cmd, slices.Concat(hello.Bytes, []byte("{\"method\":\"initialized\"}\n"), list.Bytes), errors.Join(err, bad, worse)
		},
		answers: 2,
		heard:   [2]string{".codex/models_cache.json", "models"},
	},
	"agy": {
		begin: func(home, folder string) (client.Command, []byte, error) {
			cmd, err := agy.Command(home, agy.Start{Folder: folder})
			hello, bad := agy.InitializeLine(askID(0))
			list, worse := agy.SessionLine(askID(1), agy.Start{Folder: folder}, agy.Capabilities{})
			return cmd, slices.Concat(hello.Bytes, list.Bytes), errors.Join(err, bad, worse)
		},
		answers: 2,
		env:     "AGY_CLI_DISABLE_AUTO_UPDATE=true",
	},
}

// lastList is when a harness's server last told its models, and the asking that is under way.
type lastList struct {
	sync.Mutex
	at  time.Time
	ask func() error
}

// AskModels asks a harness for its models, and returns once its list is saved. home is the user's.
// Nothing is asked if its server told them within listHolds. An asking goes on without whoever
// wanted it, and whoever wants one meanwhile has its result: on a network that never answers they
// don't queue up.
func (m *Manager) AskModels(home, harness string) error {
	q, ok := questions[harness]
	if !ok || !report(harness).Models {
		return ErrNoModels
	}
	m.mu.Lock()
	if m.routers == nil || m.store == nil {
		m.mu.Unlock()
		return ErrNotOpen
	}
	m.actions.Add(1)
	m.mu.Unlock()
	defer m.actions.Done()
	v, _ := m.lists.LoadOrStore(harness, new(lastList))
	last := v.(*lastList)
	last.Lock()
	if since := time.Since(last.at); since >= 0 && since < listHolds {
		last.Unlock()
		return nil
	}
	if last.ask == nil {
		last.ask = sync.OnceValue(func() error {
			server, err := m.askNow(q, home, harness)
			last.Lock()
			defer last.Unlock()
			last.ask = nil
			if server {
				last.at = time.Now().Round(0) // the clock on the wall goes on while the computer sleeps
			}
			return err
		})
	}
	ask := last.ask
	last.Unlock()
	return ask()
}

// askNow saves what the harness tells, and says whether its server told it.
func (m *Manager) askNow(q question, home, harness string) (server bool, err error) {
	ctx, cancel := context.WithTimeout(m.ctx, askLimit)
	defer cancel()
	list, server, err := m.ask(ctx, q, home, harness)
	if err != nil {
		if m.ctx.Err() != nil {
			return false, ErrNotTold
		}
		log.Printf("%s was asked for its models: %v", harness, err) // with nothing that it printed
		return false, cmp.Or(m.store.Tx(m.ctx, func(c *sql.Conn) error {
			_, err := c.ExecContext(m.ctx, "UPDATE harness_lists SET asked=0 WHERE harness=?", harness)
			return err
		}), ErrNotTold)
	}
	if err := m.store.Tx(m.ctx, func(c *sql.Conn) error { return saveOffered(m.ctx, c, harness, list, server) }); err != nil {
		return false, err
	}
	m.modelsChanged()
	return server, nil
}

// askHomes is where the homes are made: in memory, for the user alone.
func askHomes(runtime string) string { return filepath.Join(runtime, "noclip", "models") }

// ask runs the harness in a home of its own, and says whether its server told the list.
func (m *Manager) ask(ctx context.Context, q question, user, harness string) (list []adapter.Model, server bool, err error) {
	login, err := creds.Read(user, creds.Harness(harness))
	if err != nil { // without one, some tell the models they're built with
		log.Printf("%s is asked for its models without its login: %v", harness, err)
	}
	if err := os.Mkdir(askHomes(m.runtime), 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, false, err
	}
	home, err := os.MkdirTemp(askHomes(m.runtime), harness+"-")
	if err != nil {
		return nil, false, err
	}
	defer func() {
		// A process that it started can write until it has ended, too.
		for end := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			left := os.RemoveAll(home)
			if left == nil {
				return
			}
			if time.Now().After(end) {
				log.Printf("the copy of a login can't be deleted until the hub starts again: %v", left)
				return
			}
		}
	}()
	if err := login.Lend(home, creds.Harness(harness)); err != nil {
		return nil, false, err
	}
	folder := filepath.Join(home, "work")
	if err := os.Mkdir(folder, 0700); err != nil {
		return nil, false, err
	}
	command, lines, err := q.begin(user, folder)
	if err != nil {
		return nil, false, err
	}
	cmd := exec.CommandContext(ctx, command.Args[0], command.Args[1:]...)
	cmd.Dir, cmd.Env = folder, append(command.Env, "HOME="+home, q.env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, false, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	cmd.Cancel = func() error {
		out.Close() // which also ends the reading if something else has it open
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	defer cmd.Wait()
	defer cmd.Cancel()

	if _, err := in.Write(lines); err != nil {
		return nil, false, err
	}
	told := adapter.Input{Harness: harness}
	if !codecs[harness].assigns { // none begins, but the decoder wants one
		told.Session = askID(0)
	}
	if list, err = toldModels(out, &told, q.answers); err != nil {
		return nil, false, err
	}
	heard := func() bool {
		b, err := os.ReadFile(filepath.Join(home, q.heard[0]))
		return q.heard[0] == "" || err == nil && bytes.Contains(b, []byte(q.heard[1]))
	}
	if q.again == nil {
		return list, heard(), nil
	}
	for end := time.Now().Add(hearLimit); !heard(); time.Sleep(20 * time.Millisecond) {
		if ctx.Err() != nil || time.Now().After(end) {
			return list, false, nil
		}
	}
	line, err := q.again(askID(q.answers))
	if err != nil {
		return nil, false, err
	}
	if _, err := in.Write(line.Bytes); err != nil {
		return nil, false, err
	}
	list, err = toldModels(out, &told, 1)
	return list, true, err
}

// toldModels reads up to the models in what a harness answers, and gives up after so many answers
// without one. in is what was read before, and then also what came now.
func toldModels(out io.Reader, in *adapter.Input, answers int) ([]adapter.Model, error) {
	buf := make([]byte, 64<<10)
	for {
		n, err := out.Read(buf)
		in.Stdout = append(in.Stdout, buf[:n]...)
		d, bad := codecs[in.Harness].decode(*in)
		if bad != nil || len(d.Faults) > 0 {
			return nil, errors.New("what it says can't be read")
		}
		in.Stdout = in.Stdout[d.Stdout:]
		in.Checkpoint = adapter.Checkpoint{Stdout: in.Checkpoint.Stdout + d.Stdout, Version: d.Version, State: d.State}
		for _, o := range d.Observations {
			var said struct{ Models []adapter.Model }
			json.Unmarshal(o.Payload, &said) // what is damaged is as if it weren't said
			if len(said.Models) > 0 {
				return said.Models, nil
			}
			if o.Kind == "control" || o.Kind == "session" {
				answers--
			}
		}
		if answers <= 0 {
			return nil, errors.New("it lists none")
		}
		if err != nil {
			return nil, errors.New("it ended, or took too long")
		}
	}
}
