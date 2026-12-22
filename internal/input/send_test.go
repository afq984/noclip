package input

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/transcript/conv"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const sessionID = "11111111-1111-1111-1111-111111111111"

func box(text string) string {
	return "answer\n──────────\n❯ " + text + "\n──────────\nfooter"
}

type backend struct {
	agent        herdrsock.AgentInfo
	ansi         string
	calls        []string
	texts        []string
	keyCalls     [][]string
	onText       func(context.Context, string) error
	onKeys       func(context.Context, []string) error
	onResolve    func()
	onRead       func()
	resolveError error
	readError    error
	reads        int
}

func (b *backend) Resolve(context.Context, string) (herdrsock.AgentInfo, error) {
	if b.onResolve != nil {
		b.onResolve()
	}
	return b.agent, b.resolveError
}
func (b *backend) PaneGet(context.Context, string) (herdrsock.PaneInfo, error) {
	return herdrsock.PaneInfo{}, b.readError
}
func (b *backend) PaneRead(context.Context, string, string, int) (string, error) {
	b.reads++
	if b.onRead != nil {
		b.onRead()
	}
	return b.ansi, b.readError
}
func (b *backend) SendText(ctx context.Context, pane, text string) error {
	b.calls = append(b.calls, "text")
	b.texts = append(b.texts, text)
	if b.onText != nil {
		return b.onText(ctx, text)
	}
	return nil
}
func (b *backend) SendKeys(ctx context.Context, pane string, keys []string) error {
	b.calls = append(b.calls, "keys")
	b.keyCalls = append(b.keyCalls, keys)
	if b.onKeys != nil {
		return b.onKeys(ctx, keys)
	}
	return nil
}
func setup(t *testing.T) (Service, *backend, string) {
	t.Helper()
	home := t.TempDir()
	proc := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	put := func(path, text string) {
		t.Helper()
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	put(filepath.Join(home, ".claude/sessions/42.json"), fmt.Sprintf(`{"pid":42,"sessionId":%q,"procStart":100}`, sessionID))
	put(filepath.Join(proc, "42/stat"), "42 (claude) S "+strings.Repeat("0 ", 18)+"100 0\n")
	path := filepath.Join(home, ".claude/projects/p", sessionID+".jsonl")
	put(path, "{}\n")
	r := conv.Resolver{Home: home, Proc: proc, ProcessInfo: func(context.Context, string) ([]conv.Process, error) {
		return []conv.Process{{PID: 42, Name: "claude"}}, nil
	}}
	b := &backend{agent: herdrsock.AgentInfo{Terminal: "t", Pane: "p", Agent: "claude", Status: "idle", StateSeq: 7, CompletionSeq: 2}, ansi: box("")}
	return Service{Backend: b, Socket: "socket", Resolver: r}, b, path
}
func params(op string) coordapi.SendParams {
	return coordapi.SendParams{Terminal: "t", SendID: "s1", Agent: "claude", Op: op, Text: map[string]string{"text": "hello", "raw": "hello"}[op], Conv: &coordapi.Conversation{Key: "claude/" + sessionID}}
}
func TestRefusalsNeverType(t *testing.T) {
	for _, name := range []string{"gone", "agent", "session", "busy", "unknown", "dialog", "no_input", "draft", "moved", "duplicate_allow", "too_many", "missing_anchor", "stable", "exact", "ask_gone", "ask_seq", "ask_hash", "ask_option", "needs_text", "error", "cancel"} {
		t.Run(name, func(t *testing.T) {
			s, b, path := setup(t)
			p := params("text")
			want := "refused"
			reason := ""
			ctx := context.Background()
			captured, _ := os.ReadFile("../../testdata/collie/claude/permission-bash.txt")
			switch name {
			case "gone":
				b.resolveError = &proto.Error{Code: "terminal_not_found"}
				reason = "agent_gone"
			case "agent":
				p.Agent = "codex"
				reason = "session_changed"
			case "session":
				p.Conv.Key = "claude/other"
				reason = "session_changed"
			case "busy":
				b.agent.Status = "working"
				want = "busy"
			case "unknown":
				b.agent.Status = "unknown"
				reason = "status_unknown"
			case "dialog":
				b.ansi = string(captured)
				reason = "dialog_open"
			case "no_input":
				b.ansi = "unrecognized"
				reason = "screen_changed"
			case "draft":
				b.ansi = box("local draft")
				reason = "input_busy"
			case "moved", "duplicate_allow", "too_many":
				row := `{"type":"user","message":{"content":"external prompt"}}` + "\n"
				n := 1
				if name == "duplicate_allow" {
					n = 2
					p.Conv.Allow = []coordapi.PromptAllowance{{Sha: coordapi.TextSha("external prompt")}}
				}
				if name == "too_many" {
					n = 17
					p.Conv.Allow = make([]coordapi.PromptAllowance, n)
					for i := range p.Conv.Allow {
						p.Conv.Allow[i].Sha = coordapi.TextSha("external prompt")
					}
				}
				os.WriteFile(path, []byte(strings.Repeat(row, n)), 0600)
				reason = "conversation_moved"
			case "missing_anchor":
				a := "999:0"
				p.Conv.After = &a
				reason = "conversation_moved"
			case "stable":
				p.Op = "raw"
				p.Stable = "stale"
				reason = "screen_changed"
			case "exact":
				p.Op = "keys"
				p.Keys = []string{"Down"}
				p.Exact = "stale"
				reason = "screen_changed"
			case "ask_gone":
				p.Op = "ask"
				p.Dialog = &coordapi.DialogAim{Hash: "hash"}
				p.Option = "1"
				reason = "dialog_gone"
			case "ask_seq", "ask_hash", "ask_option", "needs_text":
				if name == "needs_text" {
					captured, _ = os.ReadFile("../../testdata/collie/claude/question.txt")
				}
				b.ansi = string(captured)
				d := profile.For("claude").Analyze(screen.Parse(b.ansi)).Dialog
				p.Op = "ask"
				p.Option = "1"
				p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: d.Hash}
				reason = "dialog_changed"
				if name == "ask_seq" {
					p.Dialog.BlockSeq = 6
				}
				if name == "ask_hash" {
					p.Dialog.Hash = "bad"
				}
				if name == "ask_option" {
					p.Option = "9"
				}
				if name == "needs_text" {
					p.Option = "4"
					p.Text = ""
					reason = "not_supported"
				}
			case "error":
				b.readError = errors.New("socket")
				want = "failed"
				reason = "herdr_error"
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "failed"
				reason = "timeout_before_typing"
			}
			out, e := s.Send(ctx, p)
			if e != nil || out.Outcome != want || out.Reason != reason || len(b.calls) > 0 {
				t.Fatalf("out=%+v err=%v calls=%v", out, e, b.calls)
			}
		})
	}
}
func TestTextEchoAndChannelCancellation(t *testing.T) {
	s, b, path := setup(t)
	p := params("text")
	p.Text = "first\nsecond"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.onText = func(act context.Context, text string) error {
		if !strings.HasPrefix(text, "\x1b[200~") || !strings.HasSuffix(text, "\x1b[201~") {
			t.Fatal("not atomic bracketed paste", text)
		}
		cancel()
		if act.Err() != nil {
			t.Fatal("action inherited channel cancellation")
		}
		b.ansi = box("[Pasted text #1 +1 lines]")
		return nil
	}
	b.onKeys = func(act context.Context, ks []string) error {
		if len(ks) != 1 || ks[0] != "Enter" || act.Err() != nil {
			t.Fatal(ks, act.Err())
		}
		b.ansi = box("")
		row, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": "<pasted_content id=\"abc\">\n" + p.Text + "\n</pasted_content>"}})
		return os.WriteFile(path, append(row, '\n'), 0600)
	}
	out, e := s.Send(ctx, p)
	if e != nil || out.Outcome != "delivered" || out.PromptID != "0:0" || len(b.calls) != 2 {
		t.Fatal(out, e, b.calls)
	}
	verified, e := s.Verify(context.Background(), coordapi.VerifyParams{Terminal: "t", Conv: *p.Conv, Sha: coordapi.TextSha(p.Text)})
	if e != nil || !verified.Found {
		t.Fatal(verified, e)
	}
	verified, e = s.Verify(context.Background(), coordapi.VerifyParams{Terminal: "t", Conv: *p.Conv, Sha: coordapi.TextSha(p.Text), Exclude: []string{out.PromptID}})
	if e != nil || verified.Found {
		t.Fatal(verified, e)
	}
}

