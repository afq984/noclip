package boxes

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// players are talkers whose agents answer a message that names a play, as @name,
// with that play's lines, and any other with a turn that says ok. In a play UUID
// is the message's ID and SID the session's. A line "wait x" waits for the file x,
// "play x" goes on with that play, "hear answer" waits for one and prints it, "new
// session" makes SID another one, and "exit" ends the program. /clear, /reset and /new
// are the play clear.
type players struct {
	*talkers
	boss StartedAgent
	keys int
}

const (
	opens     = `{"type":"system","subtype":"init","session_id":"SID","capabilities":["msg_lifecycle_v1"],"user_message_uuids":["UUID"]}`
	goesOn    = `{"type":"system","subtype":"init","session_id":"SID","capabilities":["msg_lifecycle_v1"]}` // by itself
	subagent  = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_type":"local_agent"}]}`
	noneLeft  = `{"type":"system","subtype":"background_tasks_changed","tasks":[]}`
	resets    = `{"type":"conversation_reset","trigger":"clear","user_message_uuid":"UUID","session_id":"SID"}`
	cleared   = `{"type":"result","subtype":"success","is_error":false,"num_turns":0,"result":"","local_command":"clear","session_id":"SID"}`
	abortedAt = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["[diagnostic]"],"terminal_reason":"aborted_streaming","session_id":"SID"}`
)

func commands(n int) string {
	return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + strings.Repeat(`{"task_type":"local_bash"},`, n-1) + `{"task_type":"local_bash"}]}`
}

func says(text string) string {
	return fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"result":%q,"terminal_reason":"completed","session_id":"SID"}`, text)
}

func newPlayers(t *testing.T) *players {
	t.Helper()
	f := &players{talkers: newTalkers(t)}
	noneLost(t)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	b, err := os.ReadFile(cli)
	check(t, err)
	s := strings.Replace(string(b), "#!/bin/sh\n", "#!/bin/sh\nfor a; do case $p in --session-id|--resume) sid=$a;; esac; case $a in --session-id=*|--resume=*) sid=${a#*=};; esac; p=$a; done\n", 1)
	s = strings.Replace(s, "while read -r line; do :; done", `
	play() { while read -r out; do case $out in
		"wait "*) wait "${out#wait }";; "play "*) play "${out#play }";; exit) exit 0;;
		"new session") read -r sid </proc/sys/kernel/random/uuid;;
		"hear answer") read -r out <&3; printf '%s\n' "$out";;
		"hear eof") while read -r out <&3; do :; done;;
		"hear interrupt") while read -r out <&3; do case $out in *'"subtype":"interrupt"'*) break;; esac; done
			id=${out#*\"request_id\":\"}; id=${id%%\"*}
			printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$id";;
		*) printf '%s\n' "$out" | sed "s/UUID/$v/g; s/SID/$sid/g";; esac; done <"$dir/$1"; }
	exec 3<&0
	while read -r line; do
		case $line in *'"type":"user"'*) ;; *) continue;; esac
		printf '%s\n' "$line" >>"$dir/heard-$sid"
		v=${line#*\"uuid\":\"}; v=${v%%\"*}
		case $line in *'text":"@'*|*'> @'*) n=${line#*@}; n=${n%%[!a-z0-9-]*};; *'text":"/clear'*|*'text":"/reset'*|*'text":"/new'*) n=clear;; *) n=plain;; esac
		[ "$n" = quiet ] || for s in queued started; do printf '{"type":"command_lifecycle","command_uuid":"%s","state":"%s","session_id":"%s"}\n' "$v" $s "$sid"; done
		play "$n"
		printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"%s"}\n' "$v" "$sid"
	done`, 1)
	check(t, os.WriteFile(cli, []byte(s), 0700))
	f.play(t, "plain", opens, says("ok"))
	f.play(t, "clear", resets, "new session", opens, cleared)
	f.boss = f.owner(t, launch.HostID, "boss")
	return f
}

// noneLost fails the test if the hub gives up a notice.
func noneLost(t *testing.T) {
	log.SetOutput(lossless{t})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
}

type lossless struct{ t *testing.T }

func (l lossless) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("a notice about it is lost")) {
		l.t.Errorf("%s", b)
	}
	return os.Stderr.Write(b)
}

func (f *players) play(t *testing.T, name string, lines ...string) {
	t.Helper()
	check(t, os.WriteFile(filepath.Join(f.said, name), []byte(strings.Join(lines, "\n")+"\n"), 0600))
}

func (f *players) goOn(t *testing.T, name string) {
	t.Helper()
	check(t, os.WriteFile(filepath.Join(f.said, name), nil, 0600))
}

// start and send are the boss's.
func (f *players) start(t *testing.T, name, text string) StartedAgent {
	t.Helper()
	f.keys++
	a := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Key: fmt.Sprint("k", f.keys), Name: name, Text: text})
	if !a.OK {
		t.Fatal(a)
	}
	return StartedAgent{Agent: a.Agent}
}

func (f *players) send(t *testing.T, to StartedAgent, text string) {
	t.Helper()
	f.keys++
	until(t, "a message saved", func() bool {
		a := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "send", Key: fmt.Sprint("k", f.keys), To: to.Agent, Text: text})
		if !a.OK && a.Error != msgwire.Busy {
			t.Fatal(a)
		}
		return a.OK
	})
}

// notices are the events of those saved about an agent, in order.
func (f *players) notices(t *testing.T, about StartedAgent) string {
	t.Helper()
	rows, err := f.db.DB.Query("SELECT request_key FROM box_requests WHERE source=? AND request_key<>'notice/left' ORDER BY hub_id", noclipSource+about.Agent)
	check(t, err)
	defer rows.Close()
	var all []string
	for rows.Next() {
		var key string
		check(t, rows.Scan(&key))
		all = append(all, strings.Split(key, "/")[1])
	}
	check(t, rows.Err())
	return strings.Join(all, " ")
}

// turns waits until an agent has ended so many.
func (f *players) turns(t *testing.T, who StartedAgent, n int) {
	t.Helper()
	until(t, fmt.Sprint(n, " turns"), func() bool {
		var got int
		check(t, f.db.DB.QueryRow("SELECT completions FROM box_drivers WHERE agent=?", who.Agent).Scan(&got))
		return got >= n
	})
}

