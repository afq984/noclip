package boxes

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// It answers what starts it, and to a prompt prints what the test puts into says. The
// test also writes the file that the real one would.
const toldAgy = `#!/bin/sh
echo $$ >pid
touch says
tail -n +1 -s .02 --pid=$$ -f says &
while read -r line; do
	printf '%s\n' "$line" >>in
	id=${line#*\"id\":\"}; id=${id%%\"*}
	case "$line" in
	*'"method":"initialize"'*) answer='` + acpCaps + `';;
	*'"method":"session/new"'*|*'"method":"session/resume"'*) answer="{\"sessionId\":\"$(cat session)\"}";;
	*) continue;;
	esac
	printf '{"jsonrpc":"2.0","id":"%s","result":%s}\n' "$id" "$answer"
done
`

// agySteps is the file of one conversation.
type agySteps struct {
	t    *testing.T
	db   *sql.DB
	path string
	turn int // of what is put next
}

func newAgySteps(t *testing.T, home, session, journal string) *agySteps {
	t.Helper()
	path := filepath.Join(home, ".gemini/antigravity-cli/conversations", session+".db")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	db, err := sql.Open("sqlite", path)
	check(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	s := &agySteps{t: t, db: db, path: path, turn: 1}
	s.exec("PRAGMA journal_mode=" + journal)
	s.exec("CREATE TABLE trajectory_meta (trajectory_id text PRIMARY KEY, cascade_id text)")
	s.exec(`CREATE TABLE steps (idx integer PRIMARY KEY, step_type integer, status integer, metadata blob,
		error_details blob, step_payload blob, step_format integer NOT NULL DEFAULT 0)`)
	s.exec("INSERT INTO trajectory_meta VALUES (?,?)", "30000000-0000-4000-8000-000000000001", session)
	return s
}

func (s *agySteps) exec(q string, args ...any) {
	s.t.Helper()
	_, err := s.db.Exec(q, args...)
	check(s.t, err)
}

// proto is a protobuf field with a number, or with bytes.
func proto[T int | string](field uint64, v T) string {
	if n, ok := any(v).(int); ok {
		return string(binary.AppendUvarint(binary.AppendUvarint(nil, field<<3), uint64(n)))
	}
	text := any(v).(string)
	return string(binary.AppendUvarint(binary.AppendUvarint(nil, field<<3|2), uint64(len(text)))) + text
}

func (s *agySteps) put(idx, kind, status int, meta, body string) {
	s.t.Helper()
	meta += proto(12, fmt.Sprintf("40000000-0000-4000-8000-%012d", s.turn)) + proto(35, fmt.Sprintf("%032d", idx))
	s.exec("INSERT OR REPLACE INTO steps(idx,step_type,status,metadata,step_payload) VALUES(?,?,?,?,?)",
		idx, kind, status, []byte(meta), []byte(proto(1, kind)+proto(4, status)+body))
}

func (s *agySteps) asks(idx int, text string) { s.put(idx, 14, 3, "", proto(19, proto(2, text))) }
func (s *agySteps) says(idx, status int, text string) {
	s.put(idx, 15, status, "", proto(20, proto(1, text)))
}
func (s *agySteps) runs(idx, status int, out string) { s.call(idx, status, "call_1", out) }
func (s *agySteps) call(idx, status int, id, out string) {
	s.put(idx, 132, status, proto(4, proto(1, id)+proto(2, "run_command")+proto(3, `{"CommandLine":"make"}`)),
		proto(140, proto(2, proto(1, out))))
}

func agyUpdate(session, kind, rest string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":%q,%s}}}`+"\n", session, kind, rest)
}

func agyChunk(session string, step int, text string) string {
	return agyUpdate(session, "agent_message_chunk", fmt.Sprintf(`"messageId":"step-%d","content":{"type":"text","text":%q}`, step, text))
}

func say(t *testing.T, dir, text string) {
	t.Helper()
	f, err := os.OpenFile(dir+"/says", os.O_APPEND|os.O_WRONLY, 0600)
	check(t, err)
	defer f.Close()
	_, err = f.WriteString(text)
	check(t, err)
}

func signalAgy(t *testing.T, dir string, sig syscall.Signal) {
	t.Helper()
	b, err := os.ReadFile(dir + "/pid")
	check(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	check(t, err)
	check(t, syscall.Kill(pid, sig))
}

func toldFleet(t *testing.T) *fleet {
	t.Helper()
	f := agyFleet(t)
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".local/bin/agy"), []byte(toldAgy), 0700))
	return f
}

