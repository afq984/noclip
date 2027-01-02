package boxes

// What an agent asks for with noclip-api: a message to another agent, or a new
// one with its first message (docs/design/agent-messages.md). Both are saved as
// held messages, under the asking agent's own keys.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/launch"
)

// AgentRequest is a start or a send. Box, Agent and Run say who asks, from a
// token the caller has checked, as it has the form of the rest.
type AgentRequest struct {
	Box, Agent, Run             string
	Key                         string // the command's, its own for each request
	To                          string // send: the receiver's ID; "" for a start
	Name, Folder, Model, Effort string // start
	Harness                     string // start: the new agent's, or "" for that of the one that asks
	Text                        string // as the agent wrote it
}

// asked is what a start that an agent asked for has beside the app's: who asked,
// noclip's line above the message, and what a repeat is compared by.
type asked struct {
	AgentRequest
	heading, sum string
}

// Each of these, and ErrNotOpen, ErrNotOffered, ErrFolder and ErrKeyReused, says
// that nothing is saved. After any other error it may be.
var (
	ErrCallerGone = errors.New("your run is over or being stopped, so nothing was saved")
	ErrStarting   = errors.New("the agent is still starting")
	ErrNotRunning = errors.New("the agent isn't running, so this wasn't saved")
	ErrQueueFull  = errors.New("8 messages from agents already wait for that agent, so this one wasn't saved; " +
		"end your turn instead of sending it again")
	// ErrStopped is ErrNotRunning where the user can still start the agent again.
	ErrStopped = fmt.Errorf("%w, and a message from the user can start it again", ErrNotRunning)
)

// An agent's open messages from other agents, counted apart from the user's.
// noclip's own notices take a source that is neither, as "noclip:…", so that no
// full queue loses one.
const agentQueue = 8

const agentSource = "agent:"

// fromAgent says whether a source is an agent's, which no paired device backs.
func fromAgent(source string) bool {
	id, ok := strings.CutPrefix(source, agentSource)
	return ok && addressable(id)
}

// The record's rid and the digest of what was asked. Neither holds anything that
// can change between two tries, such as a run or a name.
func (q AgentRequest) record() (rid, sum string) {
	hash := func(fields ...string) []byte {
		h := sha256.New()
		for _, field := range fields {
			h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
			h.Write([]byte(field))
		}
		return h.Sum(nil)
	}
	asked := []string{"noclip-msg/1", q.To, q.Name, q.Folder, q.Model, q.Text}
	if q.Harness != "" { // the others keep the digest that is saved with them
		asked = append(asked, q.Harness)
	}
	if q.Effort != "" { // tagged as two fields so it can never collide with Harness or alter digests without Effort
		asked = append(asked, "effort", q.Effort)
	}
	return fmt.Sprintf("b%x", hash("noclip-msg/1", q.Box, q.Agent, q.Key)), string(hash(asked...))
}

// SaveAgentRequest saves a start or a send once for each agent and key, and
// returns the new agent or the receiver. A saved key is answered first, whatever
// has changed since. Else allow decides, outside any transaction, and its error
// comes back as it is. ctx must outlive the asking connection, as in StartAgent.
func (m *Manager) SaveAgentRequest(ctx context.Context, s Setup, q AgentRequest, allow func() error) (string, error) {
	m.mu.Lock()
	if m.ctx.Err() != nil || m.store == nil {
		m.mu.Unlock()
		return "", ErrUnknown
	}
	db := records{m.store}
	m.actions.Add(1)
	m.mu.Unlock()
	defer m.actions.Done()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defer context.AfterFunc(m.ctx, cancel)()
	// A saved key is answered without waiting, also while the call that saved it
	// still runs. One at a time for an agent otherwise, and looked up again then.
	rid, sum := q.record()
	saved := func() (string, error) {
		var was []byte
		var agent string
		err := db.db.DB.QueryRowContext(context.WithoutCancel(ctx), "SELECT req_sha,agent FROM box_sends WHERE device_id=? AND rid=?",
			agentSource+q.Agent, rid).Scan(&was, &agent)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return "", nil
		case err != nil:
			return "", fmt.Errorf("%w: %w", ErrUnknown, err)
		case string(was) != sum:
			return "", ErrKeyReused
		}
		return agent, nil
	}
	if agent, err := saved(); agent != "" || err != nil {
		return agent, err
	}
	lock, _ := m.asking.LoadOrStore(q.Box+"/"+q.Agent, new(sync.Mutex))
	turn := lock.(*sync.Mutex)
	turn.Lock()
	defer turn.Unlock()
	if agent, err := saved(); agent != "" || err != nil {
		return agent, err
	}
	if err := allow(); err != nil {
		return "", err
	}
	if q.To == "" {
		return m.saveAgentStart(ctx, s, q, rid, sum)
	}
	if err := m.saveAgentSend(ctx, q, rid, sum); err != nil {
		return "", err
	}
	m.Wake(q.Box) // the loop sends what is held
	return q.To, nil
}