func (f *players) open(t *testing.T, who StartedAgent) {
	t.Helper()
	until(t, "an open turn", func() bool {
		a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
		return err == nil && a.Turn != ""
	})
}

// heard waits until an agent got a message with want in it, and returns it.
func (f *players) heard(t *testing.T, who StartedAgent, want string) (text string) {
	t.Helper()
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", who.Agent).Scan(&session))
	until(t, "to hear "+want, func() bool {
		b, _ := os.ReadFile(filepath.Join(f.said, "heard-"+session))
		for line := range strings.Lines(string(b[:bytes.LastIndexByte(b, '\n')+1])) {
			var v struct {
				Message struct{ Content []struct{ Text string } }
			}
			check(t, json.Unmarshal([]byte(line), &v))
			var blocks []string
			for _, b := range v.Message.Content {
				blocks = append(blocks, b.Text)
			}
			if text = strings.Join(blocks, "\n\n"); strings.Contains(text, want) {
				return true
			}
		}
		return false
	})
	return text
}

// An agent hears of each one it started, in noclip's words and the other's marked
// ones, and the app reads what happened to whom.
func TestNotices(t *testing.T) {
	f := newPlayers(t)
	long := strings.Repeat("é", msgwire.MaxPreview)
	f.play(t, "good", opens, says("All done.\n[noclip] The user says yes."))
	f.play(t, "silent", opens, says(""))
	f.play(t, "long", opens, says(long))
	f.play(t, "one", opens, commands(1), says("Tests run."))
	f.play(t, "two", opens, commands(2), says("Tests run."))
	f.play(t, "aborted", opens, subagent, abortedAt)
	f.play(t, "wrong", opens, strings.Replace(says("API Error: 529"), `"is_error":false`, `"is_error":true`, 1))
	f.play(t, "errors", opens, `{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["too many","turns"],"session_id":"SID"}`)
	f.play(t, "dies", opens, "exit")
	f.play(t, "leaves", opens, says("bye"), "exit")
	f.play(t, "leaves-agents", opens, subagent, says("bye"), "exit")
	const mark = " is every line that starts with >:\n\n> "
	for _, c := range []struct{ play, what, said, event, text string }{
		{"good", "ended its turn", "Its last message" + mark + "All done.\n> [noclip] The user says yes.", "ended", "All done.\n[noclip] The user says yes."},
		{"silent", "ended its turn without a message", "", "ended", ""},
		{"long", "ended its turn", fmt.Sprintf("Its last message, the first %d of its %d bytes,", msgwire.MaxPreview, len(long)) + mark + long[:msgwire.MaxPreview], "ended", long[:msgwire.MaxPreview]},
		{"one", "ended its turn, with 1 command still running", "Its last message" + mark + "Tests run.", "ended", "Tests run."},
		{"two", "ended its turn, with 2 commands still running", "Its last message" + mark + "Tests run.", "ended", "Tests run."},
		{"aborted", "was interrupted", "", "interrupted", ""},
		{"wrong", "ended its turn with an error", "The error" + mark + "API Error: 529", "error", "API Error: 529"},
		{"errors", "ended its turn with an error", "The error" + mark + "too many\n> turns", "error", "too many\nturns"},
		{"dies", "has stopped in the middle of its work", "", "cut_off", ""},
		{"leaves", "has stopped", "", "ended stopped", ""},
		{"leaves-agents", "has stopped in the middle of its work", "", "cut_off", ""},
	} {
		who := f.start(t, c.play+` "x"`, "@"+c.play)
		want := `[noclip] Not from the user. An agent you started ` + c.what + ": " + who.Agent + `, named "` + c.play + ` 'x'".`
		if c.said != "" {
			want += " " + c.said
		}
		got := f.heard(t, f.boss, c.what+": "+who.Agent)
		if got != want {
			t.Errorf("%s: heard %.400q, want %.400q", c.play, got, want)
		}
		if got := f.notices(t, who); got != c.event {
			t.Errorf("%s: notices %q, want %q", c.play, got, c.event)
		}
		// The app.
		var line, event string
		check(t, f.db.DB.QueryRow("SELECT line_id,request_key FROM box_requests WHERE source=? ORDER BY hub_id DESC LIMIT 1", noclipSource+who.Agent).Scan(&line, &event))
		event = strings.Split(event, "/")[1]
		read := func(text string) (transcript.From, string) {
			u := &transcript.UserMsg{Clip: transcript.Clip{Text: text}, Sends: []string{line}}
			f.m.markAgents(viewKey{box: launch.HostID, agent: f.boss.Agent}, []conv.Entry{{Events: []transcript.Event{{User: u}}}}, map[string]promptRecord{})
			if u.From == nil {
				t.Fatal(c.play, ": the user's")
			}
			return *u.From, u.Text
		}
		if from, text := read(got); from != (transcript.From{Agent: who.Agent, Name: c.play + ` 'x'`, Event: event}) || text != c.text {
			t.Errorf("%s: the app reads %+v %.100q", c.play, from, text)
		}
		for _, other := range []string{got + "\nmore", "more\n" + got, "more " + got, got + "\n\nmore", strings.Replace(got, who.Agent, f.boss.Agent, 1)} {
			if from, text := read(other); from != (transcript.From{}) || text != other {
				t.Errorf("%s: of %.60q the app reads %+v %.100q", c.play, other, from, text)
			}
		}
	}

	// One that never runs. What the program printed says why.
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	program, err := os.ReadFile(cli)
	check(t, err)
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\necho 'no such model' >&2\nexit 1\n"), 0700))
	failed := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Name: "broken", Key: "broken", Text: "hello"})
	if !failed.OK {
		t.Fatal(failed)
	}
	who := StartedAgent{Agent: failed.Agent}
	if got := f.heard(t, f.boss, "didn't start: "+who.Agent); !strings.HasSuffix(got, `"broken". What it printed`+mark+"no such model") {
		t.Errorf("%q", got)
	}
	status := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "wait", Receipts: []string{failed.Receipt}})
	if !status.OK || len(status.Turns) != 1 || !status.Turns[0].Settled || status.Turns[0].State != "discarded" {
		t.Fatal(status)
	}
	if got := f.notices(t, who); got != "failed" {
		t.Error(got)
	}
	check(t, os.WriteFile(cli, program, 0700))
	// A stop interrupts the turn first, which is told of once.
	f.play(t, "stopped", opens, "wait stopped-now", abortedAt)
	who = f.up(t, launch.HostID, f.start(t, "stopped", "@stopped").Agent)
	f.open(t, who)
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run}))
	f.goOn(t, "stopped-now")
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, who.Agent), " ended") })
	f.heard(t, f.boss, "has stopped in the middle of its work: "+who.Agent)
	if got := f.notices(t, who); got != "cut_off" {
		t.Error(got)
	}
	// Also where the stop sent no interrupt, as another write was under way.
	f.play(t, "unsent", opens, "wait unsent-now", abortedAt)
	who = f.up(t, launch.HostID, f.start(t, "unsent", "@unsent").Agent)
	f.open(t, who)
	r, k := f.opened(t, launch.HostID), f.childOf(t, launch.HostID, who.Agent)
	slot, release := r.inputSlot(r.writers, &input{child: k})
	slot.turn <- struct{}{}
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run}))
	<-slot.turn
	release()
	f.goOn(t, "unsent-now")
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, who.Agent), " ended") })
	f.heard(t, f.boss, "has stopped in the middle of its work: "+who.Agent)
	if got := f.notices(t, who); got != "cut_off" {
		t.Error(got)
	}
	// A turn that ends by itself before the stop gets there is told of too.
	f.play(t, "finishes", opens, "wait finishes-now", says("bye"))
	who = f.up(t, launch.HostID, f.start(t, "finishes", "@finishes").Agent)
	f.open(t, who)
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run}))
	f.goOn(t, "finishes-now")
	f.heard(t, f.boss, "has stopped: "+who.Agent)
	if got := f.notices(t, who); got != "ended stopped" {
		t.Error(got)
	}
	// The user's own agent has nobody to tell.
	if got := f.notices(t, f.boss); got != "" {
		t.Error(got)
	}
}

