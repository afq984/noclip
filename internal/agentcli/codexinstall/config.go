package codexinstall

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

type span struct{ from, to int }

type statement struct {
	table   bool
	key     []string
	line    span
	value   span
	comment string
	text    string
}

func parseConfig(data []byte) ([]statement, []string, error) {
	if err := toml.Unmarshal(data, &map[string]any{}); err != nil {
		return nil, nil, err
	}
	var parser unstable.Parser
	parser.KeepComments = true
	parser.Reset(data)
	var statements []statement
	var table []string
	var overrides []string
	for parser.NextExpression() {
		node := parser.Expression()
		if node.Kind == unstable.Comment {
			continue
		}
		iter := node.Key()
		iter.Next()
		first := iter.Node().Raw.Offset
		key := []string{string(iter.Node().Data)}
		last := iter.Node().Raw
		for iter.Next() {
			key = append(key, string(iter.Node().Data))
			last = iter.Node().Raw
		}
		begin := bytes.LastIndexByte(data[:first], '\n') + 1
		end := int(last.Offset + last.Length)
		st := statement{table: node.Kind != unstable.KeyValue}
		if st.table {
			table = key
			st.key = key
		} else {
			st.key = append(slices.Clone(table), key...)
			value := node.Value()
			raw := value.Raw
			if value.Kind == unstable.Bool {
				raw = parser.Range(value.Data)
			}
			st.value = span{int(raw.Offset), int(raw.Offset + raw.Length)}
			st.text = string(value.Data)
			end = max(end, st.value.to)
			if len(table) == 0 && key[0] == "features" || len(st.key) >= 2 && slices.Equal(st.key[:2], []string{"features", "hooks"}) && len(key) > 1 {
				return nil, nil, fmt.Errorf("features must use a table with a plain hooks key")
			}
			if len(st.key) > 1 && st.key[len(st.key)-1] == "daemon_auto_start" {
				overrides = append(overrides, strings.Join(st.key, "."))
			}
		}
		lineEnd := bytes.IndexByte(data[end:], '\n')
		if lineEnd < 0 {
			lineEnd = len(data)
		} else {
			lineEnd += end + 1
		}
		st.line = span{begin, lineEnd}
		// Bool and string value ranges end before inline comments.
		commentStart := st.value.to
		if st.table {
			// The key range ends before the table's closing brackets.
			tail := bytes.TrimLeft(data[end:lineEnd], " \t]")
			commentStart = lineEnd - len(tail)
		}
		if commentStart > 0 {
			tail := bytes.TrimLeft(data[commentStart:lineEnd], " \t")
			if bytes.HasPrefix(tail, []byte("#")) {
				st.comment = string(tail)
			}
		}
		statements = append(statements, st)
	}
	return statements, overrides, parser.Error()
}

type replacement struct {
	span
	text string
}