// callerRuns checks, in the transaction that saves, that the run which asks is
// still its agent's and takes input: a stopped agent writes nothing more.
func callerRuns(ctx context.Context, c *sql.Conn, q AgentRequest) error {
	var runs bool
	err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_drivers d
		JOIN box_starts s USING(box,job,agent,harness) JOIN box_processes p USING(box,instance,process)
		JOIN box_instances i USING(box,instance) JOIN boxes b ON b.id=d.box
		WHERE d.box=? AND d.agent=? AND d.job=? AND d.disposition='live' AND b.phase='running' AND i.retired_at IS NULL
		AND p.input_state='open' AND p.exit_code IS NULL AND p.exit_unknown=0)`, q.Box, q.Agent, q.Run).Scan(&runs)
	if err == nil && !runs {
		return ErrCallerGone
	}
	return err
}

func (m *Manager) saveAgentSend(ctx context.Context, q AgentRequest, rid, sum string) error {
	db, ctx, r, done := m.taking(ctx, q.Box)
	defer done()
	if db.db == nil {
		return ErrNotOpen
	}
	msg := boxSend{Device: agentSource + q.Agent, RID: rid, Box: q.Box, Agent: q.To, Kind: "text", Text: q.Text, sum: sum}
	// The line's heading needs how the two stand to each other, which never changes.
	var name string
	if err := db.db.DB.QueryRowContext(ctx, "SELECT coalesce(max("+ShownName+"),'') FROM box_drivers d WHERE d.box=? AND d.agent=?",
		q.Box, q.Agent).Scan(&name); err != nil {
		return err
	}
	relation := "another agent"
	var mine, theirs bool
	const startedBy = `SELECT EXISTS (SELECT 1 FROM ` + starts + ` WHERE box=? AND agent=? AND starter=? AND operation<>'resume')`
	if err := db.db.DB.QueryRowContext(ctx, startedBy, q.Box, q.Agent, q.To).Scan(&mine); err != nil {
		return err
	}
	if err := db.db.DB.QueryRowContext(ctx, startedBy, q.Box, q.To, q.Agent).Scan(&theirs); err != nil {
		return err
	}
	if mine {
		relation = "an agent you started"
	} else if theirs {
		relation = "the agent that started you"
	}
	said := msg
	said.Text = heading(relation, q.Agent, name) + quote(q.Text)
	harness, err := db.harnessOf(ctx, q.Box, q.To)
	if err != nil {
		return err
	}
	line, err := said.lineFor(harness)
	if err != nil {
		return err
	}
	err = db.db.Tx(ctx, func(c *sql.Conn) error {
		if err := callerRuns(ctx, c, q); err != nil {
			return err
		}
		err := c.QueryRowContext(ctx, "SELECT job FROM box_drivers WHERE box=? AND agent=?", q.Box, q.To).Scan(&msg.Run)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotRunning
		} else if err != nil {
			return err
		}
		k, reason, err := target(ctx, c, msg, r != nil)
		switch {
		case errors.Is(err, sendError("box_unavailable")):
			return ErrNotOpen
		case errors.Is(err, sendError("agent_starting")):
			return ErrStarting
		case err != nil:
			return err
		case reason != "":
			return ErrNotRunning
		}
		var waiting int
		if err := c.QueryRowContext(ctx, openSends, k.Box, k.Job, k.Instance, k.Process, agentSource).Scan(&waiting); err != nil {
			return err
		}
		if waiting >= agentQueue {
			if ok, err := awaits(ctx, c, k, msg.Device, nil); err != nil {
				return err
			} else if !ok {
				return ErrQueueFull
			}
		}
		_, err = saveSend(ctx, c, msg, k, "", line)
		return err
	})
	if errors.Is(err, ErrNotRunning) {
		// Not for one that is gone from the list, can't be resumed, or was stopped by noclip.
		if a, e := readAgent(ctx, db.db, q.Box, q.To); e == nil && !a.Removed && a.Driver != nil && a.Driver.Resume && a.Driver.CutOff == "" {
			return ErrStopped
		}
	}
	return err
}

// A new agent gets its starter's harness, folder and mode, and the model that was
// chosen for its starter, by the user or by the agent that started that one,
// unless the starter names another. For Codex the effort chosen with it goes along.
// The folder is one that the user could start it in, as the box or the host has it.
// An agent of another harness gets that one's own model, and its own mode if its
// starter's is one that asks for nothing, as every mode on the host is (docs/decisions.md).
func (m *Manager) saveAgentStart(ctx context.Context, s Setup, q AgentRequest, rid, sum string) (string, error) {
	var harness, folder, mode, name string
	err := m.store.DB.QueryRowContext(ctx, `SELECT s.harness,s.folder,s.mode,`+ShownName+` FROM `+starts+` s
		JOIN box_drivers d USING(box,agent) WHERE s.box=? AND s.job=? AND s.agent=?`,
		q.Box, q.Run, q.Agent).Scan(&harness, &folder, &mode, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCallerGone
	} else if err != nil {
		return "", err
	}
	if q.Folder != "" && path.Clean(q.Folder) != folder {
		if folder = q.Folder; q.Box != launch.HostID {
			// The box says first if it's there: what refuses it below may have no reason to tell.
			open := m.opened(q.Box)
			if open == nil {
				return "", ErrNotOpen
			}
			if !ValidFolder(folder) {
				return "", ErrFolder
			}
			if _, err := open.look(ctx, inHome(open.home, folder)); err != nil {
				return "", err
			}
		}
	}
	// The start would refuse it too, but as a fault to try again.
	if q.Name != "" && !agentwire.ValidName(q.Name) || q.Model != "" && !agentwire.ValidModel(q.Model) ||
		q.Effort != "" && !agentwire.ValidModel(q.Effort) {
		return "", ErrNotOffered
	}
	other := q.Harness != "" && q.Harness != harness
	if !keepsTo(harness, mode) || other && (!codecs[harness].offered || mode == "" || mode != codecs[harness].noAsk) {
		return "", ErrNotOffered
	}
	if other || len(report(harness).Modes) == 0 {
		mode = ""
	}
	model, effort := q.Model, q.Effort
	if model == "" && !other {
		if model, err = chosen(ctx, m.store.DB, q.Box, q.Agent, "model"); err != nil {
			return "", err
		}
		// One of Claude Code's has the effort of the user's settings.
		if effort == "" && model != "" && harness != "claude" {
			if effort, err = chosen(ctx, m.store.DB, q.Box, q.Agent, "effort"); err != nil {
				return "", err
			}
			if codecs[harness].setModel != nil && effort != "" {
				if list, err := (records{m.store}).offered(ctx, harness); err != nil {
					return "", err
				} else if m, ok := listedModel(list, model); ok && len(m.Efforts) == 0 {
					effort = ""
				}
			}
		}
	}
	source := agentSource + q.Agent
	got, err := m.StartAgent(ctx, s, AgentStart{Device: source, Key: q.Key, Box: q.Box, Harness: cmp.Or(q.Harness, harness),
		Folder: folder, Mode: mode, Model: model, Effort: effort, Name: q.Name,
		Message: StartMessage{RID: rid, Text: q.Text},
		asked:   &asked{q, heading("the agent that started you", q.Agent, name), sum}})
	return got.Agent, err
}

// heading is noclip's line above an agent's text.
func heading(relation, id, name string) string {
	return headingStart + relation + ", " + named(id, name) + headingEnd + "\n\n"
}

// named is an agent's ID and name in a line of noclip's. An agent chose the
// name, so it keeps nothing that could end its quotation, break the line or pass
// for noclip's tag.
func named(id, name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case !unicode.IsGraphic(r):
			return -1
		case r == '"':
			return '\''
		case r == '[':
			return '('
		case r == ']':
			return ')'
		}
		return r
	}, name)
	if name == "" {
		return id
	}
	return id + `, named "` + name + `"`
}

// quoteMark stands before every line of an agent's text, so that nothing in it
// can pass for a line of noclip's or the user's, and where it ends is plain.
const quoteMark = "> "

// lines cuts a text after everything that ends a line for some reader.
func lines(text string) (out []string) {
	start := 0
	for i, r := range text {
		switch r {
		case '\r':
			if strings.HasPrefix(text[i+1:], "\n") {
				continue
			}
		case '\n', '\v', '\f', '\u0085', '\u2028', '\u2029':
		default:
			continue
		}
		end := i + utf8.RuneLen(r)
		out, start = append(out, text[start:end]), end
	}
	return append(out, text[start:])
}

func quote(text string) string { return quoteMark + strings.Join(lines(text), quoteMark) }

// unquote gives back the text that was quoted. It isn't ok if a line has no mark.
func unquote(quoted string) (string, bool) {
	var text strings.Builder
	for _, line := range lines(quoted) {
		rest, ok := strings.CutPrefix(line, quoteMark)
		if !ok {
			return "", false
		}
		text.WriteString(rest)
	}
	return text.String(), true
}
