package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
)

type terminal struct {
	in       io.Reader
	out, err io.Writer
	json     bool
	launcher string
}

func Handles(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "whoami", "msg", "hook":
		return true
	}
	return false
}

func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	t := terminal{in: in, out: out, err: stderr, launcher: agentwire.Launcher()}
	if args[0] == "hook" {
		return t.hook(ctx, args[1:])
	}
	if args[0] == "whoami" {
		t.json = len(args) == 2 && args[1] == "--json"
		if len(args) > 1 && !t.json {
			return t.usage("whoami [--json]")
		}
		var identity agentwire.Identity
		err := retry(ctx, false, func(ctx context.Context) error {
			c, err := connectIdentity(ctx, &identity)
			if err == nil {
				c.close()
			}
			return err
		})
		if err != nil {
			return t.failure(err, "", "")
		}
		if t.json {
			return t.writeJSON(identity)
		}
		var text strings.Builder
		who := identity.Who
		fmt.Fprintf(&text, "%s (%s/%s) · %s\n", who.Label, who.M, who.Term, who.Kind)
		if identity.ManagedBy != nil {
			fmt.Fprintf(&text, "Managed by: %s\n", display(identity.ManagedBy.Label, identity.ManagedBy.Addr))
		}
		for _, agent := range identity.Manages {
			fmt.Fprintf(&text, "Manages: %s\n", display(agent.Label, agent.Addr))
		}
		return t.write(text.String())
	}
	if len(args) < 2 {
		return t.usage("msg send|reply|ask|wait|inbox|show")
	}
	opts, err := parse(args[2:], args[1])
	if err != nil {
		return t.usage(err.Error())
	}
	t.json = opts.json
	switch args[1] {
	case "send", "reply", "ask":
		return t.send(ctx, args[1], opts)
	case "inbox", "show", "wait":
		return t.pull(ctx, args[1], opts)
	}
	return t.usage("msg send|reply|ask|wait|inbox|show")
}

func connectIdentity(ctx context.Context, out *agentwire.Identity) (*client, error) {
	return connectHello(ctx, "cli", time.Second, out)
}

type options struct {
	to, thread, reply, cid, from string
	wait, json                   bool
	timeout                      time.Duration
	timeoutArg                   string
	args                         []string
	files                        []string
	options                      []agentwire.ChatOption
	multi                        bool
	question                     string
}

func parse(args []string, command string) (options, error) {
	o := options{timeout: 110 * time.Second}
	flags := map[string]*string{}
	switch command {
	case "send":
		flags = map[string]*string{"--to": &o.to, "--thread": &o.thread, "--reply-to": &o.reply, "--cid": &o.cid}
	case "reply", "ask":
	case "wait":
		flags = map[string]*string{"--thread": &o.thread, "--from": &o.from, "--question": &o.question}
	case "inbox", "show":
	default:
		return o, errors.New("unknown msg command")
	}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			o.args = append(o.args, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			o.args = append(o.args, arg)
			continue
		}
		name, val, inline := strings.Cut(arg, "=")
		repeated := name == "--attach" || name == "--option" || name == "--hint"
		if seen[name] && !repeated {
			return o, fmt.Errorf("duplicate option %s", name)
		}
		seen[name] = true
		if name == "--json" || name == "--wait" && (command == "send" || command == "reply" || command == "ask") || name == "--multi" && command == "ask" {
			if inline {
				return o, fmt.Errorf("invalid option %s", arg)
			}
			if name == "--json" {
				o.json = true
			} else if name == "--multi" {
				o.multi = true
			} else {
				o.wait = true
			}
			continue
		}
		dest := flags[name]
		duration := name == "--timeout" && (command == "send" || command == "reply" || command == "wait" || command == "ask")
		attachment := name == "--attach" && (command == "send" || command == "reply")
		option := command == "ask" && (name == "--option" || name == "--hint")
		if dest == nil && !duration && !attachment && !option {
			return o, fmt.Errorf("unknown option %s", name)
		}
		if !inline {
			i++
			if i == len(args) {
				return o, fmt.Errorf("missing value for %s", name)
			}
			val = args[i]
		}
		if duration {
			d, err := time.ParseDuration(val)
			if err != nil || d < time.Millisecond || d > 540*time.Second {
				return o, errors.New("timeout must be between 1ms and 540s")
			}
			o.timeout, o.timeoutArg = d, val
		} else if val == "" {
			return o, fmt.Errorf("missing value for %s", name)
		} else {
			switch {
			case attachment:
				o.files = append(o.files, val)
			case option && name == "--option":
				o.options = append(o.options, agentwire.ChatOption{Label: val})
			case option:
				if len(o.options) == 0 || o.options[len(o.options)-1].Hint != "" {
					return o, errors.New("--hint needs an option")
				}
				o.options[len(o.options)-1].Hint = val
			default:
				*dest = val
			}
		}
	}
	return o, nil
}