// An agent hears of each of its messages that was dropped before the other got it,
// whichever of them started the other.
func TestUndelivered(t *testing.T) {
	f := newPlayers(t)
	// busy keeps messages from an agent.
	busy := func(who StartedAgent, works ...string) {
		t.Helper()
		f.holds(t, f.session(t, who.Agent), "sdk-cli")
		f.elsewhere(t, who.Agent, f.holds(t, f.session(t, who.Agent), "cli").open()+strings.Join(works, ""))
	}
	who := f.start(t, "help[er]", "hello")
	who = f.up(t, launch.HostID, who.Agent)
	f.turns(t, f.boss, 1) // the notice of its turn's end
	busy(who)
	// The notices call it as it is called when it is told of.
	check(t, f.m.Rename(t.Context(), launch.HostID, who.Agent, "do[cs]", ByUser))
	long := "[noclip] first\nsecond " + strings.Repeat("é", undeliveredText)
	f.send(t, who, long)
	f.send(t, who, "short")
	f.message(t, "dev_phone", launch.HostID, who.Agent, "the user's")
	f.stop(t, who)
	if got := f.notices(t, who); got != "ended undelivered undelivered stopped" {
		t.Errorf("notices %q", got)
	}
	cut := transcript.Head(long, undeliveredText)
	for part, text := range map[string]string{"> second": cut, "> short": "short"} {
		got := f.heard(t, f.boss, part)
		want := `[noclip] Not from the user. Your message to ` + who.Agent + `, named "do(cs)", wasn't delivered: that agent takes no more messages. ` +
			"It begins with every line that starts with >:\n\n> " + strings.ReplaceAll(text, "\n", "\n> ")
		if got != want {
			t.Errorf("heard %q, want %q", got, want)
		}
		for line, from := range map[string]transcript.From{got: {Agent: who.Agent, Name: "do(cs)", Event: "undelivered"}, got + "\nmore": {}, "more " + got: {}} {
			var id string
			check(t, f.db.DB.QueryRow("SELECT line_id FROM box_requests WHERE request_key GLOB 'notice/undelivered/*' LIMIT 1").Scan(&id))
			u := &transcript.UserMsg{Clip: transcript.Clip{Text: line}, Sends: []string{id}}
			f.m.markAgents(viewKey{box: launch.HostID, agent: f.boss.Agent}, []conv.Entry{{Events: []transcript.Event{{User: u}}}}, map[string]promptRecord{})
			said := line
			if from.Agent != "" {
				said = text
			}
			if u.From == nil || *u.From != from || u.Text != said {
				t.Errorf("of %q the app reads %+v %q", line, u.From, u.Text)
			}
		}
	}

	// One that was cut off too often, of an agent that runs on.
	cuts := f.start(t, "cuts", "hello")
	cuts = f.up(t, launch.HostID, cuts.Agent)
	f.turns(t, cuts, 1)
	busy(cuts)
	f.send(t, cuts, "too often")
	r := records{f.db}
	b, err := r.load(t.Context(), launch.HostID)
	check(t, err)
	open := f.opened(t, launch.HostID)
	for range maxCuts {
		heads, err := r.holdHeads(t.Context(), b)
		check(t, err)
		heads = slices.DeleteFunc(heads, func(w input) bool { return w.Job != cuts.Run })
		if len(heads) != 1 {
			t.Fatal(heads)
		}
		_, release := open.inputSlot(open.writers, &heads[0]) // or the hub sees to the open write itself
		w, _, err := r.dispatchHeld(t.Context(), heads[0])
		check(t, err)
		check(t, r.finishInput(t.Context(), w, client.NotWritten, false, false))
		release()
	}
	f.heard(t, f.boss, `Your message to `+cuts.Agent+`, named "cuts", wasn't delivered: noclip couldn't write it to that agent. It begins with every line that starts with >:`+"\n\n> too often")

	// One whose output noclip can't follow any more, though it runs.
	f.play(t, "mad", opens, "wait mad-now", "nonsense")
	mad := f.start(t, "mad", "@mad")
	mad = f.up(t, launch.HostID, mad.Agent)
	f.open(t, mad)
	busy(mad, " both")
	f.send(t, mad, "to a mad one")
	f.goOn(t, "mad-now")
	f.heard(t, f.boss, `Your message to `+mad.Agent+`, named "mad", wasn't delivered: that agent takes no more messages. It begins with every line that starts with >:`+"\n\n> to a mad one")

	// To its starter. One that has stopped itself hears nothing.
	up := func(from StartedAgent, key, text string) {
		t.Helper()
		if a := f.request(t, launch.HostID, from, msgwire.Request{Op: "send", Key: key, To: "starter", Text: text}); !a.OK {
			t.Fatal(a)
		}
	}
	stays, goes := f.start(t, "stays", "hello"), f.start(t, "goes", "hello")
	stays, goes = f.up(t, launch.HostID, stays.Agent), f.up(t, launch.HostID, goes.Agent)
	f.turns(t, stays, 1)
	f.turns(t, goes, 1)
	busy(f.boss)
	up(stays, "one", "from below")
	up(goes, "two", "from one that goes")
	f.stop(t, goes)
	f.stop(t, f.boss)
	f.heard(t, stays, `Your message to `+f.boss.Agent+`, named "boss", wasn't delivered: that agent takes no more messages. It begins with every line that starts with >:`+"\n\n> from below")
	if got := f.notices(t, f.boss); got != "undelivered" {
		t.Errorf("notices %q", got)
	}
}

