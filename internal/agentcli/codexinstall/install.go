// Package codexinstall edits Codex hooks and their trust settings.
package codexinstall

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/afq984/noclip/internal/agentcli/hookjson"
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
	formatter := hookjson.NewFormatter(data, launcher)
	var root, hooks hookjson.Object
	var err error
	if data != nil {
		root, err = hookjson.ReadObject(data)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if raw := root.Get("hooks"); raw != nil {
		hooks, err = hookjson.ReadObject(raw)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("hooks: %w", err)
		}
	}
	changes := make(map[string]bool)
	var oldKeys []string
	var records []trust
	updated := false
	for _, e := range events {
		var groups []json.RawMessage
		if raw := hooks.Get(e.name); raw != nil {
			if err := json.Unmarshal(raw, &groups); err != nil {
				return nil, nil, nil, err
			}
		}
		command := launcher + " hook codex " + e.name
		want := map[string]any{"type": "command", "command": command, "timeout": e.timeout}
		wantBytes := json.RawMessage(hookjson.Encode(want))
		var kept []json.RawMessage
		found, changed := false, false
		for i, raw := range groups {
			group, err := hookjson.ReadObject(raw)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("%s group: %w", e.name, err)
			}
			var handlers []json.RawMessage
			if list := group.Get("hooks"); list != nil {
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
					keep = append(keep, formatter.Preserve(entry))
					continue
				}
				oldKeys = append(oldKeys, fmt.Sprintf("%s:%s:%d:%d", path, e.key, i, j))
				// A no-matcher group gives coverage for the entire event.
				if install && !found && group.Get("matcher") == nil {
					found = true
					records = append(records, trust{fmt.Sprintf("%s:%s:%d:%d", path, e.key, len(kept), len(keep)), trustHash(e, command)})
					keep = append(keep, wantBytes)
					groupChanged = groupChanged || !hookjson.Equal(entry, wantBytes)
				} else {
					groupChanged = true
				}
			}
			if !groupChanged {
				kept = append(kept, formatter.Preserve(raw))
			} else if len(keep) > 0 {
				group.Set("hooks", hookjson.Array(keep))
				kept = append(kept, group.JSON())
			}
			changed = changed || groupChanged
		}
		if install && !found {
			records = append(records, trust{fmt.Sprintf("%s:%s:%d:0", path, e.key, len(kept)), trustHash(e, command)})
			group := hookjson.Encode(map[string][]json.RawMessage{"hooks": {wantBytes}})
			kept = append(kept, group)
			changed = true
		}
		if changed {
			updated = true
			changes[e.name] = true
			var next json.RawMessage
			if len(kept) > 0 {
				next = hookjson.Array(kept)
			}
			hooks.Set(e.name, next)
		}
	}
	if !updated {
		return data, oldKeys, records, nil
	}
	for i := range hooks {
		if !changes[hooks[i].Key] {
			hooks[i].Value = formatter.Preserve(hooks[i].Value)
		}
	}
	var newHooks json.RawMessage
	if len(hooks) != 0 {
		newHooks = hooks.JSON()
	}
	root.Set("hooks", newHooks)
	out, err := formatter.Format(root)
	return out, oldKeys, records, err
}
