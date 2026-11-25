package agentcli

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/afq984/noclip/internal/agentcli/hookjson"
)

func editAgyHooks(data []byte, launcher string, install bool) ([]byte, error) {
	raw := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if data == nil {
		if !install {
			return nil, nil
		}
		raw = []byte("{}")
	}
	root, err := hookjson.ReadObject(raw)
	if err != nil {
		return nil, err
	}
	var want []byte
	if install {
		type hook struct {
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		}
		want = hookjson.Encode(map[string][]hook{
			"SessionStart":  {{launcher + " hook agy SessionStart", 5}},
			"PreInvocation": {{launcher + " hook agy PreInvocation", 2}},
			"Stop":          {{launcher + " hook agy Stop", 10}},
		})
	}
	old := root.Get("noclip")
	if want == nil && old == nil || bytes.Equal(data, raw) && hookjson.Equal(old, want) {
		return data, nil
	}
	root.Set("noclip", want)
	if len(root) == 0 {
		return nil, nil
	}
	formatter := hookjson.NewFormatter(raw, launcher)
	for i, field := range root {
		if field.Key != "noclip" {
			root[i].Value = formatter.Preserve(field.Value)
		}
	}
	return formatter.Format(root)
}

type handler struct {
	Type        string   `json:"type"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	AsyncRewake bool     `json:"asyncRewake,omitempty"`
	Timeout     int      `json:"timeout"`
}

const claudeWakeTimeout = 2_000_000 // seconds

func wantedHandlers(launcher, event string, waiter bool) []json.RawMessage {
	timeout := 5
	switch event {
	case "Stop":
		timeout = 10
	case "PermissionRequest":
		timeout = 3600
	}
	sync := handler{Type: "command", Command: launcher, Args: []string{"hook", "claude", event}, Timeout: timeout}
	raw := hookjson.Encode(sync)
	wanted := []json.RawMessage{raw}
	if waiter && (event == "Stop" || event == "SessionStart") {
		wake := handler{Type: "command", Command: launcher, Args: []string{"hook", "claude", event, "--wake"}, AsyncRewake: true, Timeout: claudeWakeTimeout}
		raw = hookjson.Encode(wake)
		wanted = append(wanted, raw)
	}
	return wanted
}

func owned(raw json.RawMessage, launcher string) (bool, int) {
	var h handler
	if json.Unmarshal(raw, &h) != nil || h.Command != launcher || len(h.Args) == 0 || h.Args[0] != "hook" {
		return false, 0
	}
	if len(h.Args) == 4 && h.Args[3] == "--wake" {
		return true, 1
	}
	return true, 0
}

func editEvent(groups []json.RawMessage, launcher string, wanted []json.RawMessage) ([]json.RawMessage, bool, error) {
	var out []json.RawMessage
	seen := make([]bool, len(wanted))
	changed := false
	for _, raw := range groups {
		group, err := hookjson.ReadObject(raw)
		if err != nil {
			return nil, false, err
		}
		list := group.Get("hooks")
		if list == nil {
			out = append(out, raw)
			continue
		}
		var entries []json.RawMessage
		if err = json.Unmarshal(list, &entries); err != nil {
			return nil, false, err
		}
		var updated []json.RawMessage
		groupChanged := false
		for _, entry := range entries {
			ours, index := owned(entry, launcher)
			if !ours {
				updated = append(updated, entry)
				continue
			}
			if index < len(wanted) && !seen[index] {
				seen[index] = true
				if hookjson.Equal(entry, wanted[index]) {
					updated = append(updated, entry)
				} else {
					updated = append(updated, wanted[index])
					groupChanged = true
				}
			} else {
				groupChanged = true
			}
		}
		if !groupChanged {
			out = append(out, raw)
			continue
		}
		changed = true
		if len(updated) == 0 {
			continue
		}
		value := hookjson.Array(updated)
		group.Set("hooks", value)
		out = append(out, group.JSON())
	}
	var missing []json.RawMessage
	for i, raw := range wanted {
		if !seen[i] {
			missing = append(missing, raw)
		}
	}
	if len(missing) > 0 {
		raw := hookjson.Encode(struct {
			Hooks []json.RawMessage `json:"hooks"`
		}{missing})
		out = append(out, raw)
		changed = true
	}
	return out, changed, nil
}

func editSettings(data []byte, launcher string, install, rewake bool) ([]byte, error) {
	if data == nil {
		if !install {
			return nil, nil
		}
		data = []byte("{}")
	}
	root, err := hookjson.ReadObject(data)
	if err != nil {
		return nil, err
	}
	var hooks hookjson.Object
	if existing := root.Get("hooks"); existing != nil {
		hooks, err = hookjson.ReadObject(existing)
		if err != nil {
			return nil, fmt.Errorf("settings hooks: %w", err)
		}
	}
	events := []string{"SessionStart", "Stop", "PermissionRequest", "PostToolUse", "UserPromptSubmit"}
	if !install {
		events = nil
		for _, field := range hooks {
			events = append(events, field.Key)
		}
	}
	changed := false
	for _, event := range events {
		var groups []json.RawMessage
		if before := hooks.Get(event); before != nil {
			if err = json.Unmarshal(before, &groups); err != nil {
				return nil, fmt.Errorf("settings %s: %w", event, err)
			}
		}
		var wanted []json.RawMessage
		if install {
			wanted = wantedHandlers(launcher, event, rewake)
		}
		out, edit, err := editEvent(groups, launcher, wanted)
		if err != nil {
			return nil, fmt.Errorf("settings %s: %w", event, err)
		}
		if !edit {
			continue
		}
		changed = true
		var raw json.RawMessage
		if len(out) > 0 {
			raw = hookjson.Array(out)
		}
		hooks.Set(event, raw)
	}
	if !changed {
		return data, nil
	}
	return formatSettings(root, hooks, launcher, data)
}

// Indent the surrounding settings while retaining the literal bytes of each
// foreign handler, including its escapes and whitespace.
func formatSettings(root, hooks hookjson.Object, launcher string, original []byte) ([]byte, error) {
	formatter := hookjson.NewFormatter(original, launcher)
	for i, event := range hooks {
		var groups []json.RawMessage
		if json.Unmarshal(event.Value, &groups) != nil || len(groups) == 0 {
			continue
		}
		for j, raw := range groups {
			group, err := hookjson.ReadObject(raw)
			if err != nil {
				continue
			}
			var entries []json.RawMessage
			if json.Unmarshal(group.Get("hooks"), &entries) != nil || entries == nil {
				continue
			}
			for k, entry := range entries {
				if ours, _ := owned(entry, launcher); ours {
					continue
				}
				entries[k] = formatter.Preserve(entry)
			}
			group.Set("hooks", hookjson.Array(entries))
			groups[j] = group.JSON()
		}
		hooks[i].Value = hookjson.Array(groups)
	}
	var raw json.RawMessage
	if len(hooks) > 0 {
		raw = hooks.JSON()
	}
	root.Set("hooks", raw)
	return formatter.Format(root)
}
