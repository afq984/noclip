package boxes

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// A Codex agent's conversation is what its file has, and what it is writing. The user's
// message has the name that the app knows it by, and once the agent is stopped the page
// shows what is said in a terminal.
func TestCodexConversation(t *testing.T) {
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	f.hear()
	const id = launch.HostID
	path := filepath.Join(f.s.Home, ".codex/sessions/2026/12/26/rollout-2026-12-26T00-00-00-"+thread1+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	files := func(rows ...string) {
		t.Helper()
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		check(t, err)
		defer file.Close()
		for _, row := range rows {
			_, err = file.WriteString(`{"timestamp":"2026-12-26T00:00:00Z","type":` + row + "}\n")
			check(t, err)
		}
	}
	said := func(role, kind, id, text string) string {
		return fmt.Sprintf(`"response_item","payload":{"type":"message","id":%q,"role":%q,"content":[{"type":%q,"text":%q}],"internal_chat_message_metadata_passthrough":{"turn_id":"one"}}`,
			id, role, kind, text)
	}
	item := func(what, rest string) string {
		return fmt.Sprintf(`{"method":"item/%s","params":{"threadId":%q,"turnId":"one",%s}}`+"\n", what, thread1, rest)
	}
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "until-prompt": "",
		"says-prompt": codexTurn(thread1, "one", "inProgress") + item("started", `"item":{"type":"agentMessage","id":"m1","text":""}`) +
			item("agentMessage/delta", `"itemId":"m1","delta":"All do"`),
		"ends-prompt": item("completed", `"item":{"type":"agentMessage","id":"m1","text":"All done."}`) + codexTurn(thread1, "one", "completed")}).Requested.Folder
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "one", Box: id, Harness: "codex", Folder: dir, Name: "helper"})
	check(t, err)
	f.ready(t, id, a.Agent)

	page := func() (next func(want string) []conv.Entry) {
		r, err := f.m.Converse(id, a.Agent)
		check(t, err)
		t.Cleanup(r.Close)
		var all []conv.Entry
		return func(want string) []conv.Entry {
			t.Helper()
			var got string
			defer func() {
				if t.Failed() {
					t.Logf("it is %q", got)
				}
			}()
			until(t, "the page to be "+want, func() bool {
				u := r.Next()
				if u.Whole {
					all = nil
				}
				for _, e := range u.Entries {
					i, had := slices.BinarySearchFunc(all, e.ID, func(a conv.Entry, id int64) int { return cmp.Compare(a.ID, id) })
					if had {
						all[i] = e
					} else {
						all = slices.Insert(all, i, e)
					}
				}
				got = string(u.State)
				for _, e := range all {
					got += "|"
					for _, ev := range e.Events {
						switch {
						case ev.User != nil:
							got += "> " + ev.User.Text
						case ev.Text != nil:
							got += ev.Text.Text
						case ev.Call != nil:
							got += "$" + ev.Call.Name + " "
						case ev.Notice != nil:
							got += ev.Notice.Code + ": " + ev.Notice.Text
						}
					}
					if e.Writing {
						got += "…"
					}
				}
				return got == want
			})
			return all
		}
	}
	next := page()
	next("empty")
	if got, err := readAgent(t.Context(), f.db, id, a.Agent); err != nil || got.SessionID != "" {
		t.Error("before anything was said the app is told of", got.SessionID, err)
	}
	message := f.message(t, "dev_phone", id, a.Agent, "Look.")
	next("|All do…")
	var q struct {
		Params struct{ ClientUserMessageID string }
	}
	in, err := os.ReadFile(dir + "/in")
	check(t, err)
	lines := strings.Split(strings.TrimSpace(string(in)), "\n")
	check(t, json.Unmarshal([]byte(lines[len(lines)-1]), &q))
	files(said("user", "input_text", "msg_1", "Look."),
		`"event_msg","payload":{"type":"item_completed","turn_id":"one","item":{"type":"UserMessage","id":"u1","client_id":"`+q.Params.ClientUserMessageID+`","content":[{"type":"text","text":"Look."}]}}`,
		said("assistant", "output_text", "m1", "All done."))
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	all := next("|> Look.|All done.")
	if ev := all[0].Events[0]; ev.UID != f.appSays(t, "dev_phone")[f.rid(t, id, message)].PromptUID || ev.User.From != nil {
		t.Errorf("the user's message is %+v", ev)
	}
	page()("|> Look.|All done.")
	if got, err := readAgent(t.Context(), f.db, id, a.Agent); err != nil || !got.Transcript || got.Conv.Key != "codex/"+thread1 || got.SessionID != thread1 {
		t.Error("the app is told", got.Transcript, got.Conv, got.SessionID, err)
	} else if got.Session != "" {
		t.Error("an earlier app would give Claude Code's command for session", got.Session)
	}

	// What it asks of noclip is refused, and stands at the call that asked. All that Codex says of a
	// turn that failed is its end, and the file has why.
	files(`"response_item","payload":{"type":"function_call","id":"f1","name":"ask","arguments":"{}","call_id":"call_1"}`,
		`"event_msg","payload":{"type":"task_complete","turn_id":"two","error":{"message":"Not allowed."}}`)
	for file, text := range map[string]string{"until-prompt2": "", "ends-prompt2": codexTurn(thread1, "two", "failed"),
		"says-prompt2": item("started", `"item":{"type":"mcpToolCall","id":"call_1"}`) +
			`{"method":"mcpServer/elicitation/request","id":0,"params":{"threadId":"` + thread1 + `","turnId":"two","serverName":"srv","message":"Which one?"}}` + "\n"} {
		check(t, os.WriteFile(filepath.Join(dir, file), []byte(text), 0600))
	}
	next("|> Look.|All done.")
	f.message(t, "dev_phone", id, a.Agent, "More.")
	until(t, "the refusal", func() (saved bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*)=1 FROM box_requests WHERE kind='refuse'").Scan(&saved))
		return saved
	})
	check(t, os.WriteFile(dir+"/go-prompt2", nil, 0600))
	shown := "|> Look.|All done.|$ask refused: Which one?|failed: Not allowed."
	next(shown)

	// What a Stop cuts off stays, also for who comes later, and what a terminal adds goes after it.
	for file, text := range map[string]string{"takes-prompt3": "", "says-prompt3": codexTurn(thread1, "three", "inProgress") +
		item("started", `"item":{"type":"agentMessage","id":"m2","text":""}`) + item("agentMessage/delta", `"itemId":"m2","delta":"I'd sa"`)} {
		check(t, os.WriteFile(filepath.Join(dir, file), []byte(text), 0600))
	}
	f.message(t, "dev_phone", id, a.Agent, "Say it.")
	next(shown) // Codex has the message and writes, but the file doesn't have it yet
	until(t, "Codex to have the message", func() bool {
		in, err = os.ReadFile(dir + "/in")
		check(t, err)
		lines = strings.Split(strings.TrimSpace(string(in)), "\n")
		return strings.Contains(lines[len(lines)-1], "Say it.")
	})
	check(t, json.Unmarshal([]byte(lines[len(lines)-1]), &q))
	files(said("user", "input_text", "msg_2", "Say it."),
		`"event_msg","payload":{"type":"item_completed","turn_id":"one","item":{"type":"UserMessage","id":"u2","client_id":"`+q.Params.ClientUserMessageID+`","content":[{"type":"text","text":"Say it."}]}}`)
	next(shown + "|> Say it.|I'd sa…")
	files(`"event_msg","payload":{"type":"task_started"}`)
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	shown += "|> Say it.|I'd sacut-off: Cut off. Codex doesn't remember this part. It's gone once you leave this conversation."
	next(shown)
	page()(shown)
	files(said("user", "input_text", "msg_3", "And now?"), said("assistant", "output_text", "m3", "From a terminal."))
	next(shown + "|> And now?|From a terminal.")
	files(said("assistant", "output_text", "m4", "Again.")) // the end is read, and nothing tells of this one
	next(shown + "|> And now?|From a terminal.|Again.")

	// A conversation that was there isn't shown as empty once its file is gone.
	check(t, os.Remove(path))
	until(t, "the view to go", func() bool {
		f.m.convs.mu.Lock()
		defer f.m.convs.mu.Unlock()
		for _, v := range f.m.convs.views {
			v.mu.Lock()
			clear(v.readers)
			v.idle = time.Now().Add(-linger)
			v.mu.Unlock()
			v.poke()
		}
		return len(f.m.convs.views) == 0
	})
	page()("unread")
}

