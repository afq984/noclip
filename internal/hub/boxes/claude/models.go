package claude

import (
	"cmp"
	"encoding/json"
	"strings"
	"unicode"
)

// Model is an entry of the list that Claude Code offers. Claude Code may leave
// out all but Value, and add fields this doesn't have.
type Model struct {
	Value       string   `json:"value"`              // what to ask for it with
	Resolved    string   `json:"resolved,omitempty"` // the ID of the model it stands for now
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
	Usual       string   `json:"usual,omitempty"` // the effort that goes with it if none is picked, which only Codex tells
}

// Is says whether the entry stands for the model with this ID.
func (m Model) Is(id string) bool {
	return id != "" && (m.Resolved == id || m.Resolved == "" && m.Value == id)
}

// Applied is the ID of the model that Claude Code uses now, and the effort. What
// it doesn't say is empty.
type Applied struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

const (
	maxModels = 32 << 10 // the encoded list
	maxWord   = 128      // a model's or an effort's name in a request or on the command line
)

// Word says whether s can name a model or an effort to Claude Code.
func Word(s string) bool {
	return s != "" && len(s) <= maxWord && s[0] != '-' && !strings.ContainsFunc(s, unicode.IsControl)
}

func word(s string) string {
	if Word(s) {
		return s
	}
	return ""
}

// readModel is an entry of the list, or nil without a value to ask for it with.
func readModel(f fields) any {
	m := Model{Value: word(f.str("value")), Resolved: word(f.str("resolvedModel")), Description: clip(f.str("description"), 256)}
	if m.Value == "" {
		return nil
	}
	m.Name = clip(cmp.Or(f.str("displayName"), m.Value), 64)
	// "Big" is described as "Big 1.0 · For complex work", which has the whole name.
	if whole, rest, ok := strings.Cut(m.Description, " · "); ok && len(whole) <= 64 && strings.HasPrefix(whole, m.Name+" ") {
		m.Name, m.Description = whole, rest
	}
	for _, e := range f.strs("supportedEffortLevels") {
		if Word(e) {
			m.Efforts = append(m.Efforts, e)
		}
	}
	return m
}

func readApplied(raw json.RawMessage) Applied {
	var f fields
	json.Unmarshal(raw, &f)
	return Applied{word(f.str("model")), word(f.str("effort"))}
}

// ModelLine asks what Claude Code offers ("models") or what it uses ("settings"):
// the answer has a Model for each entry, or an Applied. Or how full the "context" is,
// in short, for which Claude Code doesn't ask the API to count. Or it has Claude Code
// use another "model", from its next step on, or "effort", from the next turn on.
func ModelLine(id, kind, to string) (Line, error) {
	switch {
	case kind == "models" && to == "":
		return control(id, object{"subtype": "list_models"})
	case kind == "settings" && to == "":
		return control(id, object{"subtype": "get_settings"})
	case kind == "context" && to == "":
		return control(id, object{"subtype": "get_context_usage", "detail": "summary"})
	case kind == "model" && Word(to):
		return control(id, object{"subtype": "set_model", "model": to})
	case kind == "effort" && Word(to):
		return control(id, object{"subtype": "apply_flag_settings", "settings": object{"effortLevel": to}})
	}
	return Line{}, errLine
}
