// Package codexinstall edits Codex hooks and their trust settings.
package codexinstall

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
)

var launcherPattern = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)

func ValidLauncher(path string) bool { return launcherPattern.MatchString(path) }

type ownership struct {
	Installed     bool              `json:"installed,omitempty"`
	Trust         map[string]string `json:"trust,omitempty"`
	Hooks         string            `json:"hooks,omitempty"`
	FeaturesAdded bool              `json:"featuresAdded,omitempty"`
	RestoreDaemon *string           `json:"restoreDaemon,omitempty"`
}

type event struct {
	name, key string
	timeout   int
}

var events = []event{
	{"SessionStart", "session_start", 5}, {"Stop", "stop", 10},
	{"PermissionRequest", "permission_request", 3600}, {"PostToolUse", "post_tool_use", 5},
	{"UserPromptSubmit", "user_prompt_submit", 5},
}

type trust struct{ key, hash string }

func trustHash(e event, command string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"event_name": e.key,
		"hooks": []any{map[string]any{
			"async": false, "command": command, "timeout": e.timeout, "type": "command",
		}},
	})
	return fmt.Sprintf("sha256:%x", sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte{'\n'})))
}

// Edit plans both files before the caller applies any changes.
func Edit(hooks, config []byte, path, launcher string, install bool, saved json.RawMessage) ([]byte, []byte, json.RawMessage, error) {
	var own ownership
	if len(saved) > 0 {
		var savedState struct {
			*ownership
			Embedded bool   `json:"embedded"`
			Daemon   string `json:"daemon"`
		}
		savedState.ownership = &own
		if err := json.Unmarshal(saved, &savedState); err != nil {
			return nil, nil, nil, err
		}
		if savedState.Embedded && own.RestoreDaemon == nil {
			own.RestoreDaemon = &savedState.Daemon
		}
	}
	newHooks, oldKeys, records, err := editHooks(hooks, path, launcher, install)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("hooks.json: %w", err)
	}
	newConfig, next, err := editConfig(config, own, oldKeys, records, install)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("config.toml: %w", err)
	}
	if !install {
		return newHooks, newConfig, nil, nil
	}
	state, err := json.Marshal(next)
	return newHooks, newConfig, state, err
}

func editHooks(data []byte, path, launcher string, install bool) ([]byte, []string, []trust, error) {
	root := map[string]json.RawMessage{}
	if data != nil {
		if err := json.Unmarshal(data, &root); err != nil || root == nil {
			return nil, nil, nil, fmt.Errorf("expected a JSON object")
		}
	}
	hooks := map[string]json.RawMessage{}
	if raw := root["hooks"]; raw != nil {
		if err := json.Unmarshal(raw, &hooks); err != nil || hooks == nil {
			return nil, nil, nil, fmt.Errorf("hooks must be an object")
		}
	}
	var oldKeys []string
	var records []trust
	updated := false
	for _, e := range events {
		var groups []json.RawMessage
		if raw := hooks[e.name]; raw != nil {
			if err := json.Unmarshal(raw, &groups); err != nil {
				return nil, nil, nil, err
			}
		}
		command := launcher + " hook codex " + e.name
		want := map[string]any{"type": "command", "command": command, "timeout": e.timeout}
		wantBytes, _ := json.Marshal(want)
		var kept []json.RawMessage
		found, changed := false, false
		for i, raw := range groups {
			var group map[string]json.RawMessage
			if err := json.Unmarshal(raw, &group); err != nil || group == nil {
				return nil, nil, nil, fmt.Errorf("%s group must be an object", e.name)
			}
			var handlers []json.RawMessage
			if list := group["hooks"]; list != nil {
				if err := json.Unmarshal(list, &handlers); err != nil {
					return nil, nil, nil, err
				}
			}
			var keep []json.RawMessage
			groupChanged := false
			for j, entry := range handlers {
				var h struct{ Command string }
				if err := json.Unmarshal(entry, &h); err != nil {
					return nil, nil, nil, err
				}
				if h.Command != command {
					keep = append(keep, entry)
					continue
				}
				oldKeys = append(oldKeys, fmt.Sprintf("%s:%s:%d:%d", path, e.key, i, j))
				// A no-matcher group gives coverage for the entire event.
				if install && !found && group["matcher"] == nil {
					found = true
					records = append(records, trust{fmt.Sprintf("%s:%s:%d:%d", path, e.key, len(kept), len(keep)), trustHash(e, command)})
					keep = append(keep, wantBytes)
					var compact bytes.Buffer
					_ = json.Compact(&compact, entry)
					groupChanged = groupChanged || !bytes.Equal(compact.Bytes(), wantBytes)
				} else {
					groupChanged = true
				}
			}
			if !groupChanged {
				kept = append(kept, raw)
			} else if len(keep) > 0 {
				group["hooks"], _ = json.Marshal(keep)
				next, _ := json.Marshal(group)
				kept = append(kept, next)
			}
			changed = changed || groupChanged
		}
		if install && !found {
			records = append(records, trust{fmt.Sprintf("%s:%s:%d:0", path, e.key, len(kept)), trustHash(e, command)})
			group, _ := json.Marshal(map[string][]json.RawMessage{"hooks": {wantBytes}})
			kept = append(kept, group)
			changed = true
		}
		if changed {
			updated = true
			if len(kept) == 0 {
				delete(hooks, e.name)
			} else {
				hooks[e.name], _ = json.Marshal(kept)
			}
		}
	}
	if !updated {
		return data, oldKeys, records, nil
	}
	if len(hooks) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"], _ = json.Marshal(hooks)
	}
	out, err := json.MarshalIndent(root, "", "  ")
	return append(out, '\n'), oldKeys, records, err
}
