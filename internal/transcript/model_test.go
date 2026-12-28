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
	c := Cursor{KeyH: p.KeyH, Gen: p.Gen, PV: "claude1", Off: 42, Anchor: 123}
	if q, e := ParseCursor(c.String()); e != nil || q != c {
		t.Fatal(q, e)
	}
	// A well-formed c2 cursor decodes as legacy, so a read can reset it.
	var legacy Cursor
	if e := json.Unmarshal([]byte(`"c2:ffebe1cd:0123456789abcdef:claude7:identity1:4498:6987f16a"`), &legacy); e != nil {
		t.Fatal(e)
	}
	if want := (Cursor{0xffebe1cd, "0123456789abcdef", "claude7", 4498, 0x6987f16a, true}); legacy != want {
		t.Fatal(legacy)
	}
	if legacy.String() != "c3:ffebe1cd:0123456789abcdef:claude7:4498:6987f16a" {
		t.Fatal(legacy.String())
	}
	for _, bad := range []string{
		"c2:ffebe1cd:0123456789abcdef:claude7::4498:6987f16a",
		"c2:ffebe1cd:0123456789abcdef::identity1:4498:6987f16a",
		"c2:ffebe1c:0123456789abcdef:claude7:identity1:4498:6987f16a",
		"c2:ffebe1cd:xyz:claude7:identity1:4498:6987f16a",
		"c2:ffebe1cd:0123456789abcdef:claude7:identity1:-1:6987f16a",
		"c2:ffebe1cd:0123456789abcdef:claude7:identity1:4498:6987f16",
		"c2:ffebe1cd:0123456789abcdef:claude7:4498:6987f16a",
		"c3:ffebe1cd:0123456789abcdef:claude7:identity1:4498:6987f16a",
		"c1:ffebe1cd:0123456789abcdef:claude7:identity1:4498:6987f16a",
		"c2:ffebe1cd:0123456789abcdef:claude7:identity1:4498:6987f16a:x",
	} {
		if q, e := ParseCursor(bad); e == nil {
			t.Fatal("malformed cursor accepted:", bad, q)
		}
		var q Cursor
		if e := json.Unmarshal([]byte(`"`+bad+`"`), &q); e == nil {
			t.Fatal("malformed cursor decoded:", bad)
		}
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

// A read that says where it starts says so without a count of lines too.
func TestReadLine(t *testing.T) {
	v, err := Decode([]byte(`{"file_path":"/w/a.go","offset":40}`))
	if err != nil {
		t.Fatal(err)
	}
	if c := Tool("toolu_1", "Read", v); c.Line != 40 || c.Range != nil {
		t.Error(c.Line, c.Range)
	}
	for _, offset := range []string{"0", "-3"} {
		v, err := Decode([]byte(`{"file_path":"/w/a.go","offset":` + offset + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if c := Tool("toolu_1", "Read", v); c.Line != 0 {
			t.Error(offset, c.Line)
		}
	}
}

// A content's final newline ends its last line; it isn't a line more.
func TestFinalNewline(t *testing.T) {
	for _, tc := range []struct {
		name, input    string
		added, removed int
	}{
		{"Write", `{"file_path":"a","content":"one\ntwo\nthree\n"}`, 3, 0},
		{"Write", `{"file_path":"a","content":"one\n\n"}`, 2, 0},
		{"Edit", `{"file_path":"a","old_string":"one\n","new_string":"two\nthree\n"}`, 2, 1},
		{"Edit", `{"file_path":"a","old_string":"one","new_string":""}`, 0, 1},
	} {
		v, err := Decode([]byte(tc.input))
		if err != nil {
			t.Fatal(err)
		}
		f := Tool("toolu_1", tc.name, v).Diff.Files[0]
		if f.Added != tc.added || f.Removed != tc.removed || len(f.Hunks[0].Lines) != tc.added+tc.removed {
			t.Errorf("%s %s: +%d −%d %q", tc.name, tc.input, f.Added, f.Removed, f.Hunks[0].Lines)
		}
	}
}