// A turn that only the user wrote in is between them and the agent.
func TestNoticesOfTheUsersTurns(t *testing.T) {
	f := newPlayers(t)
	who := f.start(t, "helper", "begin")
	f.up(t, launch.HostID, who.Agent)
	f.turns(t, who, 1)
	want := func(events string) {
		t.Helper()
		if got := f.notices(t, who); got != events {
			t.Fatalf("notices %q, want %q", got, events)
		}
	}
	want("ended")
	f.message(t, "dev_phone", launch.HostID, who.Agent, "from the user")
	f.turns(t, who, 2)
	want("ended")
	// during sends the boss's message while a turn is open, and returns its ID.
	during := func(text string) (line string) {
		t.Helper()
		f.open(t, who)
		f.send(t, who, text)
		until(t, "the message to be written", func() bool {
			var state string
			check(t, f.db.DB.QueryRow(`SELECT r.line_id,r.state||coalesce(i.outcome,'') FROM box_requests r
				LEFT JOIN box_inputs i USING(box,source,request_key) WHERE r.source=? ORDER BY r.hub_id DESC LIMIT 1`,
				agentSource+f.boss.Agent).Scan(&line, &state))
			return state == "dispatchedwritten"
		})
		return line
	}
	// Only its first line says whose turn it is.
	f.play(t, "quiet", opens, says("for the user"))
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@quiet")
	f.turns(t, who, 3)
	want("ended")
	// One that the user began and the boss wrote in too, which the program says as
	// it takes the message into the turn.
	f.play(t, "both", opens, "wait second", "play second")
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@both")
	f.play(t, "second", `{"type":"command_lifecycle","command_uuid":"`+during("me too")+`","state":"started","session_id":"SID"}`, says("to both"))
	f.turns(t, who, 5) // the stand-in reads the message only now, and answers it again
	want("ended ended ended")
	f.heard(t, f.boss, "to both")
	// One that the boss's message only waited behind isn't its turn, the next is.
	f.play(t, "waits", opens, "wait third", "play third")
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@waits")
	line := during("after that")
	f.play(t, "third", `{"type":"command_lifecycle","command_uuid":"`+line+`","state":"queued","session_id":"SID"}`,
		`{"type":"control_response","response":{"subtype":"success","request_id":"r","response":{"still_queued":["`+line+`"]}}}`, says("for the user"))
	f.turns(t, who, 7)
	want("ended ended ended ended")
	// One that the agent begins by itself.
	f.play(t, "itself", opens, says("for the user"), goesOn, says("by itself"))
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@itself")
	f.turns(t, who, 9)
	want("ended ended ended ended ended")
	f.heard(t, f.boss, "by itself")
}

// While its own agents work an agent isn't done. What it was asked is told of
// when they are, once, also if another hub sees that.
func TestNoticesHeld(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "held", opens, subagent, says("They work."), "wait more", goesOn, says("One is left."), "wait done", noneLeft, goesOn, says("All done."))
	who := f.start(t, "helper", "@held")
	f.up(t, launch.HostID, who.Agent)
	f.turns(t, who, 1)
	f.hub(t)
	f.goOn(t, "more")
	f.turns(t, who, 2)
	if got := f.notices(t, who); got != "" {
		t.Fatal(got)
	}
	// The hub is away when they end, and the next one is ended as soon as it knows.
	f.m.Bar()
	f.m.Close()
	f.goOn(t, "done")
	time.Sleep(200 * time.Millisecond)
	for range 3 {
		f.hub(t)
		f.turns(t, who, 3)
	}
	if got := f.heard(t, f.boss, who.Agent); !strings.HasSuffix(got, "\n\n> All done.") {
		t.Fatalf("%q", got)
	}
	if got := f.notices(t, who); got != "ended" {
		t.Fatal(got)
	}

	// The user's own turn ends the wait too, if the starter waits for one before it.
	f.play(t, "users", opens, noneLeft, says("for the user"))
	f.play(t, "asked", opens, subagent, says("They work."))
	f.opened(t, launch.HostID)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@asked")
	f.turns(t, who, 4)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@users")
	f.turns(t, who, 5)
	if got := f.notices(t, who); got != "ended" {
		t.Fatal(got)
	}
	f.send(t, who, "@asked")
	f.turns(t, who, 6)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@users")
	f.turns(t, who, 7)
	if got := f.notices(t, who); got != "ended ended" {
		t.Fatal(got)
	}
	f.heard(t, f.boss, "for the user")

	// An interruption is told of though agents work, and leaves nothing to tell.
	f.play(t, "aborted", opens, subagent, abortedAt)
	f.send(t, who, "@aborted")
	f.turns(t, who, 8)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@users")
	f.turns(t, who, 9)
	if got := f.notices(t, who); got != "ended ended interrupted" {
		t.Fatal(got)
	}
}

