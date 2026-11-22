package coordapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for _, s := range []string{"e\u0301\r\nx \t\n", "é\nx", "e\u0341\nx"} {
		if got := Normalize(s); got != "é\nx" {
			t.Fatalf("%q", got)
		}
	}
	for _, s := range []string{"\u1100\u1161\u11a8", "각"} {
		if Normalize(s) != "각" {
			t.Fatal("Hangul")
		}
	}
	if Normalize("a\u0315\u0300") != "à\u0315" {
		t.Fatal("canonical ordering")
	}
}
func TestWire(t *testing.T) {
	v := CFrame{Terminal: "t", Lines: [][]Run{{{Text: "hello", Style: 0}}}, Styles: []Style{{}}}
	b, e := json.Marshal(v)
	if e != nil || !strings.Contains(string(b), `"lines":[[["hello",0]]]`) {
		t.Fatal(string(b), e)
	}
	var out CFrame
	if e = json.Unmarshal(b, &out); e != nil || out.Lines[0][0] != v.Lines[0][0] {
		t.Fatal(out, e)
	}
	b, _ = json.Marshal(SendParams{Terminal: "t", SendID: "s1", Op: "ask", Agent: "claude", Dialog: &DialogAim{BlockSeq: 7, Hash: "hash"}, Option: "2"})
	if string(b) != `{"terminal":"t","sendId":"s1","op":"ask","agent":"claude","dialog":{"blockSeq":7,"hash":"hash"},"option":"2"}` {
		t.Fatal(string(b))
	}
}