func editConfig(data []byte, own ownership, oldKeys []string, records []trust, install, embedded bool) ([]byte, ownership, error) {
	stmts, _, err := parseConfig(data)
	if err != nil {
		return nil, own, err
	}
	next := own
	next.Trust = nil
	if len(records) > 0 {
		next.Trust = make(map[string]string, len(records))
	}
	var edits []replacement
	var features, hooks, daemon *statement
	var rootEnd int = len(data)
	var featureEntries int
	ownedTable := false
	pending := make(map[string]string, len(records))
	for _, record := range records {
		pending[record.key] = record.hash
		next.Trust[record.key] = record.hash
	}
	for i := range stmts {
		st := &stmts[i]
		if st.table {
			rootEnd = min(rootEnd, st.line.from)
			ownedTable = false
			if len(st.key) == 3 && slices.Equal(st.key[:2], []string{"hooks", "state"}) {
				key := st.key[2]
				ownedTable = slices.Contains(oldKeys, key) || pending[key] != ""
				if hash := own.Trust[key]; !ownedTable && hash != "" {
					// A foreign handler can take this index after an edit to
					// hooks.json. Remove only our previous trust record.
					ownedTable = tableHasHash(stmts[i+1:], hash)
				}
			}
			if slices.Equal(st.key, []string{"features"}) {
				features = st
			}
		}
		if ownedTable {
			edits = append(edits, replacement{st.line, st.comment})
			continue
		}
		if st.table {
			continue
		}
		switch {
		case slices.Equal(st.key, []string{"features", "hooks"}):
			hooks = st
		case slices.Equal(st.key, []string{"daemon_auto_start"}):
			daemon = st
		case st.key[0] == "features":
			featureEntries++
		}
	}

	set := func(st *statement, value string) {
		if st != nil {
			if value == "" {
				edits = append(edits, replacement{st.line, st.comment})
			} else if st.value.to > st.value.from {
				edits = append(edits, replacement{st.value, value})
			}
		}
	}
	original := func(st *statement) string {
		if st == nil {
			return ""
		}
		return string(data[st.value.from:st.value.to])
	}
	insert := func(at int, text string) {
		if at > 0 && data[at-1] != '\n' {
			text = "\n" + text
		}
		edits = append(edits, replacement{span{at, at}, text})
	}
	if install {
		if hooks != nil && hooks.value.to == hooks.value.from || daemon != nil && embedded && daemon.value.to == daemon.value.from {
			return nil, own, fmt.Errorf("managed settings must have scalar values")
		}
		if hooks != nil && !own.Installed {
			next.Hooks = original(hooks)
		}
		next.Installed = true
		if embedded && !own.Embedded {
			next.Embedded, next.Daemon = true, original(daemon)
		}
		if next.Embedded {
			if daemon == nil {
				insert(rootEnd, "daemon_auto_start = false\n")
			} else {
				set(daemon, "false")
			}
		}
		switch {
		case hooks != nil:
			set(hooks, "true")
		case features != nil:
			insert(features.line.to, "hooks = true\n")
		default:
			next.FeaturesAdded = true
			insert(len(data), "\n[features]\nhooks = true\n")
		}
		// Keep existing trust tables in place when their keys and hashes agree.
		edits = retainTrust(data, stmts, edits, pending)
		var trust strings.Builder
		for _, record := range records {
			if pending[record.key] != "" {
				fmt.Fprintf(&trust, "\n[hooks.state.%s]\ntrusted_hash = %q\n", strconv.Quote(record.key), record.hash)
			}
		}
		if trust.Len() != 0 {
			insert(len(data), trust.String())
		}
	} else if own.Installed {
		set(hooks, own.Hooks)
		if own.FeaturesAdded && own.Hooks == "" && features != nil && featureEntries == 0 {
			edits = append(edits, replacement{features.line, features.comment})
		}
		if own.Embedded {
			set(daemon, own.Daemon)
		}
	}
	slices.SortStableFunc(edits, func(a, b replacement) int {
		if a.from == b.from {
			return a.to - b.to
		}
		return a.from - b.from
	})
	var out bytes.Buffer
	prev := 0
	for _, edit := range edits {
		if edit.from < prev {
			return nil, own, fmt.Errorf("overlapping configuration edits")
		}
		out.Write(data[prev:edit.from])
		out.WriteString(edit.text)
		prev = edit.to
	}
	out.Write(data[prev:])
	result := out.Bytes()
	if err := toml.Unmarshal(result, &map[string]any{}); err != nil {
		return nil, own, err
	}
	return result, next, nil
}

func tableHasHash(stmts []statement, hash string) bool {
	for _, st := range stmts {
		if st.table {
			break
		}
		if len(st.key) == 4 && st.key[3] == "trusted_hash" {
			return st.text == hash
		}
	}
	return false
}

func retainTrust(data []byte, stmts []statement, edits []replacement, pending map[string]string) []replacement {
	for i := 0; i+1 < len(stmts); i++ {
		header, value := stmts[i], stmts[i+1]
		if !header.table || len(header.key) != 3 || !slices.Equal(header.key[:2], []string{"hooks", "state"}) {
			continue
		}
		key := header.key[2]
		if hash := pending[key]; hash == "" || value.table || len(value.key) != 4 || value.key[3] != "trusted_hash" ||
			string(data[value.value.from:value.value.to]) != strconv.Quote(hash) || i+2 < len(stmts) && !stmts[i+2].table {
			continue
		}
		edits = slices.DeleteFunc(edits, func(e replacement) bool { return e.span == header.line || e.span == value.line })
		delete(pending, key)
	}
	return edits
}

func Overrides(data []byte) []string {
	_, keys, _ := parseConfig(data)
	return keys
}
