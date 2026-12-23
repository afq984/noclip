package boxes

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// ask is a line of a script: the CLI's request to use a tool, with the fields
// that say what kind it is.
func ask(id, tool, more string) string {
	return fmt.Sprintf(`printf '%%s\n' '{"type":"control_request","request_id":"%s","request":{"subtype":"can_use_tool",`+
		`"tool_name":"%s","tool_use_id":"use-%s","input":{}%s}}' | tee -a "$dir/out"; `, id, tool, id, more)
}

// hears keeps the next line the agent is sent.
const hears = `read -r line || exit 7; printf '%s\n' "$line" >>"$dir/in"; `

func requestID(n int) string { return claude.LineID("test", "request", fmt.Sprint(n)) }

// sent is what an agent was sent after its Initialize, one answer to a line.
func sent(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(dir + "/in")
	check(t, err)
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")[1:]
}

// refuses reports whether a line is the refusal of the request.
func refuses(line string, n int, why string) bool {
	return strings.Contains(line, `"request_id":"`+requestID(n)+`"`) && strings.Contains(line, `"behavior":"deny"`) &&
		strings.Contains(line, "noclip refused this") && strings.Contains(line, why)
}

// A request for permission is refused once, in a turn and between turns, also
// with a damaged mark, and is never an open question. The agent's own questions
// and what isn't recognised get nothing.
func TestRefusePermission(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	const own = `,"requires_user_interaction":true`
	dir := f.agent(t, id, "a", "wait go; "+
		ask(requestID(1), "Bash", `,"decision_reason":"Dangerous."`)+hears+
		ask(requestID(1), "Bash", "")+ // said again
		ask(requestID(2), "AskUserQuestion", own)+
		ask(requestID(3), "ExitPlanMode", "")+
		ask(requestID(4), "mcp__server__tool", own)+
		ask(requestID(5), "Bash", `,"requires_user_interaction":null`)+hears+
		strings.Replace(ask(requestID(6), "Bash", ""), "can_use_tool", "elicitation", 1)+
		// The last one is asked in a turn.
		`printf '{"type":"command_lifecycle","command_uuid":"`+requestID(8)+`","state":"started"}\n' | tee -a "$dir/out"; `+
		ask(requestID(7), "Write", `,"requires_user_interaction":false`)+hears+
		`touch "$dir/done"; wait quit`)
	until(t, "ready", func() bool { return strings.HasPrefix(f.run(t, id, "a"), "ready") })
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	until(t, "both refusals", func() bool { _, err := os.Stat(dir + "/done"); return err == nil })
	f.quiet(id, "a")
	got := sent(t, dir)
	if len(got) != 3 || !refuses(got[0], 1, "Its reason: Dangerous. Don't") || !refuses(got[1], 5, "A rule in the settings asks.") ||
		!refuses(got[2], 7, "A rule in the settings asks.") {
		t.Fatal("was sent", got)
	}
	var questions, saved int
	check(t, f.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_events WHERE kind='question' AND question IN (?,?,?)),
		(SELECT count(*) FROM box_requests WHERE kind='refuse')`, requestID(1), requestID(5), requestID(7)).Scan(&questions, &saved))
	var turns string
	check(t, f.db.DB.QueryRow(`SELECT group_concat(coalesce(turn,'')<>'' ORDER BY end_offset) FROM box_events WHERE kind='permission'`).Scan(&turns))
	if turns != "0,0,0,1" {
		t.Error("asked in turns", turns)
	}
	if questions != 0 || saved != 3 {
		t.Error(questions, "questions,", saved, "refusals saved")
	}
}

// The hub ends between seeing a request and saving its refusal, or between
// saving and writing it. The next one refuses it, once.
func TestRefuseAfterRestart(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(fmt.Sprint("saved ", saved), func(t *testing.T) {
			f := liveFleet(t, 1)
			id := f.ids[0]
			// A temporary trigger goes with the hub, which reopens the store.
			f.exec(t, "CREATE TEMP TRIGGER cut BEFORE INSERT ON box_requests WHEN new.kind='refuse' BEGIN SELECT RAISE(ABORT,'cut'); END")
			dir := f.agent(t, id, "a", ask(requestID(1), "Bash", "")+hears+`touch "$dir/done"; wait quit`)
			until(t, "the request", func() (seen bool) {
				check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE kind='permission'").Scan(&seen))
				return seen
			})
			f.hub(t)
			if saved {
				var k child
				check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts").Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
				w, err := refusal(k, permission{request: requestID(1)})
				check(t, err)
				_, send, err := (records{f.db}).recordInput(t.Context(), w, false)
				check(t, err)
				if !send {
					t.Fatal("not saved")
				}
			}
			check(t, f.m.SetRunning(t.Context(), id, f.s, true))
			until(t, "the refusal", func() bool { _, err := os.Stat(dir + "/done"); return err == nil })
			f.quiet(id, "a")
			if got := sent(t, dir); len(got) != 1 || !refuses(got[0], 1, "") {
				t.Fatal("was sent", got)
			}
			var outcomes string
			check(t, f.db.DB.QueryRow(`SELECT group_concat(i.outcome) FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
				WHERE r.kind='refuse'`).Scan(&outcomes))
			want := "written"
			if saved {
				want = "notWritten,written"
			}
			if outcomes != want {
				t.Error("outcomes", outcomes)
			}
		})
	}
}

// An agent whose output is faulted takes no input, so nothing is owed to it, or
// the loop would try, and log, for as long as it runs.
func TestRefuseFaulted(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.exec(t, "CREATE TEMP TRIGGER cut BEFORE INSERT ON box_requests WHEN new.kind='refuse' BEGIN SELECT RAISE(ABORT,'cut'); END")
	f.agent(t, id, "a", ask(requestID(1), "Bash", "")+"wait quit")
	until(t, "the request", func() (seen bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE kind='permission'").Scan(&seen))
		return seen
	})
	var k child
	check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts").Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
	owed := func() bool {
		_, ok, err := records{f.db}.owedRefusal(t.Context(), k)
		check(t, err)
		return ok
	}
	if !owed() {
		t.Fatal("nothing is owed")
	}
	f.exec(t, fmt.Sprintf(`INSERT INTO box_stream_ranges(box,instance,process,stream,kind,start_offset,code,reason)
		VALUES('%s','%s',%d,'stdout','fault',0,'test','')`, k.Box, k.Instance, k.Process))
	if owed() {
		t.Error("a faulted agent is owed a refusal")
	}
}

// Kill the hub at random moments while agents ask. Each request is refused
// exactly once.
func TestRefuseKilledHub(t *testing.T) {
	const requests = 4
	script := ""
	for n := range requests {
		script += ask(requestID(n), "Bash", "") + hears + "sleep .05; "
	}
	if os.Getenv(superviseCut) != "" {
		superviseWorker(t, func(m *Manager, id string, s Setup) {
			m.mu.Lock()
			r := m.routers[id]
			m.mu.Unlock()
			if r == nil || !m.open(id) {
				return
			}
			dir, err := os.MkdirTemp(os.Getenv(liveCut), "")
			check(t, err)
			startAgent(t.Context(), r, rand.Text(), script, dir)
		})
		return
	}
	dirs := t.TempDir()
	t.Setenv(liveCut, dirs)
	f := newFleet(t, 4)
	for _, id := range f.ids {
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	}
	life := 200 * time.Millisecond
	f.killed(t, func(hubs int) time.Duration {
		var all int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_processes").Scan(&all))
		if all >= 30 && hubs >= 30 || hubs == 200 {
			return 0
		} else if all < hubs {
			life += 100 * time.Millisecond
		}
		return life
	})
	f.hub(t)
	until(t, "the agents to be released", func() (done bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*)=0 FROM box_processes WHERE forget_state<>'forgotten'").Scan(&done))
		return done
	})
	files, err := filepath.Glob(filepath.Join(dirs, "*", "in"))
	check(t, err)
	for _, name := range files {
		got := sent(t, filepath.Dir(name))
		if len(got) != requests {
			t.Errorf("%s: sent %d refusals", name, len(got))
			continue
		}
		for n, line := range got {
			if !refuses(line, n, "") {
				t.Errorf("%s: answer %d is %s", name, n, line)
			}
		}
	}
	var again, unwritten int
	check(t, f.db.DB.QueryRow(`SELECT count(*) FILTER (WHERE i.outcome='notWritten'),count(*) FILTER (WHERE i.outcome<>'written')
		FROM box_requests r JOIN box_inputs i USING(box,source,request_key) WHERE r.kind='refuse'`).Scan(&again, &unwritten))
	t.Logf("%d agents, %d refusals cut off before their write", len(files), again)
	if len(files) < 30 || unwritten != again {
		t.Errorf("%d agents, %d refusals unsettled", len(files), unwritten-again)
	}
}