func TestTextAfterTaskNotification(t *testing.T) {
	s, b, path := setup(t)
	ctx := context.Background()
	p := params("text")
	human := `{"type":"user","origin":{"kind":"human"},"message":{"content":"loaded prompt"}}` + "\n"
	notification := `{"type":"user","origin":{"kind":"task-notification","producer":"session-task","runId":"run-test"},"message":{"content":[{"type":"text","text":"<task-notification><summary>Fixture finished.</summary></task-notification>"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(human), 0600); err != nil {
		t.Fatal(err)
	}
	svc := s.Resolver.Service(s.Resolver.ByKey(p.Conv.Key))
	prompts, err := svc.PromptShas(ctx, nil)
	if err != nil || len(prompts) != 1 {
		t.Fatal(prompts, err)
	}
	p.Conv.After = &prompts[0].ID
	other := `{"type":"user","origin":{"kind":"scheduled"},"message":{"content":"hello"}}` + "\n"
	meta := `{"type":"user","origin":{"kind":"human"},"isMeta":true,"promptSource":"system","message":{"content":"hello"}}` + "\n"
	prefix := human + notification + other + meta
	if err := os.WriteFile(path, []byte(prefix), 0600); err != nil {
		t.Fatal(err)
	}
	verified, err := s.Verify(ctx, coordapi.VerifyParams{Terminal: p.Terminal, Conv: *p.Conv, Sha: coordapi.TextSha(p.Text)})
	if err != nil || verified.Found {
		t.Fatalf("non-prompt matched a send: %+v, %v", verified, err)
	}
	assertTextDelivered(t, s, b, path, p, prefix)
}

func TestMovedPromptsSeparatesReceiptsFromHashFallback(t *testing.T) {
	sha := coordapi.TextSha("same prompt text")
	first := coordapi.PromptSha{ID: "90:0", Sha: sha}
	second := coordapi.PromptSha{ID: "100:0", Sha: sha}
	third := coordapi.PromptSha{ID: "101:0", Sha: sha}
	after := first.ID
	allow := coordapi.PromptAllowance{After: &after, Sha: sha}
	for _, tc := range []struct {
		name     string
		receipts []coordapi.PromptReceipt
		allow    []coordapi.PromptAllowance
		want     []coordapi.PromptSha
	}{
		{
			name:     "own receipt matches one exact prompt",
			receipts: []coordapi.PromptReceipt{{PromptSha: first, Own: true}},
			allow:    []coordapi.PromptAllowance{allow},
			want:     []coordapi.PromptSha{third},
		},
		{
			name:     "foreign receipt takes precedence over matching hash",
			receipts: []coordapi.PromptReceipt{{PromptSha: second}},
			allow:    []coordapi.PromptAllowance{allow},
			want:     []coordapi.PromptSha{first, second},
		},
		{
			name:     "a receipt also checks the hash",
			receipts: []coordapi.PromptReceipt{{PromptSha: coordapi.PromptSha{ID: first.ID, Sha: coordapi.TextSha("different text")}, Own: true}},
			want:     []coordapi.PromptSha{first, second, third},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conv := &coordapi.Conversation{Receipts: tc.receipts, Allow: tc.allow}
			got := movedPrompts([]coordapi.PromptSha{first, second, third}, conv)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("moved prompts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfirmedTextAfterConversationMoved(t *testing.T) {
	for _, anchor := range []string{"newer prompts", "missing anchor"} {
		t.Run(anchor, func(t *testing.T) {
			s, b, path := setup(t)
			ctx := context.Background()
			p := params("text")
			p.Text = "external prompt"
			loaded := `{"type":"user","message":{"content":"loaded prompt"}}` + "\n"
			newPrompt := `{"type":"user","origin":{"kind":"human"},"message":{"content":"external prompt"}}` + "\n"
			if err := os.WriteFile(path, []byte(loaded+newPrompt), 0600); err != nil {
				t.Fatal(err)
			}
			after := "0:0"
			if anchor == "missing anchor" {
				after = "999:0"
			}
			p.Conv.After = &after
			refused, err := s.Send(ctx, p)
			if err != nil || refused.Outcome != "refused" || refused.Reason != "conversation_moved" || len(b.calls) != 0 {
				t.Fatalf("expected refusal before typing: %+v, %v, %v", refused, err, b.calls)
			}
			if detail, ok := refused.Detail.(map[string]any); ok {
				latest := detail["latest"].(string)
				p.Conv.After = &latest
			}
			p.SendID = "s2"
			p.ConfirmMoved = true
			prefix := loaded + newPrompt + newPrompt
			if err := os.WriteFile(path, []byte(prefix), 0600); err != nil {
				t.Fatal(err)
			}
			assertTextDelivered(t, s, b, path, p, prefix)
		})
	}
}

func TestConfirmedTextStillChecksInput(t *testing.T) {
	for _, reason := range []string{"agent_gone", "dialog_open", "input_busy"} {
		t.Run(reason, func(t *testing.T) {
			s, b, _ := setup(t)
			p := params("text")
			p.ConfirmMoved = true
			switch reason {
			case "agent_gone":
				b.resolveError = &proto.Error{Code: "terminal_not_found"}
			case "dialog_open":
				snapshot, err := os.ReadFile("../../testdata/collie/claude/permission-bash.txt")
				if err != nil {
					t.Fatal(err)
				}
				b.ansi = string(snapshot)
			case "input_busy":
				b.ansi = box("terminal draft")
			}
			out, err := s.Send(context.Background(), p)
			if err != nil || out.Outcome != "refused" || out.Reason != reason || len(b.calls) != 0 {
				t.Fatalf("send = %+v, err = %v, calls = %v", out, err, b.calls)
			}
		})
	}
}

func assertTextDelivered(t *testing.T, s Service, b *backend, path string, p coordapi.SendParams, prefix string) {
	t.Helper()
	b.onText = func(_ context.Context, text string) error {
		b.ansi = box(text)
		return nil
	}
	b.onKeys = func(_ context.Context, _ []string) error {
		b.ansi = box("")
		row, err := json.Marshal(map[string]any{"type": "user", "origin": map[string]string{"kind": "human"}, "message": map[string]string{"content": p.Text}})
		if err != nil {
			return err
		}
		return os.WriteFile(path, []byte(prefix+string(row)+"\n"), 0600)
	}
	out, err := s.Send(context.Background(), p)
	if err != nil || out.Outcome != "delivered" || out.PromptID != fmt.Sprintf("%d:0", len(prefix)) ||
		!slices.Equal(b.texts, []string{p.Text}) || len(b.keyCalls) != 1 || !slices.Equal(b.keyCalls[0], []string{"Enter"}) {
		t.Fatalf("send = %+v, err = %v, typed = %v, keys = %v", out, err, b.texts, b.keyCalls)
	}
}
func TestTextNoEchoNeverSubmits(t *testing.T) {
	s, b, _ := setup(t)
	b.onText = func(context.Context, string) error { b.ansi = box("different draft"); return nil }
	out, e := s.Send(context.Background(), params("text"))
	if e != nil || out.Outcome != "unconfirmed" || out.Reason != "not_echoed" || len(b.keyCalls) > 0 {
		t.Fatal(out, e, b.calls)
	}
}

func TestDrawnCursorAmbiguousDraftFailsEcho(t *testing.T) {
	s, b, _ := setup(t)
	// Accepted ambiguity: a typed h under the cursor followed by a dim completion
	// has the same appearance as a generated suggestion cursor.
	b.ansi = box("\x1b[7mh\x1b[0m\x1b[2mello\x1b[0m")
	p := params("text")
	initial := screen.Convert("t", b.ansi, profile.For("claude"), false).Analysis.Input
	if !initial.Empty || initial.Text != "" || echoMatches(p.Text, initial, profile.For("claude")) {
		t.Fatal("ambiguous draft must be empty but cannot match the requested echo", initial)
	}
	b.onText = func(_ context.Context, text string) error {
		// Typing inserts into the existing draft rather than replacing it.
		b.ansi = box("h" + text)
		return nil
	}
	out, err := s.Send(context.Background(), p)
	if err != nil || out.Outcome != "unconfirmed" || out.Reason != "not_echoed" || strings.Join(b.calls, ",") != "text" || len(b.keyCalls) != 0 {
		t.Fatal("echo mismatch must prevent Enter", out, err, b.calls)
	}
}
func TestPostTypingErrorIsUnconfirmed(t *testing.T) {
	s, b, _ := setup(t)
	b.onText = func(context.Context, string) error { return errors.New("lost ack") }
	out, e := s.Send(context.Background(), params("text"))
	if e != nil || out.Outcome != "unconfirmed" {
		t.Fatal(out, e)
	}
}
func TestWalkReadBackCommit(t *testing.T) {
	for _, reaches := range []bool{true, false} {
		t.Run(fmt.Sprint(reaches), func(t *testing.T) {
			s, b, _ := setup(t)
			capture, e := os.ReadFile("../../testdata/collie/claude/trust.txt")
			if e != nil {
				t.Fatal(e)
			}
			b.ansi = string(capture)
			d := profile.For("claude").Analyze(screen.Parse(b.ansi)).Dialog
			b.onKeys = func(ctx context.Context, ks []string) error {
				if ks[0] == "Down" && reaches {
					rows := screen.Parse(b.ansi).Text()
					for i := range rows {
						rows[i] = strings.ReplaceAll(rows[i], "❯ No, exit", "  No, exit")
						rows[i] = strings.ReplaceAll(rows[i], "  Yes, I trust this folder", "❯ Yes, I trust this folder")
					}
					b.ansi = strings.Join(rows, "\n")
				}
				if ks[0] == "Enter" {
					b.ansi = box("")
				}
				return nil
			}
			p := params("ask")
			p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: d.Hash}
			p.Option = "2"
			out, e := s.Send(context.Background(), p)
			want := "delivered"
			if !reaches {
				want = "mismatch"
			}
			if e != nil || out.Outcome != want {
				t.Fatal(out, e)
			}
			if !reaches && len(b.keyCalls) != 1 {
				t.Fatal("Enter sent on mismatch", b.keyCalls)
			}
		})
	}
}
func TestValidation(t *testing.T) {
	for _, p := range []coordapi.SendParams{{}, {Terminal: "t", Agent: "claude", SendID: "s", Op: "text", Conv: &coordapi.Conversation{Key: "k"}, Text: "a\x1b[201~"}, {Terminal: "t", Agent: "claude", SendID: "s", Op: "raw", Stable: "s", Text: "a\nb"}, {Terminal: "t", Agent: "claude", SendID: "s", Op: "keys", Stable: "s", Keys: []string{"Enter"}, Count: 2}, {Terminal: "t", Agent: "claude", SendID: "s", Op: "keys", Stable: "s", Keys: []string{"q"}}} {
		if Validate(p) == nil {
			t.Fatal(p)
		}
	}
}
func TestLockTimeout(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	u, e := lock(context.Background(), "s", "t")
	if e != nil {
		t.Fatal(e)
	}
	defer u()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, e = lock(ctx, "s", "t"); e == nil {
		t.Fatal("lock acquired twice")
	}
}

func TestOldMatchingPromptDoesNotConfirm(t *testing.T) {
	s, b, path := setup(t)
	p := params("text")
	row := `{"type":"user","message":{"content":"hello"}}` + "\n"
	os.WriteFile(path, []byte(row), 0600)
	p.Conv.Allow = []coordapi.PromptAllowance{{Sha: coordapi.TextSha("hello")}}
	b.onText = func(context.Context, string) error { b.ansi = box("hello"); return nil }
	b.onKeys = func(context.Context, []string) error { b.ansi = box(""); return nil }
	out, e := s.Send(context.Background(), p)
	if e != nil || out.Outcome != "unconfirmed" || out.Reason != "not_submitted" {
		t.Fatal(out, e)
	}
}

func TestGhostInputSendGuards(t *testing.T) {
	for _, op := range []string{"text", "keys", "interrupt", "raw"} {
		for _, dim := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/dim=%v", op, dim), func(t *testing.T) {
				s, b, _ := setup(t)
				content := "Try checking the logs"
				if dim {
					content = "\x1b[0m\x1b[2m" + content + "\x1b[0m"
				}
				b.ansi = box(content)
				p := params(op)
				p.Stable = screen.Convert("t", b.ansi, profile.For("claude"), false).Analysis.Stable
				switch op {
				case "keys":
					p.Keys = []string{"shift+tab"}
				case "interrupt":
					p.Key = "ctrl+c"
				case "raw":
					p.Submit = true
				}
				b.onText = func(_ context.Context, text string) error {
					if text != p.Text {
						t.Fatalf("sent text %q, want %q", text, p.Text)
					}
					// Echo matching must also ignore a generated completion suffix.
					b.ansi = box(text + "\x1b[2m suggested suffix\x1b[0m")
					return nil
				}
				b.onKeys = func(_ context.Context, keys []string) error {
					want := map[string]string{"text": "Enter", "raw": "Enter", "keys": "shift+tab", "interrupt": "ctrl+c"}[op]
					if strings.Join(keys, ",") != want {
						t.Fatalf("sent keys %v, want %s", keys, want)
					}
					if op == "text" || op == "raw" {
						b.agent.Status = "working"
						b.ansi = box("\x1b[2mA new suggestion\x1b[0m")
					}
					return nil
				}
				r, e := s.Send(context.Background(), p)
				if !dim {
					if e != nil || r.Outcome != "refused" || r.Reason != "input_busy" || len(b.calls) != 0 {
						t.Fatal(r, e, b.calls)
					}
					return
				}
				wantCalls := "keys"
				if op == "text" || op == "raw" {
					wantCalls = "text,keys"
				}
				if e != nil || r.Outcome != "delivered" || strings.Join(b.calls, ",") != wantCalls {
					t.Fatal(r, e, b.calls)
				}
			})
		}
	}
}

func TestCodexRawSubmitConfirmsOrRetries(t *testing.T) {
	for _, tc := range []struct {
		name, secondScreen, outcome string
		keys                        int
	}{
		{"submitted", "", "delivered", 1},
		{"burst absorbed Enter", "", "delivered", 2},
		{"draft remains", "hello", "unconfirmed", 2},
		{"draft changed", "desk edit", "unconfirmed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b, _ := setup(t)
			box := func(draft string) string { return "› " + draft + "\n  GPT-fixture · /tmp/project" }
			b.agent.Agent = "codex"
			b.ansi = box("")
			b.onText = func(_ context.Context, text string) error {
				b.ansi = box(text)
				return nil
			}
			b.onKeys = func(_ context.Context, keys []string) error {
				if len(keys) != 1 || keys[0] != "Enter" {
					t.Fatalf("want a single Enter, got %v", keys)
				}
				if tc.name == "draft changed" || len(b.keyCalls) == tc.keys {
					b.ansi = box(tc.secondScreen)
				}
				return nil
			}
			p := params("raw")
			p.Agent, p.Submit, p.Conv = "codex", true, nil
			p.Stable = profile.For("codex").Analyze(screen.Parse(b.ansi)).Stable
			got, err := s.Send(context.Background(), p)
			if err != nil || got.Outcome != tc.outcome || len(b.keyCalls) != tc.keys || len(b.texts) != 1 {
				t.Fatalf("got %+v %v with %v and %d pastes", got, err, b.keyCalls, len(b.texts))
			}
			if tc.outcome != "delivered" && got.Reason != "not_submitted" {
				t.Fatal(got)
			}
		})
	}
}

// Just after Codex starts it draws a draft with no footer under it, until its
// status line is ready. Without the footer there is no input box to check.
func TestCodexSubmitWaitsForTheFooter(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Agent = "codex"
	b.ansi = "› \n\n\n  ? for shortcuts"
	const footer = "  GPT-fixture · /tmp/project"
	var typedAt time.Time
	b.onText = func(_ context.Context, text string) error {
		b.ansi, typedAt = "› "+text+"\n\n\n", time.Now()
		return nil
	}
	b.onRead = func() {
		if !typedAt.IsZero() && len(b.keyCalls) == 0 && time.Since(typedAt) > 2*time.Second {
			b.ansi = "› hello\n\n" + footer
		}
	}
	b.onKeys = func(context.Context, []string) error {
		b.ansi = "› \n\n" + footer
		return nil
	}
	p := params("raw")
	p.Agent, p.Submit, p.Conv = "codex", true, nil
	p.Stable = profile.For("codex").Analyze(screen.Parse(b.ansi)).Stable
	got, err := s.Send(context.Background(), p)
	if err != nil || got.Outcome != "delivered" || len(b.keyCalls) != 1 || len(b.texts) != 1 {
		t.Fatalf("got %+v %v with %v and %d pastes", got, err, b.keyCalls, len(b.texts))
	}
}
