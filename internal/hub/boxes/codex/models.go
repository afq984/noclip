package codex

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// uses is what a thread uses, as far as Codex says it. Where that is the model's default, it names no effort.
func uses(model, effort any) json.RawMessage {
	said := object{}
	for name, v := range map[string]any{"model": model, "effort": effort} {
		if s, _ := v.(string); adapter.Word(s) {
			said[name] = s
		}
	}
	return payload(said)
}

// ModelsLine asks which models Codex offers.
func ModelsLine(id string) (adapter.Line, error) { return request(id, "model/list", object{}) }

// models are what Codex offers in its answer to model/list. It may be more than the
// account can use: Codex doesn't say which.
func models(result json.RawMessage) (list []adapter.Model) {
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
		if d.Hidden || !adapter.Word(d.Model) || d.Model == "default" || len(list) == adapter.MaxModels {
			continue
		}
		m := adapter.Model{Value: d.Model, Name: head(cmp.Or(d.DisplayName, d.Model), 64), Description: head(d.Description, 256)}
		for _, e := range d.SupportedReasoningEfforts {
			if adapter.Word(e.ReasoningEffort) && len(m.Efforts) < 16 {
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