// promptAgy writes a prompt, whose text the stand-in ignores.
func (f *fleet) promptAgy(t *testing.T, agent, session, key string) input {
	t.Helper()
	k := f.childOf(t, launch.HostID, agent)
	r := f.opened(t, k.Box)
	until(t, "the turn before to be over", func() bool { return count(t, f.db, "box_drivers WHERE turn IS NOT NULL") == 0 })
	_, release := r.inputSlot(r.writers, &input{child: k})
	defer release()
	w := reserveAgyText(t, f.fixture, k, session, message(key), key)
	got, err := r.client.Write(t.Context(), k.Process, w.InputID, w.Body)
	if err != nil || got != client.Written {
		t.Fatal(got, err)
	}
	return w
}

func (f *fleet) page(t *testing.T, agent string) *eyes {
	t.Helper()
	r, err := f.m.Converse(launch.HostID, agent)
	check(t, err)
	t.Cleanup(r.Close)
	return &eyes{r: r, have: map[int64]conv.Entry{}, state: conv.Reading}
}

// is waits until the page has just these.
func (e *eyes) is(t *testing.T, what string, want ...string) {
	t.Helper()
	var got []string
	defer func() {
		if t.Failed() {
			t.Logf("%s: the page has %q, want %q (state %q)", what, got, want, e.state)
		}
	}()
	until(t, what, func() bool { e.look(); got = saidBy(e); return slices.Equal(got, want) })
}

