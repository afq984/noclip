package agy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func decode(t *testing.T, in adapter.Input) adapter.Output {
	t.Helper()
	out, err := DecodeRead(in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func replay(t *testing.T, s string, b []byte) adapter.Output {
	t.Helper()
	whole := decode(t, adapter.Input{Session: s, Stdout: b, StdoutEOF: true})
	var cp adapter.Checkpoint
	var pieces adapter.Output
	for i := range b {
		part := decode(t, adapter.Input{Checkpoint: cp, Session: s, Stdout: b[cp.Stdout : i+1], StdoutEOF: i == len(b)-1})
		cp.Stdout += part.Stdout
		cp.Version, cp.State = part.Version, part.State
		pieces.Observations = append(pieces.Observations, part.Observations...)
		pieces.Live = append(pieces.Live, part.Live...)
		pieces.Faults = append(pieces.Faults, part.Faults...)
		for end, said := range part.Said {
			if pieces.Said == nil {
				pieces.Said = make(map[int64]adapter.Said)
			}
			pieces.Said[end] = said
		}
	}
	pieces.Stdout, pieces.Version, pieces.State = cp.Stdout, cp.Version, cp.State
	if !reflect.DeepEqual(pieces, whole) || whole.Stdout != int64(len(b)) || len(whole.Faults) != 0 {
		t.Fatalf("split read differs or stalled at %d", cp.Stdout)
	}
	for _, l := range whole.Live {
		if !bytes.HasSuffix(b[:l.End], l.Frame) {
			t.Fatal("wrong frame offset", l.End)
		}
	}
	return whole
}

func rpc(method string, n int, body string) string {
	return `{"jsonrpc":"2.0","id":"` + method + ":" + id(n) + `",` + body + "}\n"
}

func TestReplies(t *testing.T) {
	failure := `"error":{"code":-32000,"message":"failed"}`
	raw := rpc("session/new", 1, failure) + rpc("session/prompt", 2, failure) + rpc("future", 3, `"result":[42]`) + rpc("future", 4, failure)
	out := replay(t, session, []byte(raw))
	if len(out.Observations) != 4 || len(out.Live) != 0 {
		t.Fatal(out)
	}
	for i, o := range out.Observations {
		if o.Kind == "control" {
			var got struct{ Method string }
			if json.Unmarshal(o.Payload, &got) != nil || got.Method != []string{"session/new", "", "future", "future"}[i] {
				t.Fatal("wrong control method", string(o.Payload))
			}
		}
		if o.Correlation != id(i+1) {
			t.Fatal(o)
		}
		if i == 1 {
			if o.Kind != "result" || o.Turn != id(2) || !strings.Contains(string(o.Payload), `"status":"failed"`) {
				t.Fatal(o)
			}
		} else if o.Kind != "control" || o.Turn != "" {
			t.Fatal(o)
		}
		if i != 2 && !strings.Contains(string(o.Payload), `"code":-32000`) {
			t.Fatal(o)
		}
	}
}

func TestRequestDirection(t *testing.T) {
	for _, q := range []string{"1", `"1"`, "9007199254740993", `"session/prompt:` + id(3) + `"`} {
		raw := `{"jsonrpc":"2.0","method":"future","id":` + q + `,"params":[]}` + "\n"
		out := replay(t, "", []byte(raw))
		if len(out.Observations) != 1 || len(out.Live) != 1 || !out.Live[0].Unrecognized {
			t.Fatal(out)
		}
		o := out.Observations[0]
		if o.Kind != "permission" || o.Question != q || o.Turn != "" || o.Correlation != "" {
			t.Fatal(o)
		}
		if _, err := RefuseLine(id(2), o.Question); err != nil {
			t.Fatal(err)
		}
	}
}

func update(s, u string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + s + `","update":` + u + "}}\n"
}

func TestSessionScope(t *testing.T) {
	other := id(2)
	raw := rpc("session/resume", 1, `"result":{"sessionId":"`+other+`"}`) +
		update(other, `{"sessionUpdate":"tool_call","toolCallId":"foreign"}`) +
		`{"jsonrpc":"2.0","method":"session/request_permission","id":0,"params":{"sessionId":"` + other + `"}}` + "\n" +
		update(session, `{"sessionUpdate":"tool_call_update","toolCallId":"own"}`)
	out := replay(t, session, []byte(raw))
	if len(out.Observations) != 2 || out.Observations[0].Kind != "fault" || out.Observations[1].Question != "0" ||
		!bytes.Contains(out.Observations[1].Payload, []byte(`"foreign":true`)) ||
		len(out.Live) != 1 || !bytes.Contains(out.Live[0].Frame, []byte("own")) {
		t.Fatal(out)
	}
}

func TestUnknown(t *testing.T) {
	raw := update(session, `{"sessionUpdate":"future","status":{"unknown":true}}`) +
		update(session, `{"sessionUpdate":"agent_message_chunk","content":{"type":"image"}}`) +
		`{"jsonrpc":"2.0","method":"future/notice","params":[1]}` + "\n"
	out := replay(t, session, []byte(raw))
	if len(out.Observations) != 0 || len(out.Live) != 3 {
		t.Fatalf("lost unknown notification: %d live, %d observations", len(out.Live), len(out.Observations))
	}
	for i, typ := range []string{"future", "agent_message_chunk", "future/notice"} {
		if v := out.Live[i]; v.Type != typ || !v.Unrecognized {
			t.Fatal(v)
		}
	}
}

func TestOddUpdates(t *testing.T) {
	for _, tc := range []struct{ kind, body string }{
		{"agent_message_chunk", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text"}}`},
		{"agent_thought_chunk", `{"sessionUpdate":"agent_thought_chunk","messageId":5,"content":{"type":"text","text":"x"}}`},
		{"tool_call", `{"sessionUpdate":"tool_call","status":"pending"}`},
		{"tool_call_update", `{"sessionUpdate":"tool_call_update"}`},
		{"session/update", `{"content":"no kind"}`},
		{"session/update", `42`},
	} {
		raw := update(session, tc.body)
		out := replay(t, session, []byte(raw))
		if len(out.Observations) != 0 || len(out.Live) != 1 || !out.Live[0].Unrecognized ||
			out.Live[0].Type != tc.kind || string(out.Live[0].Frame) != raw {
			t.Errorf("did not preserve %s as unrecognized", tc.body)
		}
	}
	for _, other := range []string{"not-a-uuid", "", id(2)} {
		out := replay(t, session, []byte(update(other, `{}`)))
		if len(out.Observations) != 0 || len(out.Live) != 0 {
			t.Errorf("displayed or suspended on a different session %q", other)
		}
	}
}

func TestFaults(t *testing.T) {
	good := rpc("session/prompt", 9, `"result":{"stopReason":"end_turn"}`)
	for _, bad := range []string{
		"bad\n", "\xff\n",
		rpc("initialize", 1, `"result":{"protocolVersion":2}`),
		rpc("session/new", 2, `"result":{}`),
		strings.Replace(good, `"result"`, `"method":"","result"`, 1),
		rpc("session/prompt", 6, `"error":{}`),
		strings.Replace(good, id(9), "bad", 1),
	} {
		out := replay(t, session, []byte(bad+good+strings.TrimSuffix(good, "\n")))
		if len(out.Observations) != 3 || out.Observations[1].Turn != id(9) {
			t.Fatal(bad, out)
		}
		for i, code := range map[int]string{0: "malformed", 2: "truncated"} {
			if got, ok := Suspends(out.Observations[i]); !ok || got != code {
				t.Fatal(bad, out.Observations[i])
			}
		}
	}
}

func TestLimits(t *testing.T) {
	for _, c := range []adapter.Checkpoint{{Version: 2, State: []byte("{}")}, {Version: 1, State: []byte("null")}, {Version: 1, State: []byte(`{"Session":"invalid"}`)}, {Version: 1, State: make([]byte, adapter.MaxState+1)}} {
		out := decode(t, adapter.Input{Checkpoint: c, Stdout: []byte("bad\n")})
		if out.Stdout != 0 || len(out.Faults) != 1 || out.Faults[0].Code != "state" {
			t.Fatal("bad checkpoint accepted")
		}
	}
	out := decode(t, adapter.Input{Checkpoint: adapter.Checkpoint{Stdout: 33}, Stdout: make([]byte, adapter.MaxLine), Stderr: bytes.Repeat([]byte("a"), 5000)})
	if out.Stdout != 0 || out.Stderr != 5000 || len(out.Faults) != 1 || out.Faults[0].Code != "oversized" || out.Faults[0].Offset != 33 || len(Stderr(out.State)) != 4096 || len(out.State) > adapter.MaxState {
		t.Fatal(out.Faults)
	}
}

func TestLimitedOrRefusedPrompt(t *testing.T) {
	for _, reason := range []string{"max_tokens", "max_turn_requests", "refusal"} {
		out := replay(t, session, []byte(rpc("session/prompt", 4, `"result":{"stopReason":"`+reason+`"}`)))
		if len(out.Observations) != 1 {
			t.Fatal(out)
		}
		o := out.Observations[0]
		var p struct{ Status, StopReason string }
		if o.Kind != "result" || o.Correlation != id(4) || o.Turn != id(4) ||
			json.Unmarshal(o.Payload, &p) != nil || p.StopReason != reason || p.Status != "failed" {
			t.Errorf("%s: got %s %s", reason, o.Kind, o.Payload)
		}
	}
}

// A model's error, as 1.6.4 told of one. Words before the last message don't count.
func TestEndedByError(t *testing.T) {
	says := func(step, text string) string {
		return update(session, `{"sessionUpdate":"agent_message_chunk","messageId":"`+step+`","content":{"type":"text","text":"`+text+`"}}`)
	}
	const (
		failed = "\\n⚠ agent executor error: Error 429, Message: No more.\\n"
		again  = "\\n⚠ API error (attempt 1): Error 503, Message: Busy.\\n"
	)
	for frames, want := range map[string]string{
		says("step-1", "I'll look.") + says("step-3", failed):  "failed Error 429, Message: No more.",
		says("step-1", failed) + says("step-3", "It's there."): "completed ",
		says("step-1", "It said:"+failed):                      "completed ",
		// With a Google login the words are others.
		says("step-1", `\n⚠ RESOURCE_EXHAUSTED (code 429): No more.\n`):     "failed RESOURCE_EXHAUSTED (code 429): No more.",
		says("step-1", `\n⚠ Authentication expired. Please log back in.\n`): "failed Authentication expired. Please log back in.",
		// It tried again, and ended without words.
		says("step-1", again): "completed ",
		says("step-1", again) + update(session, `{"sessionUpdate":"tool_call","toolCallId":"step-2","kind":"execute","title":"date","status":"in_progress"}`): "completed ",
		says("step-1", again) + says("step-2", failed): "failed Error 429, Message: No more.",
		// The model's own words.
		says("step-1", `\n⚠ Mind the gap.`):                             "completed ",
		says("step-1", `⚠ Mind the gap.\n`):                             "completed ",
		says("step-1", `\n⚠ Mind`) + says("step-1", ` the gap.\n`):      "completed ",
		says("step-1", `\n⚠ Mind the gap.\n`) + says("step-1", "More."): "completed ",
	} {
		out := replay(t, session, []byte(frames+rpc("session/prompt", 4, `"result":{"stopReason":"end_turn"}`)))
		var p struct{ Status, Error string }
		if len(out.Observations) != 1 || json.Unmarshal(out.Observations[0].Payload, &p) != nil || p.Status+" "+p.Error != want {
			t.Errorf("%+v, want %q", p, want)
		}
	}
	// The turn after it says nothing, and wasn't stopped by an error.
	out := replay(t, session, []byte(says("step-1", failed)+rpc("session/prompt", 4, `"result":{"stopReason":"end_turn"}`)+rpc("session/prompt", 5, `"result":{"stopReason":"end_turn"}`)))
	if n := len(out.Observations); n != 2 || !bytes.Contains(out.Observations[1].Payload, []byte(`"completed"`)) {
		t.Errorf("%d results, %s", n, out.Observations[n-1].Payload)
	}
}

func TestUnknownStopReason(t *testing.T) {
	out := replay(t, session, []byte(rpc("session/prompt", 4, `"result":{"stopReason":"future"}`)))
	if len(out.Observations) != 1 {
		t.Fatal(out)
	}
	o := out.Observations[0]
	if code, ok := Suspends(o); !ok || code != "stop_reason" || o.Correlation != id(4) || !bytes.Contains(o.Payload, []byte(`"stopReason":"future"`)) {
		t.Fatal(o)
	}
}

func TestKnownUpdates(t *testing.T) {
	for _, kind := range []string{"usage_update", "available_commands_update", "config_option_update", "session_info_update", "user_message_chunk"} {
		raw := update(session, `{"sessionUpdate":"`+kind+`","content":{"type":"text","text":"echo"}}`)
		out := replay(t, session, []byte(raw))
		if len(out.Observations) != 0 || len(out.Live) != 1 || out.Live[0].Unrecognized || out.Live[0].Type != kind {
			t.Errorf("%s should stay live without an unknown event notice", kind)
		}
	}
}

func TestSavedRequestLimit(t *testing.T) {
	for _, tc := range []struct{ method, text string }{
		{"session/request_permission", strings.Repeat("界", 2<<20)},
		{strings.Repeat("<", 4096), strings.Repeat("&", 3000)},
	} {
		raw := []byte(`{"jsonrpc":"2.0","method":"` + tc.method + `","id":77,"params":{"command":"head` + tc.text + `tail"}}` + "\n")
		out := decode(t, adapter.Input{Session: session, Stdout: raw})
		if len(out.Live) != 1 || !bytes.Equal(out.Live[0].Frame, raw) || len(out.Observations) != 1 {
			t.Fatal("lost live request or refusal")
		}
		o := out.Observations[0]
		var p struct{ Method, ParamsPreview string }
		if o.Kind != "permission" || o.Question != "77" || len(o.Payload) > 16<<10 || json.Unmarshal(o.Payload, &p) != nil ||
			p.Method == "" || !strings.HasPrefix(p.ParamsPreview, `{"command":"head`) || strings.Contains(p.ParamsPreview, "�") {
			t.Errorf("bad saved request (%d bytes)", len(o.Payload))
		}
	}
}

func TestErrorData(t *testing.T) {
	for _, method := range []string{"session/new", "session/prompt"} {
		for _, data := range []string{`{"why":[9007199254740993,"details"]}`, `null`, `"head` + strings.Repeat("界", 2000) + `"`} {
			raw := rpc(method, 1, `"error":{"code":-32603,"message":"failed","data":`+data+`}`)
			out := replay(t, session, []byte(raw))
			var p struct{ Data, DataPreview json.RawMessage }
			if len(out.Observations) != 1 || json.Unmarshal(out.Observations[0].Payload, &p) != nil {
				t.Fatal("lost error reply")
			}
			if len(data) <= 4096 {
				if string(p.Data) != data || p.DataPreview != nil {
					t.Errorf("%s: lost data %s", method, data)
				}
			} else if p.Data != nil || len(p.DataPreview) > 4096 || !bytes.Contains(p.DataPreview, []byte("head")) {
				t.Errorf("%s: missing or oversized data preview", method)
			}
		}
	}
}

// A result names the question that is still open, however long ago it was asked.
func TestOpenQuestion(t *testing.T) {
	call := func(update string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + session + `","update":{` + update + `}}}` + "\n"
	}
	const asks = `"sessionUpdate":"tool_call","name":"ask_question","status":"in_progress","toolCallId":`
	long := strings.Repeat("é", 200)
	var many strings.Builder
	for i := range maxQuestions + 1 {
		many.WriteString(call(asks + `"` + strconv.Itoa(i) + long + `"`))
	}
	for _, tc := range []struct{ name, frames, want string }{
		{"none", call(`"sessionUpdate":"tool_call","name":"run_command","status":"in_progress","toolCallId":"a"`), ""},
		{"asked", call(asks + `"a"`), "a"},
		{"failed", call(asks+`"a"`) + call(`"sessionUpdate":"tool_call_update","status":"failed","toolCallId":"a"`), ""},
		{"answered", call(asks+`"a"`) + call(`"sessionUpdate":"tool_call_update","status":"completed","toolCallId":"a"`), ""},
		{"still open", call(asks+`"a"`) + call(`"sessionUpdate":"tool_call_update","toolCallId":"a"`), "a"},
		{"another's end", call(asks+`"a"`) + call(asks+`"b"`) + call(`"sessionUpdate":"tool_call_update","status":"completed","toolCallId":"a"`), "b"},
		{"long", call(asks + `"` + long + `"`), long[:256]},
		{"many", many.String(), "0" + long[:254]},
		{"another session's", strings.Replace(call(asks+`"a"`), session, id(9), 1), ""},
	} {
		for _, end := range []string{`"result":{"stopReason":"end_turn"}`, `"error":{"code":-1,"message":"failed"}`} {
			result := rpc("session/prompt", 4, end)
			out := replay(t, session, []byte(tc.frames+result+result))
			for _, o := range out.Observations {
				var p struct{ Question string }
				if err := json.Unmarshal(o.Payload, &p); err != nil || p.Question != tc.want {
					t.Errorf("%s: %q (%v)", tc.name, p.Question, err)
				}
			}
			var kept struct{ Questions []string }
			if err := json.Unmarshal(out.State, &kept); err != nil || len(out.Observations) != 2 || len(kept.Questions) > maxQuestions {
				t.Error(tc.name, len(out.Observations), len(kept.Questions), err)
			}
		}
	}
}

func TestOptionalFields(t *testing.T) {
	missing := replay(t, session, []byte(rpc("session/prompt", 3, `"result":null`)))
	if len(missing.Observations) != 1 {
		t.Fatal(missing)
	}
	if code, _ := Suspends(missing.Observations[0]); code != "unmatched_reply" {
		t.Fatal(code)
	}
	raw := rpc("session/prompt", 1, `"method":null,"result":{"stopReason":"end_turn"},"error":null`) + rpc("session/prompt", 2, `"result":null,"error":{"code":1,"message":"x"}`) +
		`{"jsonrpc":"2.0","method":"future","id":null,"error":null}` + "\n"
	out := replay(t, session, []byte(raw))
	if len(out.Observations) != 2 || out.Observations[0].Kind != "result" || out.Observations[1].Kind != "result" || len(out.Live) != 1 {
		t.Fatal(out.Observations)
	}
}
