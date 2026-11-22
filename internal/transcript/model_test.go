package transcript

import (
	"encoding/json"
	"testing"
)

func TestCodecs(t *testing.T) {
	id := EventID{18734, 1}
	b, _ := json.Marshal(id)
	if string(b) != `"18734:1"` {
		t.Fatal(string(b))
	}
	var got EventID
	if json.Unmarshal(b, &got) != nil || got != id {
		t.Fatal(got)
	}
	p := Pos{KeyHash("claude/example"), "0123456789abcdef", 42}
	if q, e := ParsePos(p.String()); e != nil || q != p {
		t.Fatal(q, e)
	}
	h := Handle{p, 2, "diff"}
	if q, e := ParseHandle(h.String()); e != nil || q != h {
		t.Fatal(q, e)
	}
	c := Cursor{p.KeyH, p.Gen, "claude1", "identity1", 42, 123}
	if q, e := ParseCursor(c.String()); e != nil || q != c {
		t.Fatal(q, e)
	}
	for _, s := range []string{"-1:0", "0:-1", "a:1", "0:1:2"} {
		if _, e := ParseID(s); e == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"bad", "00000000:x:1", "00000000::-1"} {
		if _, e := ParsePos(s); e == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"00000000::1:0/other", "00000000::1:-1/text"} {
		if _, e := ParseHandle(s); e == nil {
			t.Fatal(s)
		}
	}
}
func TestEventWireGolden(t *testing.T) {
	for _, s := range []string{
		`{"id":"4:0","kind":"user","source":"prompt","text":"hi"}`,
		`{"hidden":true,"id":"4:1","kind":"thinking","text":""}`,
		`{"callId":"x","id":"4:2","kind":"result","lines":0,"status":"ok","text":""}`,
		`{"id":"4:3","kind":"boundary","type":"compaction"}`,
		`{"id":"4:4","kind":"unknown","type":"claude:new"}`,
	} {
		var e Event
		if err := json.Unmarshal([]byte(s), &e); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(e)
		if err != nil || string(b) != s {
			t.Fatalf("%s %v", b, err)
		}
	}
	if _, err := json.Marshal(Event{Kind: "text", Text: &Text{}, User: &UserMsg{}}); err == nil {
		t.Fatal("invalid union accepted")
	}
}