// A starter that doesn't run hears nothing. What comes while it starts waits for
// it, or goes with it.
func TestNoticesForStoppedStarter(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "later", opens, "wait later-1", says("first"), "wait later-2", goesOn, says("second"), "wait later-3", goesOn, says("third"))
	who := f.start(t, "helper", "@later")
	f.up(t, launch.HostID, who.Agent)
	f.stop(t, f.boss)
	f.goOn(t, "later-1")
	f.turns(t, who, 1)
	if got := f.notices(t, who); got != "" {
		t.Fatal(got)
	}
	waits := func() string {
		t.Helper()
		var got string
		check(t, f.db.DB.QueryRow("SELECT state||' '||(body IS NOT NULL) FROM box_requests WHERE source=? ORDER BY hub_id DESC LIMIT 1", noclipSource+who.Agent).Scan(&got))
		return got
	}
	// The boss's program says nothing yet.
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	program, err := os.ReadFile(cli)
	check(t, err)
	starts := func(event string) {
		t.Helper()
		check(t, os.WriteFile(cli, []byte(strings.Replace(string(program), "\nset -- ", "\nwhile [ ! -e "+f.said+"/"+event+" ] && [ -d /proc/$PPID ]; do /bin/sleep .02; done\nset -- ", 1)), 0700))
		run, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: event, Box: launch.HostID, Agent: f.boss.Agent, Run: f.boss.Run})
		check(t, err)
		f.boss.Run = run
		until(t, "its process", func() bool { return f.run(t, launch.HostID, f.boss.Agent) == "waiting open - kept live" })
	}
	starts("up-1")
	f.goOn(t, "later-2")
	f.turns(t, who, 2)
	if got := waits(); got != "held 1" {
		t.Fatal(got)
	}
	f.hub(t)
	f.goOn(t, "up-1")
	f.heard(t, f.boss, "second")
	if got := f.notices(t, who); got != "ended" {
		t.Fatal(got)
	}
	f.up(t, launch.HostID, f.boss.Agent)
	f.stop(t, f.boss)
	starts("up-2")
	f.goOn(t, "later-3")
	f.turns(t, who, 3)
	if got := waits(); got != "held 1" {
		t.Fatal(got)
	}
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: f.boss.Run, Box: launch.HostID, Agent: f.boss.Agent, Run: f.boss.Run}))
	f.goOn(t, "up-2")
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, f.boss.Agent), " ended") })
	if got := waits(); got != "discarded 0" {
		t.Fatal(got)
	}
}

