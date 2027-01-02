package claude

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript"
)

// answers serves the Messages API: each reply is a list of blocks streamed
// in pieces, chosen by the newest prompt's marker, under its own message ID.
type answers struct{ n atomic.Int64 }

func (s *answers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model    string
		Stream   bool
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream || len(req.Messages) == 0 {
		http.Error(w, "unexpected request", http.StatusNotFound)
		return
	}
	n := s.n.Add(1)
	// The newest marker decides: the CLI adds messages of its own, and repeats
	// prompts that had no answer.
	all, last := quoted(req.Messages), ""
	for _, m := range []string{"tool_result", "@tools", "@slow", "@brief", "@fail", "@plain"} {
		if last == "" || strings.LastIndex(all, m) > strings.LastIndex(all, last) {
			last = m
		}
	}
	if last == "@fail" {
		http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"refused by the stub"}}`, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(typ string, data map[string]any) {
		data["type"] = typ
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
		w.(http.Flusher).Flush()
	}
	block := 0
	send := func(start map[string]any, deltas ...map[string]any) {
		event("content_block_start", map[string]any{"index": block, "content_block": start})
		for _, d := range deltas {
			event("content_block_delta", map[string]any{"index": block, "delta": d})
			time.Sleep(20 * time.Millisecond)
		}
		event("content_block_stop", map[string]any{"index": block})
		block++
	}
	text := func(pieces int) {
		var ds []map[string]any
		for i := range pieces {
			ds = append(ds, map[string]any{"type": "text_delta", "text": fmt.Sprintf("answer %d.%d part %d ", n, block, i)})
		}
		send(map[string]any{"type": "text", "text": ""}, ds...)
	}
	event("message_start", map[string]any{"message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant",
		"model": req.Model, "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	stop := "end_turn"
	switch {
	case last == "tool_result":
		text(2)
	case last == "@tools":
		stop = "tool_use"
		send(map[string]any{"type": "thinking", "thinking": ""}, map[string]any{"type": "thinking_delta", "thinking": "let me "},
			map[string]any{"type": "thinking_delta", "thinking": "see"}, map[string]any{"type": "signature_delta", "signature": "c2ln"})
		text(3)
		for i := range 2 {
			send(map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d_%d", n, i), "name": "Bash", "input": map[string]any{}},
				map[string]any{"type": "input_json_delta", "partial_json": fmt.Sprintf(`{"command":"sleep %.1f; echo out %d.%d",`, 0.8-0.6*float64(i), n, i)},
				map[string]any{"type": "input_json_delta", "partial_json": `"description":"probe"}`})
		}
	case last == "@slow":
		text(200)
	case last == "@brief":
		text(20)
	default:
		text(1)
	}
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]any{})
}

// said is what the user reads in rows: a prompt line by line, anything else whole.
func said(items []Row) (out []string) {
	for _, r := range items {
		for _, e := range r.Events {
			switch {
			case e.User != nil:
				for _, s := range strings.FieldsFunc(e.User.Text, func(r rune) bool { return r == '\n' }) {
					out = append(out, "user:"+s)
				}
				for _, m := range e.User.Images {
					out = append(out, fmt.Sprint("image:", m.Bytes))
				}
			case e.Call != nil:
				out = append(out, "call:"+e.Call.CallID)
			case e.Result != nil:
				out = append(out, "result:"+e.Result.CallID)
			case e.Thinking != nil:
				out = append(out, "thinking:"+e.Thinking.Text)
			case e.Text != nil:
				out = append(out, "text:"+strings.TrimSpace(e.Text.Text))
			case e.Notice != nil && e.Notice.Code == "command-output": // live, it's the agent's text
				out = append(out, "text:"+strings.TrimSpace(e.Notice.Text))
			case e.Notice != nil:
				out = append(out, "notice:"+e.Notice.Code)
			default:
				out = append(out, string(e.Kind))
			}
		}
	}
	return out
}

// isPart reports whether x is the start of the agent's text y.
func isPart(x, y string) bool {
	return (strings.HasPrefix(x, "text:") || strings.HasPrefix(x, "thinking:")) && strings.HasPrefix(y, x)
}

// TestViewLive reads the pinned CLI's session file with the real helper while
// the CLI writes it, in the sandbox TestCLIAcceptsLines uses. One view reads
// the file after every frame, one after each turn and one only in the end.
// One more joins partway through a message. Nothing that a view showed ever
// goes away, though it can grow, and all is in the order of the file. In the
// end the file has replaced every live message. Resume must repeat no message:
// a View takes a repeat for a new message where it's seen, and would put
// waiting ones too early. Of two tools that run at once, the second is done
// first. Readers follow each view.
func TestViewLive(t *testing.T) {
	if os.Getenv("NOCLIP_CLAUDE_INSIDE") != "1" {
		sandbox(t)
		return
	}
	loopbackOnly(t)
	api := httptest.NewServer(&answers{})
	defer api.Close()
	const home, box, device = "/home/probe", "b-0123456789abcdef", "device:d-1"
	folder := home + "/a view's \"folder\" 字"
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	session, err := NewSession()
	if err != nil {
		t.Fatal(err)
	}
	refresh := func(v *View) (waiting bool) {
		t.Helper()
		waiting, _, err := v.Refresh(t.Context(), func(off, n int64) (Range, error) { return ReadRange(t.Context(), served(home), session, off, n) })
		if err != nil && err != ErrNoFile {
			t.Fatal(err)
		}
		return waiting
	}
	type step struct {
		after string
		said  []string
	}
	views := map[string]*View{"every frame": NewView(), "every turn": NewView(), "never": NewView()}
	steps, asking := map[string][]step{}, map[string]*readers{}
	key := 0
	run := func(op Operation, talk func(c *cli, prompt func(...Block) Line, text func(string) Line)) {
		t.Helper()
		snapshot := SnapshotDefault
		if op == Attach {
			snapshot = SnapshotOff
		}
		cmd, err := Command(home, Start{Operation: op, Session: session, Folder: folder, Mode: ModeNoAsk, StockText: "Stock text.", Snapshot: snapshot})
		if err != nil {
			t.Fatal(err)
		}
		before := NewView() // as after a restart of the hub
		if refresh(before); op != Create {
			views["since "+string(op)] = before
		}
		c, in := startCLI(t, cmd, api.URL), Input{Session: session}
		c.saw = func(line []byte) {
			in.Stdout = line
			out, err := Decode(in)
			if err != nil || len(out.Faults) > 0 || out.Stdout != int64(len(line)) {
				t.Fatalf("decoding %s: %v %+v", line, err, out.Faults)
			}
			in.Checkpoint = Checkpoint{Stdout: in.Checkpoint.Stdout + out.Stdout, Version: out.Version, State: out.State}
			for _, l := range out.Live {
				var r Row
				if v, err := transcript.Decode(l.Frame); err == nil && l.Type != "stream_event" {
					r.link(v)
				}
				for _, old := range before.Items() {
					if r.id != "" && (r.id == old.id || slices.Contains(old.merged, r.id)) {
						t.Errorf("%s repeats a message: %s", op, l.Frame)
					}
				}
				for name, v := range views {
					if v.Live(op, l); l.Type == "result" && name == "every turn" {
						refresh(v)
					}
				}
			}
			for name, v := range views {
				if name == "every frame" {
					refresh(v)
				}
				if asking[name] == nil {
					asking[name] = follow(t, v)
				}
				asking[name].look(name)
				steps[name] = append(steps[name], step{fmt.Sprintf("%s, %.300s", op, line), said(v.Items())})
			}
		}
		prompt := func(blocks ...Block) Line {
			t.Helper()
			key++
			l := must(t)(PromptLine(LineID(box, device, fmt.Sprint(key)), blocks))
			c.write(l)
			return l
		}
		init := must(t)(InitializeLine(LineID(box, "hub", "init:"+string(op))))
		c.write(init)
		c.await(func(f frame) bool { return f.Type == "control_response" && f.Response.RequestID == init.ID })
		talk(c, prompt, func(s string) Line { t.Helper(); return prompt(Block{Text: s}) })
		c.close()
	}
	run(Create, func(c *cli, prompt func(...Block) Line, text func(string) Line) {
		done := func(l Line) { t.Helper(); c.await(lifecycle(l.ID, "completed")) }
		streaming := func(part string) {
			t.Helper()
			c.await(func(f frame) bool { return f.Type == "stream_event" && strings.Contains(string(f.raw), part) })
		}
		tools := text("@tools one")
		streaming("input_json_delta")
		views["partway"] = NewView()
		text("@plain joins the turn")
		done(tools)
		text("@brief two")
		streaming("part 1")
		text("queued three")
		prompt(Block{Text: "queued four"}, Block{MediaType: "image/png", Data: pixel})
		done(text("@plain queued five"))
		slow := text("@slow six")
		streaming("part 3")
		c.write(must(t)(InterruptLine(LineID(box, device, "interrupt"), false)))
		c.await(lifecycle(slow.ID, "cancelled"))
		done(text("/cost"))
		done(text("@plain seven"))
		done(text("/compact"))
		c.await(lifecycle(text("@fail eight").ID, "cancelled")) // so does an API error
		done(text("@plain last"))
	})
	for _, op := range []Operation{Resume, Attach} {
		run(op, func(c *cli, _ func(...Block) Line, text func(string) Line) {
			c.await(lifecycle(text("@tools after "+string(op)).ID, "completed"))
		})
	}

	final := NewView()
	refresh(final)
	want, whole, outputs := shown(final), said(final.Items()), []string{}
	for _, r := range final.Items() {
		if n := r.Events[0].Notice; n != nil && n.Code == "command-output" {
			outputs = append(outputs, said([]Row{r})...)
		}
	}
	t.Logf("the final file:\n%s", strings.Join(want, "\n"))
	for _, s := range []string{"file user:@plain joins the turn", "file user:queued three\n\nqueued four\n@plain queued five+image", "file notice:command-output", "file boundary:", "file text:API Error: 400 refused by the stub"} {
		if !slices.Contains(want, s) {
			t.Errorf("the final file has no %q", s)
		}
	}
	results := slices.DeleteFunc(slices.Clone(whole), func(s string) bool { return !strings.HasPrefix(s, "result:") })
	if want := []string{"result:toolu_1_1", "result:toolu_1_0"}; !slices.Equal(results[:2], want) { // two at once
		t.Errorf("the first results are %q, want %q", results[:2], want)
	}
	for name, v := range views {
		asking[name].look(name)
		t.Logf("%s: a reader started over %d times in %d steps", name, asking[name].all[0].wholes-1, len(steps[name]))
		twice, grew, notices := 0, 0, 0
		var last []string
		for _, s := range steps[name] {
			if name == "partway" {
				all := len(s.said)
				s.said = slices.DeleteFunc(s.said, func(x string) bool { return x == "notice:joined-late" })
				notices += all - len(s.said)
			}
			for _, x := range last {
				if slices.Contains(s.said, x) {
					continue
				}
				if !slices.ContainsFunc(s.said, func(y string) bool { return isPart(x, y) }) {
					t.Fatalf("%s, after %s: %q went away from %q", name, s.after, x, last)
				}
				grew++
			}
			last = s.said
			at := 0
			for i, x := range s.said {
				if slices.Contains(s.said[i+1:], x) {
					twice++ // an early echo, before the message that repeats it
					continue
				}
				// The CLI prints a command's output before it echoes the command.
				if slices.Contains(outputs, x) {
					continue
				}
				next := slices.IndexFunc(whole[at:], func(y string) bool { return x == y || isPart(x, y) })
				if next < 0 {
					t.Fatalf("%s, after %s: %q isn't in the final file, or out of order: %q", name, s.after, x, s.said)
				}
				at += next
			}
		}
		if refresh(v) {
			t.Errorf("%s: live messages still wait for their rows", name)
		}
		if got := shown(v); !slices.Equal(got, want) {
			t.Errorf("%s, in the end:\n%s", name, strings.Join(got, "\n"))
		}
		if !strings.HasPrefix(name, "since") && twice == 0 || grew == 0 {
			t.Errorf("%s: %d early echoes, and %d times a text grew", name, twice, grew)
		}
		if name == "partway" && (notices == 0 || slices.Contains(last, "notice:joined-late")) {
			t.Errorf("%s: %d notices, in the end %q", name, notices, last)
		}
	}
}