// That Codex didn't use the settings of a new agent's folder stands above the conversation, also
// for who comes later and after a Resume, which says it again. What only a Resume says isn't shown.
func TestCodexLeftOut(t *testing.T) {
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	f.hear()
	const id = launch.HostID
	warning := func(folder string) string {
		return `{"method":"configWarning","params":{"summary":"Off until the project is trusted.\n    1. ` + folder + `/.codex\n       Do this."}}` + "\n"
	}
	for i, thread := range []string{thread1, thread2, "019f0000-0000-7000-8000-000000000003"} {
		path := filepath.Join(f.s.Home, ".codex/sessions/2026/12/26/rollout-2026-12-26T00-00-00-"+thread+".jsonl")
		check(t, os.MkdirAll(filepath.Dir(path), 0700))
		check(t, os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"`+thread+`"}}
{"type":"response_item","payload":{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"So."}]}}
`), 0600))
		files := map[string]string{"thread": thread, "says-prompt": codexTurn(thread, "one", "inProgress") + codexTurn(thread, "one", "completed")}
		switch i { // a line break in a folder's name can make it name another
		case 0:
			files["says-handshake"] = warning(f.s.Home+`/website/.codex\n    2. `+f.s.Home+`/website/o`) + warning(f.s.Home)
		case 2:
			files["says-handshake"] = warning("/elsewhere")
		}
		dir := filepath.Join(f.s.Home, "website/of", thread)
		check(t, os.MkdirAll(dir, 0700))
		for name, text := range files {
			check(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0600))
		}
		a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: thread, Box: id, Harness: "codex", Folder: dir, Name: "helper",
			Message: StartMessage{RID: testRID(i), Text: "Look."}})
		check(t, err)
		f.ready(t, id, a.Agent)
		until(t, "a turn", func() bool { return f.appSays(t, "dev_phone")[testRID(i)].Outcome == "delivered" })
		is := func(when string) {
			t.Helper()
			r, err := f.m.Converse(id, a.Agent)
			check(t, err)
			defer r.Close()
			var u conv.Update
			until(t, "a page", func() bool { u = r.Next(); return u.Whole && len(u.Entries) > 0 })
			var tops []*transcript.LeftOut
			for _, e := range u.Entries {
				if n := e.Events[0].Notice; n != nil {
					tops = append(tops, n.LeftOut)
				}
			}
			if i == 0 && (len(tops) != 1 || u.Entries[0].Events[0].Notice == nil || !slices.Equal(tops[0].Folders, []string{"~/website/.codex"})) || i != 0 && len(tops) != 0 || !u.FromStart {
				t.Errorf("agent %d, %s: %+v in %d entries", i, when, tops, len(u.Entries))
			}
		}
		is("live")
		check(t, os.WriteFile(dir+"/says-handshake", []byte(warning(f.s.Home+"/again")), 0600))
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + a.Run, Box: id, Agent: a.Agent, Run: a.Run}))
		f.ended(t, id, a.Agent)
		is("stopped")
		_, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "again" + thread, Box: id, Agent: a.Agent, Run: a.Run})
		check(t, err)
		f.ready(t, id, a.Agent)
		is("resumed")
		if said, err := f.m.saidOf(t.Context(), viewKey{id, a.Agent}); err != nil || (said.Top != nil) != (i == 0) {
			t.Errorf("agent %d after a Resume: %+v (%v)", i, said.Top, err)
		}
	}
	if n := count(t, f.db, "box_events WHERE kind='leftOut' AND decision='applied'"); n != 6 {
		t.Error(n, "are saved")
	}
}

// The first message can begin before the view was told that the thread has an ID by now. If the
// agent is gone by then, no more comes of it, and the page says so.
func TestViewsCodexBegins(t *testing.T) {
	for exited, want := range map[bool]string{false: "text:All do", true: "text:All do|notice"} {
		w := newWorld(t)
		w.m.convs.said = func(context.Context, viewKey) (codex.Said, error) { return codex.Said{}, nil }
		a := w.agent("b", "x")
		k := viewKey{"b", "x"}
		is := func(got viewRecord) {
			w.mu.Lock()
			defer w.mu.Unlock()
			got.run, got.harness, got.user = a.Run, "codex", t.TempDir()
			w.recs[k] = got
		}
		is(viewRecord{})
		w.m.convs.box("b", true)
		e := w.open(a)
		settle()
		is(viewRecord{session: thread1, exited: exited})
		live := func(typ, params string) viewEvent {
			return viewEvent{kind: evLive, run: a.Run, live: claude.Live{Type: typ, Frame: []byte(`{"method":"` + typ + `","params":` + params + `}`)}}
		}
		v := w.m.convs.views[k]
		v.mu.Lock()
		v.queue = append(v.queue, viewEvent{kind: evChanged}, live("item/started", `{"item":{"type":"agentMessage","id":"m1","text":""}}`),
			live("item/agentMessage/delta", `{"itemId":"m1","delta":"All do"}`))
		v.mu.Unlock()
		v.poke()
		settle()
		w.sees(e, want)
	}
}