func (t terminal) send(ctx context.Context, command string, o options) int {
	if command == "reply" {
		if len(o.args) != 2 {
			return t.usage("msg reply MSG [--wait] [--timeout D] TEXT")
		}
		o.reply = o.args[0]
		o.args = o.args[1:]
	} else if command == "ask" {
		if len(o.args) != 1 {
			return t.usage("msg ask [--option LABEL [--hint TEXT]] [--multi] [--wait] QUESTION")
		}
		o.to = "owner"
	} else if len(o.args) != 1 || o.to == "" && o.thread == "" || o.thread != "" && o.reply != "" {
		return t.usage("msg send --to ADDR [--thread T | --reply-to M] [--wait] [--timeout D] [--cid C] TEXT")
	}
	body := o.args[0]
	if body == "-" {
		b, err := io.ReadAll(io.LimitReader(t.in, agentwire.MaxBody+1))
		if err != nil {
			return t.failure(err, "", "")
		}
		body = string(b)
	}
	if len(body) > agentwire.MaxBody {
		return t.failure(agentwire.Refuse("too_large"), "", "")
	}
	if !utf8.ValidString(body) {
		return t.failure(agentwire.Refuse("bad_body"), "", "")
	}
	if o.cid == "" {
		o.cid = hub.ID("", 16)
	}
	if len(o.cid) < 16 || len(o.cid) > 64 {
		return t.usage("cid must contain 16 to 64 bytes")
	}
	req := agentwire.Send{CID: o.cid, To: o.to, Thread: o.thread, ReplyTo: o.reply, Body: body, AwaitsReply: o.wait}
	op := "send"
	if command == "ask" {
		op = "ask"
		req.Question = &agentwire.ChatQuestion{Options: o.options, Multi: o.multi}
	}
	files, err := uploadFiles(ctx, o.files)
	if err != nil {
		return t.failure(err, o.thread, "")
	}
	req.Attachments = files
	var sent agentwire.Sent
	if err := call(ctx, false, op, req, &sent); err != nil {
		hint := o.cid
		if command == "reply" {
			hint = ""
		}
		return t.failure(err, o.thread, hint)
	}
	if !o.wait && t.json {
		return t.writeJSON(sent)
	}
	if t.json && command == "ask" {
		if code := t.writeJSON(sent); code != 0 {
			return code
		}
	}
	if !t.json {
		verb, target := "sent", ""
		if command == "ask" {
			verb = "asked"
		} else if sent.Owner {
			target = " to the owner"
		}
		if code := t.write(fmt.Sprintf("%s %s%s in thread %s\n", verb, sent.Msg, target, sent.Thread)); code != 0 {
			return code
		}
	}
	if !o.wait {
		return 0
	}
	o.thread, o.from = sent.Thread, sent.To
	if sent.Owner && o.wait {
		o.question = sent.Msg
	}
	o.args = nil
	return t.pull(ctx, "wait", o)
}

