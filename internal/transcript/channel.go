package transcript

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

type ChannelCall struct {
	Op    string `json:"op"`
	To    string `json:"to,omitempty"`
	Owner bool   `json:"owner"`
}

type ChannelMessage struct {
	Msg   string `json:"msg"`
	By    string `json:"by"`
	Owner bool   `json:"owner,omitempty"`
}

type ChannelResult struct {
	Msgs    []ChannelMessage `json:"msgs"`
	Refused string           `json:"refused,omitempty"`
}

func ParseChannelCall(command string) *ChannelCall {
	commands, ok := shellWords(command)
	if !ok {
		return nil
	}
	for _, argv := range commands {
		if len(argv) < 3 || argv[1] != "msg" || (path.Base(argv[0]) != "noclip" && path.Base(argv[0]) != "hub") {
			continue
		}
		switch argv[2] {
		case "send", "reply", "ask", "inbox", "show", "wait":
		default:
			continue
		}
		c := &ChannelCall{Op: argv[2], Owner: argv[2] == "ask"}
		for i, arg := range argv[3:] {
			if arg == "--" {
				break
			}
			switch {
			case arg == "--to" && i+4 < len(argv):
				c.To = Chars(argv[i+4], 100)
			case strings.HasPrefix(arg, "--to="):
				c.To = Chars(arg[5:], 100)
			}
		}
		c.Owner = c.Owner || c.To == "owner"
		return c
	}
	return nil
}

func shellWords(command string) ([][]string, bool) {
	var commands [][]string
	var words []string
	var word strings.Builder
	var quote byte
	var started bool
	flush := func() {
		if started {
			words = append(words, word.String())
			word.Reset()
			started = false
		}
	}
	split := func() {
		flush()
		if len(words) > 0 {
			commands = append(commands, words)
			words = nil
		}
	}
	for i := 0; i < len(command); i++ {
		b := command[i]
		switch {
		case quote != 0 && b == quote:
			quote = 0
		case b == '\\' && quote != '\'':
			i++
			if i == len(command) {
				return nil, false
			}
			if command[i] != '\n' {
				word.WriteByte(command[i])
				started = true
			}
		case quote != 0:
			word.WriteByte(b)
		case b == '\'' || b == '"':
			quote = b
			started = true
		case b == ' ' || b == '\t' || b == '\r':
			flush()
		case b == '#' && !started:
			commentEnd := strings.IndexByte(command[i:], '\n')
			if commentEnd < 0 {
				i = len(command)
			} else {
				i += commentEnd
			}
			split()
		case b == '|' || b == '&' || b == ';' || b == '\n':
			split()
		case b == '`' || b == '(' || b == ')':
			return nil, false
		default:
			word.WriteByte(b)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	split()
	return commands, true
}

var channelID = regexp.MustCompile(`^msg_[a-z2-7]{16}$`)
var channelRefusal = regexp.MustCompile(`^(chat_off|bad_request|bad_body|too_large|bad_attachment|too_many_files|not_an_agent|nested_agent|codex_daemon|sandbox_blocked|storage_full|rate_limited|question_closed|agent_gone|not_found|not_member|not_linked|other_machine|unknown_recipient|ambiguous_recipient|queue_full|timeout|hub_unreachable|cid_conflict|self|no_manager): `)

func ParseChannelResult(output string) *ChannelResult {
	result := &ChannelResult{Msgs: []ChannelMessage{}}
	add := func(id, by string, owner bool) {
		if len(result.Msgs) < 64 && channelID.MatchString(id) {
			result.Msgs = append(result.Msgs, ChannelMessage{id, by, owner})
		}
	}
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 4 && fields[0] == "sent" && fields[2] == "to" && strings.HasPrefix(line, "sent "+fields[1]+" to the owner in thread "):
			add(fields[1], "agent", true)
		case len(fields) >= 5 && (fields[0] == "asked" || fields[0] == "sent") && fields[2] == "in" && fields[3] == "thread":
			add(fields[1], "agent", fields[0] == "asked")
		case len(fields) >= 4 && fields[0] == "[noclip]" && fields[1] == "message":
			switch {
			case strings.HasPrefix(line, "[noclip] message "+fields[2]+" from the owner (paired device) · thread "):
				add(fields[2], "owner", true)
			case strings.HasPrefix(line, "[noclip] message "+fields[2]+" from agent ") || strings.HasPrefix(line, "[hub] message "):
				add(fields[2], "agent", false)
			}
		case strings.HasPrefix(line, "{"):
			type message struct {
				Msg, From, To string
				Owner         bool
			}
			var row struct {
				message
				Messages [64]message // No more are used, and a crafted list could be long.
				Err      *struct{ Code string }
			}
			if json.Unmarshal([]byte(line), &row) == nil {
				if row.Err != nil && channelRefusal.MatchString(row.Err.Code+": ") {
					result.Refused = row.Err.Code
				}
				for _, m := range append([]message{row.message}, row.Messages[:]...) {
					by := "agent"
					if m.From == "owner" {
						by = "owner"
					}
					idOwner := by == "owner" || m.To == "owner" || m.Owner
					add(m.Msg, by, idOwner)
				}
			}
		default:
			if match := channelRefusal.FindStringSubmatch(line); match != nil {
				result.Refused = match[1]
			}
		}
	}
	if len(result.Msgs) == 0 && result.Refused == "" {
		return nil
	}
	return result
}
