package transport

import (
	"bytes"
	"strings"
	"testing"
)

func TestStderrBounds(t *testing.T) {
	var dst bytes.Buffer
	w := &stderrWriter{dst: &dst}
	text := strings.Repeat("x", 10000) + "\n"
	for i := 0; i < 30; i++ {
		if n, e := w.Write([]byte(text)); e != nil || n != len(text) {
			t.Fatal(n, e)
		}
	}
	if dst.Len() != 20*513 || strings.Count(dst.String(), "\n") != 20 {
		t.Fatal(dst.Len())
	}
}
