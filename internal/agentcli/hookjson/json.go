// Package hookjson edits hook configuration without re-encoding foreign hooks.
package hookjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var launcherPattern = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)

func ValidLauncher(path string) bool { return launcherPattern.MatchString(path) }

func Encode(value any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

type Field struct {
	Key   string
	Value json.RawMessage
}
type Object []Field

func ReadObject(data []byte) (Object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected JSON object")
	}
	var out Object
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
		out = append(out, Field{key, value})
	}
	if _, err = dec.Token(); err != nil || !json.Valid(data) {
		return nil, errors.New("invalid JSON object")
	}
	return out, nil
}

func (o Object) Get(key string) json.RawMessage {
	for _, f := range o {
		if f.Key == key {
			return f.Value
		}
	}
	return nil
}

func (o *Object) Set(key string, value json.RawMessage) {
	for i, f := range *o {
		if f.Key == key {
			if value == nil {
				*o = append((*o)[:i], (*o)[i+1:]...)
			} else {
				(*o)[i].Value = value
			}
			return
		}
	}
	if value != nil {
		*o = append(*o, Field{key, value})
	}
}

func (o Object) JSON() json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key := Encode(f.Key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(f.Value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func Array(entries []json.RawMessage) json.RawMessage {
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

// Equal compares the JSON values while ignoring layout and object key order.
func Equal(a, b []byte) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && bytes.Equal(Encode(left), Encode(right))
}

// Formatter keeps literal JSON values intact while indenting the enclosing document.
type Formatter struct {
	prefix       string
	replacements []string
}

func NewFormatter(original []byte, launcher string) *Formatter {
	prefix := "noclip-foreign-hook-"
	for bytes.Contains(original, []byte(prefix)) || strings.Contains(launcher, prefix) {
		prefix += "-"
	}
	return &Formatter{prefix: prefix}
}

func (f *Formatter) Preserve(raw json.RawMessage) json.RawMessage {
	token := strconv.Quote(f.prefix + strconv.Itoa(len(f.replacements)))
	f.replacements = append(f.replacements, token, string(raw))
	return json.RawMessage(token)
}

func (f *Formatter) Format(root Object) ([]byte, error) {
	var output bytes.Buffer
	if err := json.Indent(&output, root.JSON(), "", "  "); err != nil {
		return nil, err
	}
	output.WriteByte('\n')
	return []byte(strings.NewReplacer(f.replacements...).Replace(output.String())), nil
}
