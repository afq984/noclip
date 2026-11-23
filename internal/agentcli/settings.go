package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func settingsJSON(value any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

type field struct {
	key   string
	value json.RawMessage
}
type object []field

func readObject(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected JSON object")
	}
	var out object
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return nil, errors.New("invalid or duplicate settings key")
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		out = append(out, field{key, value})
	}
	if _, err = dec.Token(); err != nil || !json.Valid(data) {
		return nil, errors.New("invalid JSON object")
	}
	return out, nil
}

func (o object) get(key string) json.RawMessage {
	for _, f := range o {
		if f.key == key {
			return f.value
		}
	}
	return nil
}

func (o *object) set(key string, value json.RawMessage) {
	for i, f := range *o {
		if f.key == key {
			if value == nil {
				*o = append((*o)[:i], (*o)[i+1:]...)
			} else {
				(*o)[i].value = value
			}
			return
		}
	}
	if value != nil {
		*o = append(*o, field{key, value})
	}
}

func (o object) json() json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key := settingsJSON(f.key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(f.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

type handler struct {
	Type        string   `json:"type"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	AsyncRewake bool     `json:"asyncRewake,omitempty"`
	Timeout     int      `json:"timeout"`
}

func wantedHandlers(launcher, event string, waiter bool) []json.RawMessage {
	timeout := 5
	switch event {
	case "Stop":
		timeout = 10
	case "PermissionRequest":
		timeout = 3600
	}
	sync := handler{Type: "command", Command: launcher, Args: []string{"hook", "claude", event}, Timeout: timeout}
	raw := settingsJSON(sync)
	wanted := []json.RawMessage{raw}
	if waiter && (event == "Stop" || event == "SessionStart") {
		wake := handler{Type: "command", Command: launcher, Args: []string{"hook", "claude", event, "--wake"}, AsyncRewake: true, Timeout: 86400}
		raw = settingsJSON(wake)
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
		group, err := readObject(raw)
		if err != nil {
			return nil, false, err
		}
		list := group.get("hooks")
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
				if jsonEqual(entry, wanted[index]) {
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
		value := rawArray(updated)
		group.set("hooks", value)
		out = append(out, group.json())
	}
	var missing []json.RawMessage
	for i, raw := range wanted {
		if !seen[i] {
			missing = append(missing, raw)
		}
	}
	if len(missing) > 0 {
		raw := settingsJSON(struct {
			Hooks []json.RawMessage `json:"hooks"`
		}{missing})
		out = append(out, raw)
		changed = true
	}
	return out, changed, nil
}

func jsonEqual(a, b []byte) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && bytes.Equal(settingsJSON(left), settingsJSON(right))
}

func editSettings(data []byte, launcher string, install, rewake bool) ([]byte, error) {
	if data == nil {
		if !install {
			return nil, nil
		}
		data = []byte("{}")
	}
	root, err := readObject(data)
	if err != nil {
		return nil, err
	}
	var hooks object
	if existing := root.get("hooks"); existing != nil {
		hooks, err = readObject(existing)
		if err != nil {
			return nil, fmt.Errorf("settings hooks: %w", err)
		}
	}
	events := []string{"SessionStart", "Stop", "PermissionRequest", "PostToolUse", "UserPromptSubmit"}
	if !install {
		events = nil
		for _, field := range hooks {
			events = append(events, field.key)
		}
	}
	changed := false
	for _, event := range events {
		var groups []json.RawMessage
		if before := hooks.get(event); before != nil {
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
			raw = rawArray(out)
		}
		hooks.set(event, raw)
	}
	if !changed {
		return data, nil
	}
	return formatSettings(root, hooks, launcher, data)
}

func rawArray(entries []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, entry := range entries {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(entry)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// Indent the surrounding settings while retaining the literal bytes of each
// foreign handler, including its escapes and whitespace.
func formatSettings(root, hooks object, launcher string, original []byte) ([]byte, error) {
	prefix := "noclip-foreign-handler-"
	for bytes.Contains(original, []byte(prefix)) || strings.Contains(launcher, prefix) {
		prefix += "-"
	}
	var replacements []string
	for i, event := range hooks {
		var groups []json.RawMessage
		if json.Unmarshal(event.value, &groups) != nil || len(groups) == 0 {
			continue
		}
		for j, raw := range groups {
			group, err := readObject(raw)
			if err != nil {
				continue
			}
			var entries []json.RawMessage
			if json.Unmarshal(group.get("hooks"), &entries) != nil || entries == nil {
				continue
			}
			for k, entry := range entries {
				if ours, _ := owned(entry, launcher); ours {
					continue
				}
				token := strconv.Quote(prefix + strconv.Itoa(len(replacements)))
				replacements = append(replacements, token, string(entry))
				entries[k] = json.RawMessage(token)
			}
			group.set("hooks", rawArray(entries))
			groups[j] = group.json()
		}
		hooks[i].value = rawArray(groups)
	}
	var raw json.RawMessage
	if len(hooks) > 0 {
		raw = hooks.json()
	}
	root.set("hooks", raw)
	var output bytes.Buffer
	if err := json.Indent(&output, root.json(), "", "  "); err != nil {
		return nil, err
	}
	output.WriteByte('\n')
	return []byte(strings.NewReplacer(replacements...).Replace(output.String())), nil
}
