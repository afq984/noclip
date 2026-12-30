package state_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/state"
)

func TestQuestionDetail(t *testing.T) {
	parts := []agentwire.Question{{Question: "Choose", Options: []agentwire.QuestionOption{{Label: "one", Preview: "line one\nline two"}}}}
	d := state.DetailOf("q", parts)
	if d.Dialog != "q" || d.Truncated != nil || d.Questions[0].Options[0].Preview != parts[0].Options[0].Preview {
		t.Fatal(d)
	}
	long := strings.Repeat("界", 30000)
	parts[0].Options[0].Preview = long
	d = state.DetailOf("q", parts)
	b, err := json.Marshal(d)
	if err != nil || len(b) > 64<<10-256 || d.Truncated == nil || d.Truncated.ShownBytes >= d.Truncated.Bytes || len(d.Questions) != 1 {
		t.Fatal(len(b), err, d.Truncated)
	}
	got := d.Questions[0].Options[0].Preview
	if got == "" || !strings.HasPrefix(long, got) || parts[0].Options[0].Preview != long {
		t.Fatal("preview was split or changed in place")
	}
}
