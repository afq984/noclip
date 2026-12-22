package transcript

import (
	"encoding/json"
	"reflect"
	"strings"
)

func more(s, h string) *More { return &More{Bytes: len(s), Lines: Lines(s), Handle: h} }
func clipBytes(c *Clip, threshold, head int, h string) {
	if len(c.Text) > threshold {
		s := c.Text
		c.Text = Head(s, head)
		c.More = more(s, h)
	}
}
func clipChars(c *Clip, n int, h string) {
	s := c.Text
	c.Text = Chars(s, n)
	if c.Text != s {
		c.More = more(s, h)
	}
}
func lineHead(s string, n, bytes int) string {
	parts := strings.Split(s, "\n")
	if len(parts) > n {
		parts = parts[:n]
	}
	return Head(strings.Join(parts, "\n"), bytes)
}
func lineTail(s string, n, cap int) string {
	parts := strings.Split(s, "\n")
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	s = strings.Join(parts, "\n")
	if len(s) > cap {
		start := len(s) - cap
		for start < len(s) && s[start]&0xc0 == 0x80 {
			start++
		}
		s = s[start:]
	}
	return s
}

// Copy returns events that Trim can cut without changing the ones given. Texts
// are shared.
func Copy(events []Event) []Event {
	v := reflect.ValueOf(&events).Elem()
	copyValue(v)
	return events
}

func copyValue(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			p := reflect.New(v.Type().Elem())
			p.Elem().Set(v.Elem())
			copyValue(p.Elem())
			v.Set(p)
		}
	case reflect.Slice:
		if v.Len() > 0 {
			s := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(s, v)
			for i := range s.Len() {
				if s.Index(i).Kind() == reflect.String {
					break
				}
				copyValue(s.Index(i))
			}
			v.Set(s)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				copyValue(v.Field(i))
			}
		}
	}
}

// Trim is applied only after all mapping. The original row remains
// the sole source for fetch, so previews never mutate a previously emitted event.
func Trim(events []Event, key, gen string) {
	TrimWith(events, Handles(key, gen))
}

// Handles names the texts that previews cut, by their row's place.
func Handles(key, gen string) func(EventID, string) string {
	return func(id EventID, field string) string {
		return (Handle{Pos{KeyHash(key), gen, id.Off}, id.N, field}).String()
	}
}

// TrimWith is Trim for a caller whose handles say more.
func TrimWith(events []Event, handle func(EventID, string) string) {
	for i := range events {
		e := &events[i]
		h := func(field string) string { return handle(e.ID, field) }
		if e.User != nil {
			clipBytes(&e.User.Clip, 16<<10, 4<<10, h("text"))
		}
		if e.Text != nil {
			clipBytes(&e.Text.Clip, 16<<10, 16<<10, h("text"))
		}
		if e.Thinking != nil {
			clipChars(&e.Thinking.Clip, 280, h("text"))
		}
		if c := e.Call; c != nil {
			if c.Command != nil {
				clipBytes(c.Command, 2<<10, 2<<10, h("command"))
			}
			if c.Agent != nil && c.Agent.Prompt != nil {
				clipChars(c.Agent.Prompt, 280, h("prompt"))
			}
			trimDiff(c.Diff, h("diff"))
		}
		if r := e.Result; r != nil {
			s := r.Text
			if r.More != nil {
				r.More = more(s, h("text"))
				r.Text = ""
			} else if Lines(s) > 40 || len(s) > 4<<10 {
				r.Text = lineHead(s, 20, 2<<10)
				r.More = more(s, h("text"))
				r.More.Tail = lineTail(s, 20, 2<<10)
			}
			trimDiff(r.Diff, h("diff"))
		}
		if e.Task != nil {
			clipBytes(&e.Task.Clip, 1<<10, 1<<10, h("text"))
		}
		if e.Notice != nil {
			if e.Notice.Code == "summary" {
				clipChars(&e.Notice.Clip, 280, h("summary"))
			} else {
				clipBytes(&e.Notice.Clip, 1<<10, 1<<10, h("text"))
			}
		}
	}
}
func trimDiff(d *Diff, h string) {
	if d == nil {
		return
	}
	budget := 120
	for i := range d.Files {
		f := &d.Files[i]
		limit := budget
		if f.Op == "write" && limit > 40 {
			limit = 40
		}
		full, _ := json.Marshal(f)
		total := 0
		for _, hu := range f.Hunks {
			total += len(hu.Lines)
		}
		kept := 0
		hunks := []Hunk{}
		for _, hu := range f.Hunks {
			room := limit - kept
			if room <= 0 {
				break
			}
			if len(hu.Lines) > room {
				hu.Lines = hu.Lines[:room]
			}
			kept += len(hu.Lines)
			hunks = append(hunks, hu)
		}
		f.Hunks = hunks
		budget -= kept
		if total > kept {
			f.More = &More{Bytes: len(full), Lines: total, Handle: h}
		}
	}
}
func Field(e Event, name string) (string, *Diff, bool) {
	switch name {
	case "diff":
		if e.Call != nil {
			return "", e.Call.Diff, e.Call.Diff != nil
		}
		if e.Result != nil {
			return "", e.Result.Diff, e.Result.Diff != nil
		}
	case "command":
		if e.Call != nil && e.Call.Command != nil {
			return e.Call.Command.Text, nil, true
		}
	case "prompt":
		if e.Call != nil && e.Call.Agent != nil && e.Call.Agent.Prompt != nil {
			return e.Call.Agent.Prompt.Text, nil, true
		}
	case "summary":
		if e.Notice != nil && e.Notice.Code == "summary" {
			return e.Notice.Text, nil, true
		}
	case "text":
		if e.User != nil {
			return e.User.Text, nil, true
		}
		if e.Text != nil {
			return e.Text.Text, nil, true
		}
		if e.Thinking != nil {
			return e.Thinking.Text, nil, true
		}
		if e.Result != nil {
			return e.Result.Text, nil, true
		}
		if e.Task != nil {
			return e.Task.Text, nil, true
		}
		if e.Notice != nil {
			return e.Notice.Text, nil, true
		}
	}
	return "", nil, false
}
