package transcript

import (
	"strings"
	"testing"
)

type mask struct{}

func (mask) Version() string { return "mask1" }
func (mask) Redact(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "SEC\n+RET", "***\n+***"), "SECRET", "******")
}
func TestOrderedDecodeRedaction(t *testing.T) {
	v, e := Decode([]byte(`{"type":"SECRET","content":"SECRET","answers":{"z":"SECRET","a":"ok"},"arguments":"{\"command\":\"SECRET\"}","image":{"type":"image","source":{"data":"SECRET","other":"SECRET"}},"source":{"data":"SECRET"},"unified_diff":"+SEC\n+RET"}`))
	if e != nil {
		t.Fatal(e)
	}
	Redact(v, mask{})
	if v.Get("type").String() != "SECRET" || v.Get("content").String() != "******" || v.Get("image", "source", "data").String() != "SECRET" || v.Get("image", "source", "other").String() != "******" || v.Get("source", "data").String() != "******" {
		t.Fatal("walk failed")
	}
	if v.Get("answers").Object[0].Key != "z" || strings.Contains(v.Get("arguments").String(), "SECRET") || strings.Contains(v.Get("unified_diff").String(), "SEC") {
		t.Fatal("order or redaction")
	}
}
func TestBadRows(t *testing.T) {
	for _, b := range []string{`[]`, `null`, `{"x":1} {}`, `{"a":`} {
		if _, e := Decode([]byte(b)); e == nil {
			t.Fatal(b)
		}
	}
}
