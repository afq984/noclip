package agy

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func trace(t *testing.T, name string) (sent, stdout []byte) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.SplitAfterSeq(b, []byte("\n")) {
		switch {
		case bytes.HasPrefix(line, []byte("> ")):
			sent = append(sent, line[2:]...)
		case bytes.HasPrefix(line, []byte("< ")):
			stdout = append(stdout, line[2:]...)
		case len(line) > 0:
			t.Fatalf("bad trace line %q", line)
		}
	}
	return
}

func TestRecordedWrites(t *testing.T) {
	for _, name := range []string{"new", "resume"} {
		sent, b := trace(t, name)
		var writes bytes.Buffer
		add := func(l adapter.Line, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			writes.Write(l.Bytes)
		}
		var c Capabilities
		init := decode(t, adapter.Input{Stdout: b[:bytes.IndexByte(b, '\n')+1]})
		if len(init.Observations) != 1 || json.Unmarshal(init.Observations[0].Payload, &c) != nil || !c.Append || !c.Resume {
			t.Fatal(init)
		}
		add(InitializeLine(id(1)))
		s := Start{Folder: "/tmp/disposable/project"}
		if name == "new" {
			s.Instructions = "fixture startup"
			add(SessionLine(id(2), s, c))
			add(PromptLine(id(3), session, "First"))
			add(PromptLine(id(4), session, "Permission"))
			add(RefuseLine(id(5), `"1"`))
			add(PromptLine(id(6), session, "Choices"))
			add(PromptLine(id(7), session, "Interrupt"))
			add(InterruptLine(id(8), session))
		} else {
			s.Session = session
			add(SessionLine(id(9), s, c))
			add(PromptLine(id(10), session, "Continue"))
			add(PromptLine(id(11), session, "Unfinished"))
		}
		if !bytes.Equal(writes.Bytes(), sent) {
			t.Fatalf("%s writes differ:\n%s", name, writes.String())
		}
	}
}

func TestRecordedReads(t *testing.T) {
	for _, tc := range []struct {
		name, initial, events, live string
		results                     []int  // negative for cancelled
		said                        string // the last message before each result, quoted
	}{
		{"new", "", "control session control result permission result result result",
			"usage_update thought:step-1:thinking text:step-1:one text:step-1:two tool_call:in_progress tool_call_update:pending session/request_permission tool_call_update:failed tool_call:in_progress tool_call_update:pending choices tool_call_update:completed text:step-8:prefix", []int{3, 4, 6, -7}, `"one two" "" "Which color?\n- [1] Blue\n- [2] Green\n" "prefix"`},
		{"resume", session, "control session control result", "text:step-11:after-resume text:step-13:partial", []int{10}, `"after-resume"`},
		{"move", session, "result result", "text:step-1:stub-part text:step-1:stub-suffix text:step-3:reply-text", []int{3, 4}, `"stub-part" "reply-text"`},
		{"late", session, "result result result", "text:step-281:ready user_message_chunk text:step-284:ready", []int{5, -6, 7}, `"ready" "" "ready"`},
		{"daemon", session, "result result", "tool_call:in_progress text:step-3:parent-done tool_call_update:completed text:step-5:reply-text text:step-7:after-background", []int{3, 4}, `"parent-done" "after-background"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, b := trace(t, tc.name)
			out := replay(t, tc.initial, b)
			var events, live []string
			var results []adapter.Observation
			for i, o := range out.Observations {
				events = append(events, o.Kind)
				switch o.Kind {
				case "result":
					results = append(results, o)
				case "session":
					if o.Correlation != session || out.Observations[i+1].End != o.End || out.Observations[i+1].Ordinal != 1 {
						t.Fatal(o)
					}
				case "control":
					if !strings.Contains(string(o.Payload), `"subtype":"success"`) || o.Correlation == "" {
						t.Fatal(o)
					}
				case "permission":
					if o.Question != `"1"` || o.Turn != "" || !bytes.Contains(o.Payload, []byte(`"options"`)) || !bytes.Contains(o.Payload, []byte("touch policy-marker")) || !bytes.Contains(o.Payload, []byte("20000000-0000-4000-8000-000000000001")) {
						t.Fatal(o)
					}
				}
			}
			var said []string
			for _, o := range results {
				said = append(said, strconv.Quote(out.Said[o.End].Text))
			}
			if got := strings.Join(said, " "); got != tc.said {
				t.Error("said", got)
			}
			if got := strings.Join(events, " "); got != tc.events || len(results) != len(tc.results) {
				t.Fatal(got)
			}
			for i, n := range tc.results {
				o := results[i]
				status, reason := "completed", "end_turn"
				if n < 0 {
					n, status, reason = -n, "interrupted", "cancelled"
				}
				var p struct{ Status, StopReason, Question string }
				if json.Unmarshal(o.Payload, &p) != nil || (p.Question != "") != (tc.name == "new" && n == 6) || p.Status != status || p.StopReason != reason || o.Turn != id(n) || o.Correlation != o.Turn {
					t.Fatal(o)
				}
			}
			for _, v := range out.Live {
				if v.Unrecognized {
					live = append(live, "?"+v.Type)
					continue
				}
				var f struct{ Params SessionUpdate }
				if json.Unmarshal(v.Frame, &f) != nil || f.Params.SessionID != session {
					t.Fatal(v)
				}
				u := f.Params.Update
				switch v.Type {
				case "agent_message_chunk", "agent_thought_chunk":
					var c struct{ Text string }
					if json.Unmarshal(u.Content, &c) != nil {
						t.Fatal(v)
					}
					if u.MessageID == "" && c.Text == "\nWhich color?\n- [1] Blue\n- [2] Green\n" {
						live = append(live, "choices")
						continue
					}
					kind := "text"
					if v.Type == "agent_thought_chunk" {
						kind = "thought"
					}
					live = append(live, kind+":"+u.MessageID+":"+strings.TrimSpace(c.Text))
				case "tool_call", "tool_call_update":
					if u.ToolCallID == "" || u.SessionUpdate != v.Type {
						t.Fatal(v)
					}
					live = append(live, v.Type+":"+u.Status)
				default:
					live = append(live, v.Type)
				}
			}
			if got := strings.Join(live, " "); got != tc.live {
				t.Fatal(got)
			}
			if (tc.name == "move" || tc.name == "daemon") && out.Live[0].End >= results[0].End {
				t.Fatal("missing initial frame")
			}
			if tc.name == "move" && out.Live[1].End <= results[0].End || tc.name == "daemon" && out.Live[2].End <= results[0].End {
				t.Fatal("missing late frame")
			}
		})
	}
}