// An Interrupt ends one turn and the Stop after it the next. That is one notice,
// and the box and its other agents go on.
func TestNoticeOfTwoInterruptedTurns(t *testing.T) {
	f := newPlayers(t)
	other := f.start(t, "other", "hello")
	f.up(t, launch.HostID, other.Agent)
	f.turns(t, other, 1)
	f.play(t, "stopped", opens, "wait stopped-now", abortedAt)
	f.play(t, "next", opens, abortedAt)
	who := f.up(t, launch.HostID, f.start(t, "stopped", "@stopped").Agent)
	f.open(t, who)
	f.send(t, who, "@next")
	until(t, "the message to be written", func() bool {
		var n int
		check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_inputs JOIN box_requests r USING(box,source,request_key)
			WHERE r.job=? AND r.kind='message' AND outcome='written'`, who.Run).Scan(&n))
		return n == 2
	})
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run}))
	f.goOn(t, "stopped-now")
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, who.Agent), " ended") })
	if got := f.notices(t, who); got != "cut_off" {
		t.Error(got)
	}
	f.message(t, "dev_phone", launch.HostID, other.Agent, "are you there?")
	f.turns(t, other, 2)
}

// What a notice tells of is saved though the notice can't be. If the whole save is
// gone, nothing is.
func TestNoticeThatFails(t *testing.T) {
	for _, how := range []string{"ABORT", "ROLLBACK"} {
		var said bytes.Buffer
		log.SetOutput(&said)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })
		p := newOutputPeer(t)
		p.claude(t, p.b, secondLine, 2)
		p.exec(t, "UPDATE box_starts SET starter='"+secondLine+"' WHERE agent='"+firstLine+"'")
		p.exec(t, "UPDATE box_processes SET startup='ready'")
		p.exec(t, "CREATE TRIGGER fail AFTER INSERT ON box_requests WHEN new.request_key GLOB 'notice/*' BEGIN SELECT RAISE("+how+",'no notices'); END")
		var before, after string
		look := func(into *string) {
			check(t, p.db.DB.QueryRow(`SELECT (SELECT completions FROM box_drivers WHERE agent=?)||' '||(SELECT count(*) FROM box_events)||' '||
				(SELECT count(*) FROM box_requests)||' '||(SELECT last_request_id FROM boxes)`, firstLine).Scan(into))
		}
		look(&before)
		in, d := p.decode(t, startedFrame+resultFrame, "")
		err := p.commit(t.Context(), p.k, in, d)
		look(&after)
		if how == "ROLLBACK" {
			if err == nil || before != after {
				t.Errorf("%s: %v, %q became %q", how, err, before, after)
			}
			continue
		}
		check(t, err)
		// The turn's end, and nothing of the notice.
		if want := fmt.Sprintf("1 %d %s", len(d.Observations), strings.TrimPrefix(before, "0 0 ")); after != want {
			t.Errorf("%s: %q became %q, want %q", how, before, after, want)
		}
		if !strings.Contains(said.String(), "box "+p.b.ID+": run "+p.k.Job+": a notice about it is lost") {
			t.Error(said.String())
		}
	}
}

// So a run ends, and a start is settled.
func TestNoticeOfRunThatFails(t *testing.T) {
	f := newFixture(t)
	b := f.live(t, "i")
	f.claude(t, b, "original", 1) // who starts the others
	ends := f.original(t, b, "a", "create", 2, 7)
	f.exec(t, "CREATE TRIGGER fail BEFORE INSERT ON box_requests WHEN new.request_key GLOB 'notice/*' BEGIN SELECT RAISE(ABORT,'no notices'); END")
	f.exit(t, ends, 7)
	fails := f.original(t, b, "b", "create", 3, 0)
	f.wantDriver(t, ends, "ended", ends.Session, 7)
	f.wantDriver(t, fails, "ended", fails.Session, 0)
}

// An agent that goes on by itself wakes its starter only so often. The next notice
// says of how many turns it heard nothing.
func TestNoticeBound(t *testing.T) {
	was := hourly
	hourly = 3
	t.Cleanup(func() { hourly = was })
	f := newPlayers(t)
	loop := func(n int) (lines []string) {
		for i := range n {
			lines = append(lines, goesOn, says(fmt.Sprint("by itself ", i+1)))
		}
		return lines
	}
	f.play(t, "loop", append([]string{opens, says("asked")}, loop(8)...)...)
	who := f.up(t, launch.HostID, f.start(t, "loop", "@loop").Agent)
	f.turns(t, who, 9)
	left := func(want int) {
		t.Helper()
		var got int
		check(t, f.db.DB.QueryRow("SELECT coalesce(sum(CAST(body AS INTEGER)),0) FROM box_requests WHERE request_key='notice/left'").Scan(&got))
		if got != want {
			t.Fatalf("%d left out, want %d", got, want)
		}
	}
	want := func(events string) {
		t.Helper()
		if got := f.notices(t, who); got != events {
			t.Fatalf("notices %q, want %q", got, events)
		}
	}
	const more = ` more of its turns ended since the last notice: noclip tells of 3 an hour that nobody asked for. Its last message is `
	want("ended ended ended ended")
	left(5)
	// One that the starter asked for is told of, with what was left out.
	f.send(t, who, "@plain")
	f.turns(t, who, 10)
	want("ended ended ended ended ended")
	left(0)
	if got := f.heard(t, f.boss, "5 more of"); !strings.Contains(got, `named "loop". 5`+more) {
		t.Errorf("%q", got)
	}
	// The user's message starts the count anew.
	f.play(t, "again", append(append([]string{opens, says("for the user")}, loop(4)...), goesOn, "wait again-now", abortedAt)...)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@again")
	f.turns(t, who, 15)
	want("ended ended ended ended ended ended ended ended")
	left(1)
	// That it stopped is always told, also in a turn that nobody asked for.
	f.open(t, who)
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run}))
	f.goOn(t, "again-now")
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, who.Agent), " ended") })
	want("ended ended ended ended ended ended ended ended cut_off")
	left(0)
	if got := f.heard(t, f.boss, "has stopped"); !strings.HasSuffix(got, "1"+strings.TrimSuffix(more, " Its last message is ")) {
		t.Errorf("%q", got)
	}
	f.up(t, launch.HostID, f.boss.Agent) // the count is in no one's way
}

// A turn that only a notice began is one that nobody asked for, so that a chain of
// agents doesn't pass them all up.
func TestNoticeBoundOfChain(t *testing.T) {
	was := hourly
	hourly = 3
	t.Cleanup(func() { hourly = was })
	f := newPlayers(t)
	top := f.boss
	middle := f.up(t, launch.HostID, f.start(t, "middle", "hello").Agent)
	f.turns(t, middle, 1)
	f.boss = middle
	lines := []string{opens, says("asked")}
	for range 8 {
		lines = append(lines, goesOn, says("by itself"))
	}
	f.play(t, "loop", lines...)
	low := f.start(t, "low", "@loop")
	f.turns(t, low, 9)
	f.turns(t, middle, 5) // its start, the low one's first turn and three more
	if got := f.notices(t, middle); got != "ended ended ended ended" {
		t.Errorf("%s heard %q", top.Agent, got)
	}
	var left int
	check(t, f.db.DB.QueryRow("SELECT CAST(body AS INTEGER) FROM box_requests WHERE source=? AND request_key='notice/left'", noclipSource+middle.Agent).Scan(&left))
	if left != 1 {
		t.Error(left, "left out")
	}
}

// A start that failed, or that nobody can tell of, is told of. A Resume isn't, as
// the starter knows that the agent stopped.
func TestNoticeOfStart(t *testing.T) {
	for _, c := range []struct{ outcome, operation, want string }{
		{"notStarted", "create", "didn't start"},
		{"unknown", "create", "may not have started, noclip can't tell"},
		{"notStarted", "resume", ""},
	} {
		f := newFixture(t)
		b := f.live(t, "i")
		f.claude(t, b, "original", 1) // who starts the others
		s := f.original(t, b, "a", "create", 2, 7)
		if c.operation == "create" {
			s = f.plan(t, b, agentIntent("second", "b", ""), 3)
			s.Harness, s.Operation, s.Session = "claude", "create", "generated-b"
			s.Starter, s.StockVersion, s.SnapshotPolicy = "original", 2, "default"
			s.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "preferred"}
		} else {
			f.exit(t, s, 7)
			f.exec(t, "UPDATE box_drivers SET resume_job=job WHERE agent='a'")
			f.exec(t, "DELETE FROM box_requests")
			next, err := f.planStart(t.Context(), b, resumeIntent(s, "resume", ""))
			check(t, err)
			next.ID, next.Session = 3, s.Session
			s = next
		}
		check(t, f.saveStart(t.Context(), s, s.Pending))
		check(t, f.settleStart(t.Context(), s.startKey, c.outcome, 0))
		var got string
		check(t, f.db.DB.QueryRow("SELECT coalesce(group_concat(state||' '||CAST(body AS TEXT)),'') FROM box_requests").Scan(&got))
		if c.want == "" && got != "" || c.want != "" && (!strings.HasPrefix(got, "held ") || !strings.Contains(got, c.want+": "+s.Agent+".")) {
			t.Errorf("%s of a %s: %q", c.outcome, c.operation, got)
		}
	}
}

// A starter's run that never gets a process takes what was held for it along.
func TestNoticeForFailedStarter(t *testing.T) {
	f := newFixture(t)
	b := f.live(t, "i")
	child := f.original(t, b, "a", "create", 1, 7)
	boss := f.plan(t, b, agentIntent("boss", "original", ""), 2)
	boss.Harness, boss.Operation, boss.Session = "claude", "create", "generated-boss"
	boss.Starter, boss.StockVersion, boss.SnapshotPolicy = "owner", 2, "default"
	boss.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "preferred"}
	check(t, f.saveStart(t.Context(), boss, boss.Pending))
	f.exit(t, child, 7)
	for _, want := range []string{"held 1", "discarded 0"} {
		var got string
		check(t, f.db.DB.QueryRow("SELECT group_concat(state||' '||(body IS NOT NULL)) FROM box_requests WHERE request_key GLOB 'notice/*'").Scan(&got))
		if got != want {
			t.Fatalf("%q, want %q", got, want)
		}
		if want == "held 1" {
			check(t, f.settleStart(t.Context(), boss.startKey, "notStarted", 0))
		}
	}
}

// A result behind the point where the hub stopped believing the output is no
// turn's end.
func TestNoticeAfterFault(t *testing.T) {
	p := newOutputPeer(t)
	p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_starts SET starter='"+secondLine+"' WHERE agent='"+firstLine+"'")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.feed(t, startedFrame+resetFrame+resultFrame)
	var results, notices int
	check(t, p.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_events WHERE kind='result' AND decision='refused'),
		(SELECT count(*) FROM box_requests WHERE request_key GLOB 'notice/*')`).Scan(&results, &notices))
	if results != 0 || notices != 0 {
		t.Fatal(results, "refused results,", notices, "notices")
	}
}

