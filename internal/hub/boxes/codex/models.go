package codex

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// model is an entry of Codex's list, in the hub's words.
type model struct {
	Value       string   `json:"value"` // what to ask for it with
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
	Usual       string   `json:"usual,omitempty"` // its default effort
}

const maxListed = 50 // of the most room that an entry can take, some 32 KiB

// word says whether s can name a model or an effort in a request.
func word(s string) bool {
	return s != "" && len(s) <= 128 && !strings.ContainsFunc(s, unicode.IsControl)
}

// uses is what a thread uses, as far as Codex says it. Where that is the model's default, it names no effort.
func uses(model, effort any) json.RawMessage {
	said := object{}
	for name, v := range map[string]any{"model": model, "effort": effort} {
		if s, _ := v.(string); word(s) {
			said[name] = s
		}
	}
	return payload(said)
}

// ModelsLine asks which models Codex offers.
func ModelsLine(id string) (adapter.Line, error) { return request(id, "model/list", object{}) }

// models are what Codex offers in its answer to model/list. It may be more than the
// account can use: Codex doesn't say which.
func models(result json.RawMessage) (list []model) {
	var said struct {
		Data []struct {
			Model, DisplayName, Description string
			Hidden                          bool
			SupportedReasoningEfforts       []struct{ ReasoningEffort string }
			DefaultReasoningEffort          string
		}
	}
	if json.Unmarshal(result, &said) != nil {
		return nil
	}
	for _, d := range said.Data {
		// "default" is how the hub says that no model was picked.
		if d.Hidden || !word(d.Model) || d.Model == "default" || len(list) == maxListed {
			continue
		}
		m := model{Value: d.Model, Name: head(cmp.Or(d.DisplayName, d.Model), 64), Description: head(d.Description, 256)}
		for _, e := range d.SupportedReasoningEfforts {
			if word(e.ReasoningEffort) && len(m.Efforts) < 16 {
				m.Efforts = append(m.Efforts, e.ReasoningEffort)
			}
		}
		if slices.Contains(m.Efforts, d.DefaultReasoningEffort) {
			m.Usual = d.DefaultReasoningEffort
		}
		list = append(list, m)
	}
	return list
}