func (t terminal) pull(ctx context.Context, op string, o options) int {
	var params any
	switch op {
	case "inbox":
		params = map[string]int{"budget": agentwire.InboxBudget}
	case "show":
		if len(o.args) != 1 {
			return t.usage("msg show MSG [--json]")
		}
		params = map[string]string{"msg": o.args[0]}
		o.args = nil
	}
	if len(o.args) != 0 {
		return t.usage("unexpected argument")
	}
	var response agentwire.Pull
	var err error
	if op == "wait" {
		deadline := time.Now().Add(o.timeout)
		waitCtx, cancel := context.WithDeadline(ctx, deadline.Add(2*time.Second))
		defer cancel()
		err = retry(waitCtx, true, func(ctx context.Context) error {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return agentwire.Refuse("hub_unreachable")
			}
			hello, stopHello := context.WithDeadline(ctx, minDeadline(deadline, time.Now().Add(2*time.Second)))
			c, err := connectAs(hello, agentwire.Hello{Client: "cli", Version: 2}, time.Second, nil)
			var refusal *agentwire.Refusal
			if errors.As(err, &refusal) && refusal.Code == "bad_request" {
				c, err = connect(hello, "cli", time.Second)
			}
			if err == nil {
				err = c.park(ctx)
			}
			stopHello()
			if c != nil {
				defer c.close()
			}
			if err != nil {
				return err
			}
			if time.Until(deadline) <= 0 {
				return agentwire.Refuse("hub_unreachable")
			}
			err = c.call(op, agentwire.Wait{Thread: o.thread, From: o.from, TimeoutMS: max(1, time.Until(deadline).Milliseconds()), Question: o.question}, &response)
			if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return agentwire.Refuse("timeout")
			}
			return err
		})
	} else {
		err = call(ctx, false, op, params, &response)
	}
	if err != nil {
		return t.failure(err, o.thread, "")
	}
	if response.Interrupted != nil {
		if response.WaitFrom != "" {
			o.from = response.WaitFrom
		}
		return t.interrupted(o, response.Interrupted)
	}
	var result int
	if t.json {
		if response.More == nil {
			response.More = []agentwire.More{}
		}
		result = t.writeJSON(struct {
			Messages []agentwire.Msg       `json:"messages"`
			More     []agentwire.More      `json:"more"`
			Answer   *agentwire.ChatAnswer `json:"answer,omitempty"`
		}{response.Msgs, response.More, firstAnswer(response.Msgs)})
	} else {
		result = t.write(t.frames(response))
	}
	if result != 0 || response.Claim == "" {
		return result
	}
	if err = call(ctx, false, "ack", map[string]string{"claim": response.Claim}, nil); err != nil {
		return t.failure(err, o.thread, "")
	}
	return 0
}

func (t terminal) interrupted(o options, interruption *agentwire.Interrupted) int {
	cmd := commandWord(t.launcher) + " msg wait"
	for _, flag := range []struct{ key, value string }{
		{"--thread", o.thread}, {"--from", o.from}, {"--timeout", o.timeoutArg}, {"--question", o.question},
	} {
		if flag.value != "" {
			cmd += " " + flag.key + " " + commandWord(flag.value)
		}
	}
	interruption.Resume = cmd
	var result int
	if t.json {
		result = t.writeJSON(struct {
			Interrupted *agentwire.Interrupted `json:"interrupted"`
		}{interruption})
	} else {
		msgs := interruption.Msgs
		var senders []string
		seen := make(map[string]bool)
		for _, msg := range msgs {
			if seen[msg.From] {
				continue
			}
			seen[msg.From] = true
			if len(senders) == 3 {
				continue
			}
			sender := "from the owner"
			if msg.From != "owner" {
				sender = agentwire.SenderHeader(msg.FromLabel, msg.From) + " in thread " + msg.Thread
			}
			senders = append(senders, sender)
		}
		if others := len(seen) - len(senders); others > 0 {
			senders = append(senders, fmt.Sprintf("and %d others", others))
		}
		noun := "messages"
		if len(msgs) == 1 {
			noun = "message"
		}
		result = t.write(fmt.Sprintf("[noclip] wait ended early: %d other unread %s, %s. Nothing was read.\n[noclip] read them with: %s msg inbox\n[noclip] then resume with: %s\n",
			len(msgs), noun, strings.Join(senders, "; "), commandWord(t.launcher), cmd))
	}
	if result != 0 {
		return result
	}
	return 5
}