func TestAgyConversation(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	first := f.page(t, a.Agent)
	until(t, "a new agent's page", func() bool { first.look(); return first.state == conv.Empty })

	// What it writes shows as it grows. Its end comes with no frame.
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	w := f.promptAgy(t, a.Agent, thread1, "one")
	file.asks(0, "hello")
	file.says(1, 8, "one ")
	say(t, dir, agyChunk(thread1, 1, "one "))
	first.is(t, "a reply that begins", "user hello", "text one  (writing)")
	if u := first.have[4096].Events[0].User; u.From == nil {
		t.Error("nobody has said that it's the user's")
	}
	file.says(1, 8, "one two ")
	say(t, dir, agyChunk(thread1, 1, "two "))
	first.is(t, "it to grow", "user hello", "text one two  (writing)")
	second := f.page(t, a.Agent)
	second.is(t, "a second reader", "user hello", "text one two  (writing)")
	file.says(1, 3, "one two three")
	file.runs(2, 2, "")
	say(t, dir, agyChunk(thread1, 1, "three")+agyUpdate(thread1, "tool_call", `"toolCallId":"call_1","name":"run_command","status":"in_progress"`))
	first.is(t, "a command", "user hello", "text one two three", "call run_command")
	file.runs(2, 3, "built")
	file.says(3, 3, "done")
	say(t, dir, acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`))
	whole := []string{"user hello", "text one two three", "call run_command", "result built", "text done"}
	first.is(t, "the end of the turn", whole...)
	second.is(t, "the same for the second", whole...)
	if first.wipes != second.wipes+1 { // the empty page, and then one that only grows
		t.Error("the page was replaced", first.wipes, second.wipes)
	}

	// An edit that neither a frame nor the size tells of.
	size := func() int64 { i, err := os.Stat(file.path); check(t, err); return i.Size() }
	file.exec("PRAGMA wal_checkpoint(TRUNCATE)")
	was := size()
	file.says(3, 3, "gone")
	whole[4] = "text gone"
	if size() != was {
		t.Fatal("it grew")
	}
	first.is(t, "an edit", whole...)

	// The same again from the file alone.
	named, gen := uids(first), first.gen
	f.hub(t)
	f.opened(t, id)
	first = f.page(t, a.Agent)
	first.is(t, "a restarted hub", whole...)
	if !slices.Equal(uids(first), named) || first.gen == gen {
		t.Error("named", uids(first), "and before", named)
	}

	// Killed in the middle of a reply. The frame's text is in the file already.
	f.promptAgy(t, a.Agent, thread1, "two")
	file.asks(4, "more")
	file.says(5, 8, "I'd sa")
	say(t, dir, agyChunk(thread1, 5, "I'd sa"))
	first.is(t, "another reply", append(slices.Clone(whole), "user more", "text I'd sa (writing)")...)
	f.hub(t) // which misses the beginning
	f.opened(t, id)
	file.says(5, 8, "I'd say")
	say(t, dir, agyChunk(thread1, 5, "y"))
	first = f.page(t, a.Agent)
	first.is(t, "a hub that joins in the middle", append(slices.Clone(whole), "user more", "text I'd say (writing)")...)
	signalAgy(t, dir, syscall.SIGKILL)
	whole = append(whole, "user more", "text I'd say", "notice cut-off")
	first.is(t, "the kill", whole...)
	f.ended(t, id, a.Agent)
	f.page(t, a.Agent).is(t, "a reload after it", whole...)
	file.asks(6, "typed in a terminal")
	whole = append(whole, "user typed in a terminal")
	first.is(t, "a terminal's row", whole...)

	// Resumed, the same page goes on, and a reply that isn't finished is being written again.
	check(t, os.WriteFile(dir+"/says", nil, 0600))
	_, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run})
	check(t, err)
	f.ready(t, id, a.Agent)
	file.says(5, 6, "I'd say") // as the real one does then
	file.says(7, 8, "back")
	say(t, dir, agyChunk(thread1, 7, "back"))
	first.is(t, "a Resume", append(slices.Clone(whole), "text back (writing)")...)
	file.says(7, 3, "back.")
	whole = append(whole, "text back.")
	first.is(t, "its reply", whole...)
	f.page(t, a.Agent).is(t, "a reload", whole...)
	if slices.Contains(uids(first), "") {
		t.Error("an event has no name")
	}
}

// Earlier messages come from the file, each once and in order.
func TestAgyEarlier(t *testing.T) {
	const id, rows = launch.HostID, 200
	f := toldFleet(t)
	a, _ := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	var want []string
	tx, err := file.db.Begin()
	check(t, err)
	for i := range rows {
		text := fmt.Sprint("n", i)
		body := proto(1, 15) + proto(4, 3) + proto(20, proto(1, text))
		_, err := tx.Exec("INSERT INTO steps(idx,step_type,status,metadata,step_payload) VALUES(?,15,3,?,?)", i, []byte(proto(35, fmt.Sprintf("%032d", i))), []byte(body))
		check(t, err)
		want = append(want, "text "+text)
	}
	check(t, tx.Commit())
	e := f.page(t, a.Agent)
	e.is(t, "the last page", want[rows-64:]...)
	for top := false; !top; {
		var older []conv.Entry
		older, top, err = e.r.Before(t.Context(), slices.Min(idsOf(e)))
		check(t, err)
		if len(older) == 0 {
			t.Fatal("nothing before", slices.Min(idsOf(e)))
		}
		for _, x := range older {
			if _, had := e.have[x.ID]; had {
				t.Fatal("twice", x.ID)
			}
			e.have[x.ID] = x
		}
	}
	e.is(t, "all of it", want...)
	if got, err := e.r.Entry(t.Context(), 5*4096); err != nil || got.Events[0].Text.Text != "n4" {
		t.Error(got, err)
	}
	if _, _, err := (e.r.view).Older(t.Context(), "other", 4096, nil); !errors.Is(err, claude.ErrReplaced) {
		t.Error("a page that was replaced:", err)
	}
}

func idsOf(e *eyes) (all []int64) {
	for id := range e.have {
		all = append(all, id)
	}
	return all
}

// One agent stands still with its file locked. The other's page goes on.
func TestAgyOneHangs(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	a, stuck := f.agyAgent(t, "one", thread1)
	b, dir := f.agyAgent(t, "two", thread2)
	f.ready(t, id, a.Agent)
	f.ready(t, id, b.Agent)
	locked, file := newAgySteps(t, f.s.Home, thread1, "DELETE"), newAgySteps(t, f.s.Home, thread2, "WAL")
	locked.says(0, 8, "wait")
	first, second := f.page(t, a.Agent), f.page(t, b.Agent)
	first.is(t, "the first", "text wait (writing)")
	signalAgy(t, stuck, syscall.SIGSTOP)
	t.Cleanup(func() { signalAgy(t, stuck, syscall.SIGCONT) })
	locked.exec("BEGIN EXCLUSIVE")
	text := ""
	for i := range 10 {
		text += fmt.Sprint(i)
		file.says(0, 8, text)
		began := time.Now()
		say(t, dir, agyChunk(thread2, 0, fmt.Sprint(i)))
		second.is(t, "the other", "text "+text+" (writing)")
		if took := time.Since(began); took > 5*time.Second {
			t.Error("waited", took)
		}
	}
	first.is(t, "the page of the one that hangs", "text wait (writing)")
	locked.exec("COMMIT")
	locked.says(0, 3, "waited")
	signalAgy(t, stuck, syscall.SIGCONT)
	first.is(t, "it to go on", "text waited")
}

// A command that Antigravity asked about reads as refused by noclip, whatever the file says of the
// user. One that failed says why.
func TestAgyRefusedCall(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	fails := func(idx int, call, why string) {
		file.call(idx, 7, call, "")
		file.exec("UPDATE steps SET error_details=? WHERE idx=?", []byte(proto(2, why)), idx)
	}
	file.asks(0, "hello")
	fails(1, "call_1", "user denied permission")
	fails(2, "call_2", "no such file")
	file.call(3, 3, "call_3", "done")
	w := f.promptAgy(t, a.Agent, thread1, "one")
	for n, call := range []string{"call_1", "call_3"} {
		say(t, dir, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/request_permission","params":{"sessionId":%q,"toolCall":{"toolCallId":%q,"kind":"execute","title":"make"},"options":[]}}`+"\n", n, thread1, call))
		until(t, "the refusal", func() bool { return strings.Contains(codexSent(t, dir), fmt.Sprint("refuses:", n)) })
	}
	say(t, dir, acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`))
	want := []string{"user hello", "call run_command", "result ", "notice refused", "call run_command", "result no such file",
		"call run_command", "result done"} // refused, and run all the same: what it printed stays
	page := f.page(t, a.Agent)
	page.is(t, "the refused call", want...)
	if n := page.have[2*4096].Events[2].Notice; n.Text != "make" || n.Asked.What != "command" {
		t.Errorf("%+v %+v", n, n.Asked)
	}
	f.hub(t)
	f.opened(t, id)
	f.page(t, a.Agent).is(t, "a restarted hub", want...)
}

// When a view reads the file, by a clock that stands still but for the test. What the reader
// itself asks for goes by the wall clock, and is never due here.
func TestViewsAgy(t *testing.T) {
	w, home := newWorld(t), t.TempDir()
	a, k := w.agent("b", "x"), viewKey{"b", "x"}
	w.m.convs.links = func(context.Context, string, string) (map[int64]agy.Link, error) { return nil, nil }
	w.m.convs.refused = func(context.Context, viewKey) (map[string]agy.Refused, error) { return nil, nil }
	is := func(run string, exited bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.recs[k] = viewRecord{session: thread1, run: run, harness: "agy", user: home, begun: true, exited: exited}
	}
	// The reader itself keeps 100 ms between two reads.
	move := func(d time.Duration) {
		time.Sleep(3 * liveApart / 2)
		w.clock.move(d)
		time.Sleep(3 * liveApart / 2)
	}
	is(a.Run, false)
	file := newAgySteps(t, home, thread1, "WAL")
	file.says(0, 3, "one")
	w.m.convs.box("b", true)
	e := w.open(a)
	now := func(what, want string) {
		t.Helper()
		got := ""
		defer func() {
			if t.Failed() {
				t.Logf("%s: %q", what, got)
			}
		}()
		until(t, what, func() bool { got = e.look(); return got == want })
	}
	w.sees(e, "text:one")
	move(time.Minute) // past what follows the first read

	file.says(0, 3, "two")
	move(500 * time.Millisecond)
	if got := e.look(); got != "text:one" {
		t.Fatal("read for no reason:", got)
	}
	w.m.convs.changed(a)
	now("a turn's end, which only the records have", "text:two")
	move(500 * time.Millisecond) // a second after that minute
	file.says(0, 3, "six")
	move(1500 * time.Millisecond)
	now("an edit that nothing tells of", "text:six")
	file.says(0, 3, "few")
	w.m.convs.live(a, claude.Live{Type: "agent_message_chunk", Frame: []byte(agyChunk(thread1, 0, "few"))})
	move(500 * time.Millisecond)
	now("a frame", "text:few")

	// Too much to hold until the next read. The file has it all, so the page isn't limited.
	flood := func() {
		big := strings.Repeat("x", 1<<20)
		for range viewLive>>20 + 1 {
			w.frame(a, "usage_update", agyUpdate(thread1, "usage_update", `"of":"`+big+`"`))
			settle()
		}
	}
	wipes := e.wipes
	flood()
	move(2 * time.Second)
	until(t, "a new page", func() bool { e.look(); return e.wipes > wipes })
	now("the page after a flood", "text:few")

	// Its process is gone, also for a view that starts over.
	file.says(0, 8, "half")
	is(a.Run, true)
	w.m.convs.ended(a)
	move(2 * time.Second)
	now("an agent that ended", "text:half|notice")
	w.m.convs.push(a, viewEvent{kind: evLost})
	wipes = e.wipes
	for range 2 {
		move(2 * time.Second)
		until(t, "a new page", func() bool { e.look(); return e.wipes > wipes })
		now("the page after a loss", "text:half|notice")
		flood()
		wipes = e.wipes
	}

	// Resumed, and its first frame comes before the news of that.
	is("r-2", false)
	w.m.convs.live(AgentRun{"b", "x", "r-2"}, claude.Live{Type: "agent_message_chunk", Frame: []byte(agyChunk(thread1, 0, "half"))})
	move(2 * time.Second)
	now("a new run", "text:half")
}

func textStep(n int64, text string) conv.Entry {
	return conv.Entry{ID: n * 4096, Events: []transcript.Event{{Kind: "text", Text: &transcript.Text{Clip: transcript.Clip{Text: text}}}}}
}

// Frames wait while the file is read, and only this run's.
func TestAgyViewWaits(t *testing.T) {
	v := newAgyView(t.TempDir(), thread1, "now")
	v.reading.Lock() // a read that takes long
	done := make(chan struct{})
	go func() {
		defer close(done)
		l := claude.Live{Type: "agent_message_chunk", Frame: []byte(agyChunk(thread1, 1, "text"))}
		v.Live("before", l)
		v.Ended("before")
		if v.Held() != 0 || !v.NextRead().IsZero() {
			t.Error("took what another run did")
		}
		v.Live("now", l)
		if v.Held() != len(l.Frame) {
			t.Error("holds", v.Held())
		}
		v.Ended("now")
		if v.NextRead().IsZero() {
			t.Error("its end isn't looked at")
		}
		s := viewState{v: &openView{view: v}, hooks: &stepView}
		if at, due := s.due(time.Now()); !due || !at.Equal(v.NextRead()) {
			t.Error("due", due, at)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("waited for the read")
	}
	v.reading.Unlock()
	<-done
	if _, _, err := v.Refresh(context.Background(), nil); !errors.Is(err, claude.ErrNoFile) {
		t.Error("without a file:", err)
	}
	if u, _ := v.Since(0); u.State != conv.Empty || len(u.Gen) != 16 || !u.FromStart {
		t.Error("without a file:", u)
	}
}

// Each reader goes on from its own place, whatever the view has let go of.
func TestAgyViewKeeps(t *testing.T) {
	v := newAgyView(t.TempDir(), thread1, "now")
	texts := func(count int64) (string, bool, int64) {
		u, next := v.Since(count)
		out := ""
		for _, e := range u.Entries {
			out += e.Events[0].Text.Text[:2]
			if e.Apart {
				out += "|"
			}
			out += " "
			e.Events[0].Text.Text = "the reader's own"
		}
		return out, u.Whole, next
	}
	is := func(what string, count int64, want string, whole bool) int64 {
		t.Helper()
		got, all, next := texts(count)
		if got != want || all != whole {
			t.Errorf("%s: %q, whole: %v", what, got, all)
		}
		return next
	}
	v.merge(conv.Update{Gen: "one", Whole: true, Entries: []conv.Entry{textStep(10, "a1"), textStep(11, "b1")}})
	slow := is("the first page", 0, "a1 b1 ", true)
	v.merge(conv.Update{Entries: []conv.Entry{textStep(11, "b2"), textStep(12, "c1")}})
	quick := is("what changed", slow, "b2 c1 ", false)
	is("nothing new", quick, "", false)
	// An older one is for those who have it, and leaves no gap for the others.
	v.merge(conv.Update{Entries: []conv.Entry{textStep(3, "z1")}})
	quick = is("an older one", quick, "z1| ", false)
	is("a new reader", 0, "a1 b2 c1 ", true)
	if got, top, ok := v.Before("one", 11*4096); len(got) != 1 || top || !ok {
		t.Error("before", got, top, ok)
	}
	if _, ok := v.Entry("one", 3*4096); ok {
		t.Error("the file can have a newer one")
	}
	if e, ok := v.Entry("one", 11*4096); !ok || e.Events[0].Text.Text != "b2" {
		t.Error("changed by a reader", e)
	}
	// Too much to keep: who had seen what goes, goes on. Who hadn't gets a new page.
	v.merge(conv.Update{Entries: []conv.Entry{textStep(13, "d1"+strings.Repeat(".", keepSteps))}})
	is("the quick one", quick, "d1 ", false)
	is("the slow one", slow, "d1 ", true)
	if u, _ := v.Since(0); u.FromStart {
		t.Error("the start is gone")
	}
	v.merge(conv.Update{Gen: "two", Whole: true, FromStart: true, Entries: []conv.Entry{textStep(1, "e1")}})
	is("another file", quick, "e1 ", true)
	if _, _, ok := v.Before("one", 4096); ok {
		t.Error("of another file")
	}
}