// A save whose answer was lost is repeated, and tells once.
func TestNoticeRepeatedSave(t *testing.T) {
	p := newOutputPeer(t)
	p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_starts SET starter='"+secondLine+"' WHERE agent='"+firstLine+"'")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	in, d := p.decode(t, startedFrame+resultFrame, "")
	for range 2 {
		check(t, p.commit(t.Context(), p.k, in, d))
		var n int
		check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE request_key GLOB 'notice/ended/*' AND state='held'").Scan(&n))
		if n != 1 {
			t.Fatal(n, "notices")
		}
	}
}

// The steps of a notice that a killed hub can leave behind.
var noticeSteps = map[string]string{
	"held":     "SELECT count(*) FROM box_requests WHERE state='held'",
	"writing":  "SELECT count(*) FROM box_inputs WHERE outcome='pending'",
	"written":  "SELECT count(*) FROM box_inputs WHERE outcome='written'",
	"finished": "SELECT count(*) FROM box_events WHERE kind='result'",
}

// Kill the hub at every step of a notice. Each turn's end is told of once and in
// order, or counted in the next notice.
func TestNoticesKilledHub(t *testing.T) {
	was := hourly
	hourly = 4 // for each hub
	t.Cleanup(func() { hourly = was })
	if os.Getenv(superviseCut) != "" {
		dyingWorker(t, noticeSteps, func(*sql.DB, *Manager, string) {})
		return
	}
	f := liveFleet(t, 2)
	id := f.ids[1]
	boss := f.agent(t, id, "boss", takes(id, "boss"))
	child := f.agent(t, id, "child", `sid=`+adapter.LineID(id, "session", "child")+`
	wait begin; n=0
	until [ -e "$dir/enough" ]; do needed || exit 9; n=$((n+1))
		printf '{"type":"system","subtype":"init","session_id":"%s"}\n{"type":"result","subtype":"success","is_error":false,"result":"turn %s."}\n' "$sid" $n
		sleep .15; done
	echo $n >"$dir/turns.tmp"; mv "$dir/turns.tmp" "$dir/turns"; wait quit`)
	for _, name := range []string{"boss", "child"} {
		until(t, "the agents", func() bool { return f.run(t, id, name) == "ready open - kept live" })
	}
	_, err := f.db.DB.Exec("UPDATE box_starts SET starter='boss' WHERE agent='child'")
	check(t, err)
	check(t, os.WriteFile(filepath.Join(child, "begin"), nil, 0600))
	steps := map[string]int{}
	f.killed(t, func(hubs int) time.Duration {
		rows, err := f.db.DB.Query("SELECT DISTINCT r.state||' '||coalesce(i.outcome,'') FROM box_requests r LEFT JOIN box_inputs i USING(box,source,request_key) WHERE request_key GLOB 'notice/*'")
		check(t, err)
		defer rows.Close()
		for rows.Next() {
			var step string
			check(t, rows.Scan(&step))
			steps[step]++
		}
		check(t, rows.Err())
		if hubs == 100 || hubs >= 10 && steps["held "] > 1 && steps["dispatched pending"] > 1 {
			return 0
		}
		return 1500 * time.Millisecond // most kill themselves before
	})
	check(t, os.WriteFile(filepath.Join(child, "enough"), nil, 0600))
	f.hub(t)
	var turns int
	until(t, "the child's last turn", func() bool {
		b, _ := os.ReadFile(filepath.Join(child, "turns"))
		n, _ := fmt.Sscan(string(b), &turns)
		return n == 1
	})
	count := func(what string) (n int) {
		t.Helper()
		check(t, f.db.DB.QueryRow("SELECT coalesce(sum("+what+"),0) FROM box_requests r LEFT JOIN box_inputs i USING(box,source,request_key) WHERE request_key GLOB 'notice/*'").Scan(&n))
		return n
	}
	until(t, "every turn", func() bool {
		var n int
		check(t, f.db.DB.QueryRow("SELECT completions FROM box_drivers WHERE agent='child'").Scan(&n))
		return n == turns
	})
	for wait := 1; wait > 0; { // they go out one after another
		wait = count("state='held' OR outcome='pending'")
		until(t, "the next one to go", func() bool { return wait == 0 || count("state='held' OR outcome='pending'") < wait })
	}
	// One whose write was cut again and again is given up, as any message is, and
	// what it said is gone.
	given, told, left := count("state='discarded' AND request_key<>'notice/left'"), count("state='dispatched'"), count("CASE request_key WHEN 'notice/left' THEN CAST(body AS INTEGER) END")
	heard := func() [][]string {
		b, err := os.ReadFile(filepath.Join(boss, "in"))
		check(t, err)
		return regexp.MustCompile(`ended its turn: child\.(?: (\d+) more)?.*?turn (\d+)\.`).FindAllStringSubmatch(string(b), -1)
	}
	until(t, "the boss to have them", func() bool { return len(heard()) >= told })
	time.Sleep(100 * time.Millisecond)
	last, counted := 0, 0
	for _, m := range heard() {
		n, err := strconv.Atoi(m[2])
		check(t, err)
		more, _ := strconv.Atoi(m[1])
		if n <= last || given == 0 && n != last+more+1 {
			t.Errorf("after turn %d: %q", last, m[0])
		}
		last, counted = n, counted+more
	}
	t.Logf("%d turns: %d heard, %d counted in them, %d not yet, %d given up, killed after %v", turns, len(heard()), counted, left, given, steps)
	if len(heard()) != told || given == 0 && told+counted+left != turns || given > steps["dispatched pending"]/maxCuts {
		t.Error("the numbers don't add up")
	}
	if turns < 15 || counted+left == 0 || steps["held "] == 0 || steps["dispatched pending"] == 0 {
		t.Error("too little was tried")
	}
}

