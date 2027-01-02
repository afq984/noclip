package agy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func TestModels(t *testing.T) {
	const alone = `"configOptions":[{"id":"mode","options":[{"value":"vast-3-low","name":"Low"}]},{"id":"model","options":[{"value":"vast-3","name":"Vast 3"},{"value":"vast-3-mini","name":"Vast 3 Mini"}]}]`
	entry := func(id string) string { return fmt.Sprintf(`{"modelId":%q,"name":"Name of %s"}`, id, id) }
	many := make([]string, adapter.MaxModels+10)
	for i := range many {
		many[i] = entry(fmt.Sprint("m", i))
	}
	for _, tc := range []struct{ name, said, want, uses string }{
		{"each effort", `{"models":{"availableModels":[` + entry("vast-3-high") + `,` + entry("vast-3-low") + `,` + entry("vast-3-mini") + `,` + entry("vast-3-low") + `,` + entry("vast-3-mini-low") + `],"currentModelId":"vast-3-low"},` + alone + `}`,
			"[{vast-3  Vast 3  [high low] high} {vast-3-mini  Vast 3 Mini  [low] low}]", `{"effort":"low","model":"vast-3"}`},
		{"names without options", `{"models":{"availableModels":[` + entry("vast-3-high") + `,{"modelId":"own"}],"currentModelId":"own"}}`,
			"[{vast-3-high  Name of vast-3-high  [] } {own  own  [] }]", `{"model":"own"}`},
		{"one that isn't listed", `{"models":{"availableModels":[],"currentModelId":"gone-1"},` + alone + `}`, "[]", `{"model":"gone-1"}`},
		{"no name at all", `{"models":{"availableModels":[` + entry("") + `,` + entry("default") + `,` + entry(strings.Repeat("x", 200)) + `]}}`, "[]", `{}`},
		{"nothing", `{}`, "[]", `{}`},
		{"another shape", `{"models":{"availableModels":"many","currentModelId":"vast-3-low"}}`, "[]", `{}`},
	} {
		list, uses := models(json.RawMessage(tc.said))
		if got := fmt.Sprint(list); got != tc.want || string(payload(uses)) != tc.uses {
			t.Errorf("%s: %s, uses %s", tc.name, got, payload(uses))
		}
	}
	if list, _ := models(json.RawMessage(`{"models":{"availableModels":[` + strings.Join(many[:60], ",") + `]}}`)); len(list) != 60 {
		t.Errorf("60 models decoded as %d, want 60", len(list))
	}
	if list, _ := models(json.RawMessage(`{"models":{"availableModels":[` + strings.Join(many, ",") + `]}}`)); len(list) != adapter.MaxModels {
		t.Error("lists", len(list))
	}
}

func TestModelLine(t *testing.T) {
	l, err := ModelLine(id(1), session, "vast-3", "low")
	if want := `{"id":"session/set_model:` + id(1) + `","jsonrpc":"2.0","method":"session/set_model","params":{"modelId":"vast-3-low","sessionId":"` + session + `"}}` + "\n"; err != nil || string(l.Bytes) != want {
		t.Errorf("%s (%v)", l.Bytes, err)
	}
	if l, err := ModelLine(id(1), session, "plain", ""); err != nil || !strings.Contains(string(l.Bytes), `"modelId":"plain"`) {
		t.Errorf("without an effort: %s (%v)", l.Bytes, err)
	}
	for _, bad := range [][2]string{{"", "vast"}, {session, ""}, {session, "a\nb"}} {
		if _, err := ModelLine(id(1), bad[0], bad[1], ""); err != ErrInput {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// Combined model-effort length is bounded at 128 bytes.
	if !ValidModel(strings.Repeat("m", 123), "high") {
		t.Error("128-byte combined model-effort rejected")
	}
	if ValidModel(strings.Repeat("m", 124), "high") || ValidModel("", "high") {
		t.Error("invalid combined model-effort accepted")
	}
	if _, err := ModelLine(id(1), session, strings.Repeat("m", 124), "high"); err != ErrInput {
		t.Errorf("129-byte combined model-effort: %v", err)
	}
	if _, err := ModelLine(id(1), session, "", "high"); err != ErrInput {
		t.Errorf("empty model with effort: %v", err)
	}
}
