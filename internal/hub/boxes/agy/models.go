package agy

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
)

// ValidModel reports whether model and effort can be encoded for session/set_model.
func ValidModel(model, effort string) bool {
	if model == "" {
		return false
	}
	if effort != "" {
		model += "-" + effort
	}
	return adapter.Word(model)
}

// ModelLine has a session use a model from its next turn on, also while one runs. Only a prompt
// written after the answer is sure to have it: of 30 written along with this line, 12 went to the
// model before (measured with 1.6.4). It changes none of the user's settings, and lasts as long as
// the process: a resumed session has the user's default again.
func ModelLine(id, session, model, effort string) (adapter.Line, error) {
	if !uuid.MatchString(session) || !ValidModel(model, effort) {
		return adapter.Line{}, ErrInput
	}
	if effort != "" {
		model += "-" + effort
	}
	return request(id, "session/set_model", object{"sessionId": session, "modelId": model})
}

// models are what the answer that opens a session says it offers, and which one it uses. The list
// has a model once for each of its efforts, as "big-1-low" and "big-1-high". The names without an
// effort are among the options of the session. Of a model's efforts, Antigravity lists first the
// one that it takes itself where the one in use isn't among them.
func models(result json.RawMessage) (list []adapter.Model, uses object) {
	var said struct {
		Models struct {
			AvailableModels []struct{ ModelID, Name string }
			CurrentModelID  string
		}
		ConfigOptions []struct {
			ID      string
			Options []struct{ Value, Name string }
		}
	}
	uses = object{}
	if json.Unmarshal(result, &said) != nil {
		return nil, uses
	}
	names := map[string]string{}
	for _, o := range said.ConfigOptions {
		for _, v := range o.Options {
			if o.ID == "model" {
				names[v.Value] = v.Name
			}
		}
	}
	split := func(id string) (model, effort string) {
		if _, whole := names[id]; !whole {
			if i := strings.LastIndexByte(id, '-'); i > 0 {
				if _, ok := names[id[:i]]; ok {
					return id[:i], id[i+1:]
				}
			}
		}
		return id, ""
	}
	for _, m := range said.Models.AvailableModels {
		value, effort := split(m.ModelID)
		// "default" is how the hub says that no model was picked.
		if !adapter.Word(m.ModelID) || value == "default" {
			continue
		}
		at := slices.IndexFunc(list, func(had adapter.Model) bool { return had.Value == value })
		if at < 0 {
			if len(list) == adapter.MaxModels {
				continue
			}
			at = len(list)
			list = append(list, adapter.Model{Value: value, Name: transcript.Head(cmp.Or(names[value], m.Name, value), 64)})
		}
		if had := &list[at]; effort != "" && len(had.Efforts) < 16 && !slices.Contains(had.Efforts, effort) {
			had.Efforts = append(had.Efforts, effort)
			had.Usual = cmp.Or(had.Usual, effort)
		}
	}
	if adapter.Word(said.Models.CurrentModelID) {
		model, effort := split(said.Models.CurrentModelID)
		uses["model"] = model
		if effort != "" {
			uses["effort"] = effort
		}
	}
	return list, uses
}
