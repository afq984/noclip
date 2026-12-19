package transcript

import (
	"strings"
	"testing"
)

func TestOrderedDecodeKeepsTextAndOrder(t *testing.T) {
	v, e := Decode([]byte(`{"type":"SECRET","content":"sk-` + strings.Repeat("a", 40) + `","answers":{"z":"SECRET","a":"ok"},"image":{"type":"image","source":{"data":"SECRET"}}}`))
	if e != nil {
		t.Fatal(e)
	}
	if v.Get("content").String() != "sk-"+strings.Repeat("a", 40) || v.Get("image", "source", "data").String() != "SECRET" {
		t.Fatal("text changed")
	}
	if v.Get("answers").Object[0].Key != "z" || v.Get("answers").Object[1].Key != "a" {
		t.Fatal("order")
	}
}
func TestBadRows(t *testing.T) {
	for _, b := range []string{`[]`, `null`, `{"x":1} {}`, `{"a":`} {
		if _, e := Decode([]byte(b)); e == nil {
			t.Fatal(b)
		}
	}
}