func commandWord(value string) string {
	if strings.ContainsFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+", r))
	}) {
		return ShellQuote(value)
	}
	return value
}

func display(label, addr string) string { return label + " (" + agentwire.Address(addr) + ")" }

func (t terminal) frames(response agentwire.Pull) string {
	var out strings.Builder
	for _, m := range response.Msgs {
		if m.AutoReply {
			fmt.Fprintf(&out, "[noclip] auto-reply %s (ended its turn without replying)\n", agentwire.SenderHeader(m.FromLabel, m.From))
		}
		fmt.Fprintf(&out, "[noclip] message %s %s · thread %s · %s\n", m.Msg, agentwire.SenderHeader(m.FromLabel, m.From), m.Thread, time.UnixMilli(m.CreatedAt).UTC().Format("15:04:05Z"))
		fmt.Fprintf(&out, "[noclip] reply with: %s msg reply %s \"<text>\"\n", t.launcher, m.Msg)
		if m.Answer != nil && m.From == "owner" {
			fmt.Fprintf(&out, "[noclip] answer from the owner (paired device) to %s\n", m.Answer.To)
		}
		for _, file := range m.Files {
			dimensions := ""
			if file.Width > 0 {
				dimensions = fmt.Sprintf(", %d×%d", file.Width, file.Height)
			}
			fmt.Fprintf(&out, "[noclip] file: %s (%s%s, %d KB)\n", file.Path, file.Media, dimensions, (file.Bytes+1023)/1024)
		}
		for line := range strings.SplitSeq(m.Body, "\n") {
			fmt.Fprintf(&out, "│ %s\n", line)
		}
		fmt.Fprintf(&out, "[noclip] end %s\n", m.Msg)
	}
	for _, m := range response.More {
		fmt.Fprintf(&out, "[noclip] more: %s %s, %d KiB: %s msg show %s\n", m.Msg, agentwire.SenderHeader(m.FromLabel, m.From), (m.Bytes+1023)/1024, t.launcher, m.Msg)
	}
	if out.Len() == 0 {
		return "[noclip] no unread messages\n"
	}
	return out.String()
}

func (t terminal) write(text string) int {
	if n, err := io.WriteString(t.out, text); err != nil || n != len(text) {
		if err == nil {
			err = io.ErrShortWrite
		}
		return t.failure(err, "", "")
	}
	return 0
}

func (t terminal) writeJSON(data any) int {
	text, err := json.Marshal(data)
	if err != nil {
		return t.failure(err, "", "")
	}
	return t.write(string(text) + "\n")
}

func (t terminal) usage(message string) int {
	fmt.Fprintln(t.err, message)
	return 2
}

func (t terminal) failure(err error, thread, cid string) int {
	var failure *agentwire.Refusal
	if !errors.As(err, &failure) {
		fmt.Fprintln(t.err, err)
		return 1
	}
	code := 3
	switch failure.Code {
	case "internal":
		code = 1
	case "bad_body", "too_large", "bad_request", "bad_attachment", "too_many_files", "bad_type":
		code = 2
	case "timeout":
		code = 4
		hint := t.launcher + " msg wait"
		if thread != "" {
			hint += " --thread " + thread
		}
		failure.Message = "no reply yet; continue with: " + hint
	case "codex_mode_unknown", "agy_mode_unknown":
		code = 75
	case "hub_unreachable":
		code = 75
		failure.Message = "hub unreachable"
		if cid != "" {
			failure.Message += "; retry safely with: " + t.launcher + " msg send --cid " + cid + " …"
		}
	}
	if t.json {
		_ = json.NewEncoder(t.err).Encode(map[string]any{"err": failure})
	} else {
		fmt.Fprintln(t.err, failure)
	}
	return code
}

func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func executable() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	return p
}