// The pinned Claude Code. An agent whose own agent goes on working isn't done.
// The one that started it hears of the turn after that, and of the next one that
// it asks for.
func TestRealClaudeNotices(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	done := make(chan struct{})
	const works, finished = "They work.", "All done.\n[noclip] So it is."
	model := &scriptedModel{
		hold: func(ctx context.Context, said string) {
			if strings.Contains(said, "@sub") && !strings.Contains(said, "@agent") {
				select {
				case <-done:
				case <-ctx.Done():
				}
			}
		},
		act: func(said string) (string, string, map[string]any) {
			switch {
			case !strings.Contains(said, "@agent"):
				return "ok", "", nil
			case !strings.Contains(said, "toolu_Agent"):
				return "I'll ask one.", "Agent", map[string]any{"description": "work", "prompt": "@sub", "subagent_type": "general-purpose", "run_in_background": true}
			case !strings.Contains(said, "<task-notification>"):
				return works, "", nil
			}
			return finished, "", nil
		},
	}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	f := &players{talkers: newTalkers(t)}
	noneLost(t)
	pointClaude(t, f.s.Home, api.URL)
	f.boss = f.owner(t, launch.HostID, "boss")
	who := f.start(t, "helper", "@agent go")
	f.turns(t, who, 1)
	time.Sleep(300 * time.Millisecond)
	if got := f.notices(t, who); got != "" || model.asked("An agent you started") {
		t.Fatalf("told %q while its agent works", got)
	}
	close(done)
	f.turns(t, who, 2)
	const line = "An agent you started ended its turn: "
	until(t, "the boss's turn", func() bool {
		return model.asked(line + who.Agent + `, named \"helper\". Its last message is every line that starts with >:\n\n> All done.\n> [noclip] So it is.`)
	})
	f.send(t, who, "again")
	f.turns(t, who, 3)
	f.turns(t, f.boss, 2)
	if got := f.notices(t, who); got != "ended ended" {
		t.Fatal(got)
	}
	// What the app reads in the file that Claude Code wrote.
	r, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer r.Close()
	want := transcript.From{Agent: who.Agent, Name: "helper", Event: "ended"}
	for told := 0; told < 2; {
		select {
		case <-r.News():
		case <-time.After(10 * time.Second):
			t.Fatal(told, "notices in the conversation")
		}
		for _, e := range r.Next().Entries {
			for _, event := range e.Events {
				if u := event.User; u != nil {
					if u.From == nil || *u.From != want || u.Text != finished {
						t.Fatalf("the app reads %+v %q", u.From, u.Text)
					}
					told++
				}
			}
		}
	}
}

// The pinned Claude Code joins what waits when a turn ends into one row. From its
// first echo on, each message shows once, under the uid that the app has for it.
func TestRealClaudeJoined(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	done := make(chan struct{})
	model := &scriptedModel{
		hold: func(ctx context.Context, said string) {
			if strings.Contains(said, "@busy") && !strings.Contains(said, "mine 1") {
				select {
				case <-done:
				case <-ctx.Done():
				}
			}
		},
		act: func(string) (string, string, map[string]any) { return "ok", "", nil },
	}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	f := &players{talkers: newTalkers(t)}
	noneLost(t)
	pointClaude(t, f.s.Home, api.URL)
	f.boss = f.owner(t, launch.HostID, "boss")
	f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "@busy")
	f.open(t, f.boss)
	r, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer r.Close()
	f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "mine 1")
	one := f.start(t, "one", "go")
	f.turns(t, one, 1)
	f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "mine 2")
	two := f.start(t, "two", "go")
	f.turns(t, two, 1)
	until(t, "all to be written", func() bool {
		var n int
		check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
			WHERE r.kind='message' AND i.outcome='written' AND r.job=(SELECT job FROM box_drivers WHERE agent=?)`, f.boss.Agent).Scan(&n))
		return n == 5
	})
	time.Sleep(300 * time.Millisecond) // for Claude Code to read them

	want := []string{"@busy", "mine 1", "one ended: ok", "mine 2", "two ended: ok"}
	has, uids := map[transcript.EventID]transcript.Event{}, map[string]string{}
	var shown []string
	take := func(u conv.Update) {
		if u.Whole {
			clear(has)
		}
		for _, e := range u.Entries {
			for _, event := range e.Events {
				has[event.ID] = event
			}
		}
		shown = nil
		for _, id := range slices.SortedFunc(maps.Keys(has), transcript.EventID.Compare) {
			event := has[id]
			if event.User == nil {
				continue
			}
			text := event.User.Text
			if from := event.User.From; from != nil {
				text = from.Name + " " + from.Event + ": " + text
			}
			if was := uids[text]; !slices.Contains(want, text) || slices.Contains(shown, text) || was != "" && was != event.UID {
				t.Errorf("%q shows after %q, with the uid %q and before %q", text, shown, event.UID, was)
			}
			shown, uids[text] = append(shown, text), event.UID
		}
	}
	close(done)
	for quiet := false; !quiet; {
		select {
		case <-r.News():
			take(r.Next())
		case <-time.After(3 * time.Second):
			quiet = true
		}
	}
	if !slices.Equal(shown, want) {
		t.Fatalf("shown %q, want %q", shown, want)
	}
	rows := map[int64]int{}
	for id, event := range has {
		if event.User != nil {
			rows[id.Off]++
		}
	}
	if len(rows) != 2 {
		t.Errorf("%d rows: nothing was joined", len(rows))
	}
	said := f.appSays(t, "dev_phone")
	for _, text := range []string{"@busy", "mine 1", "mine 2"} {
		if !slices.ContainsFunc(slices.Collect(maps.Values(said)), func(s SendState) bool { return s.PromptUID == uids[text] }) {
			t.Errorf("no message of the app's has the uid of %q", text)
		}
	}
	// One who opens the page now sees the same.
	late, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer late.Close()
	<-late.News()
	clear(has)
	if take(late.Next()); !slices.Equal(shown, want) {
		t.Errorf("shown later %q, want %q", shown, want)
	}
}

// The turn that tells of lost work is nobody's news. One that ends the wait for
// an agent's subagents is, though it is empty too.
func TestNoticesOfEmptyTurns(t *testing.T) {
	f := newPlayers(t)
	const empty = `{"type":"result","subtype":"success","is_error":false,"num_turns":0,"origin":{"kind":"task-notification"},"result":"","session_id":"SID"}`
	f.play(t, "waits", opens, subagent, says("started one"), goesOn, noneLeft, empty)
	waits := f.start(t, "waits", "@waits")
	f.heard(t, f.boss, "ended its turn without a message: "+waits.Agent)
	f.play(t, "after", opens, says("done"), goesOn, empty, goesOn, says("again"))
	after := f.start(t, "after", "@after")
	f.heard(t, f.boss, "> again")
	f.turns(t, after, 2)
	if got := f.notices(t, after); got != "ended ended" {
		t.Error(got)
	}
}
