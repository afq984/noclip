package input

import (
	"bufio"
	"context"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/testherdr"
	"io"
	"os"
	"strings"
	"testing"
)

// TestAskTUIProcess is a scripted fake of the Claude Code AskUserQuestion text
// field, run by its parent inside a real isolated herdr PTY. No real agent or transcript is involved.
func TestAskTUIProcess(t *testing.T) {
	if os.Getenv("NOCLIP_ASK_FAKE") != "1" {
		return
	}
	mode, logPath := os.Getenv("NOCLIP_ASK_MODE"), os.Getenv("NOCLIP_ASK_LOG")
	text, pointer := "", 1
	if mode == "filled" || mode == "clear" {
		text = "old desk answer"
	}
	if mode == "wrapped" {
		text = "old desk answer\n     middle line\n     final words"
	}
	if mode == "pointer" {
		pointer = 0
		text = "old desk answer"
	}
	paint := func() {
		fmt.Print("\x1b[2J\x1b[H" + strings.ReplaceAll(answerScreen(text, pointer, os.Getenv("NOCLIP_ASK_WIZARD") == "1"), "\n", "\r\n"))
	}
	log := func(s string) {
		f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if f != nil {
			fmt.Fprintln(f, s)
			f.Close()
		}
	}
	paint()
	reader := bufio.NewReader(os.Stdin)
	for {
		c, e := reader.ReadByte()
		if e != nil {
			os.Exit(0)
		}
		key := string(c)
		if c == 27 {
			tail := make([]byte, 2)
			if _, e = io.ReadFull(reader, tail); e != nil {
				os.Exit(1)
			}
			if string(tail) == "[B" {
				key = "Down"
			}
			if string(tail) == "[A" {
				key = "Up"
			}
		}
		log(fmt.Sprintf("%q", key))
		if key == "3" && pointer != 3 {
			if text != "" {
				log("UNSEEN COMMIT")
				fmt.Print("\x1b[2J\x1b[HBUG")
				continue
			}
			if mode != "focus" {
				pointer = 3
			}
			if mode == "desk" {
				text = "someone at desk"
			}
			if mode == "dialog" {
				fmt.Print("\x1b[2J\x1b[Hdifferent dialog")
				continue
			}
		} else if key == "Down" {
			pointer++
		} else if key == "Up" {
			pointer--
		} else if c == 21 || c == 11 {
			if pointer == 3 && mode != "clear" && c == 11 {
				lines := strings.Split(text, "\n")
				text = strings.Join(lines[1:], "\n")
			}
		} else if c == 13 {
			log("COMMIT:" + text)
			fmt.Print("\x1b[2J\x1b[H" + strings.ReplaceAll(box(""), "\n", "\r\n"))
			continue
		} else if pointer == 3 && c >= 32 {
			if mode == "echo" {
				text = "wrong"
			} else {
				text += string(c)
			}
		}
		paint()
	}
}

func TestIsolatedHerdrTypedAnswer(t *testing.T) {
	for _, mode := range []string{"empty", "filled", "wrapped", "wizard", "desk", "focus", "clear", "echo", "dialog", "pointer", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			m := testherdr.New(t)
			t.Setenv("XDG_RUNTIME_DIR", m.Home+"/runtime_dir")
			executable, e := os.Executable()
			if e != nil {
				t.Fatal(e)
			}
			logPath := m.Home + "/keys"
			cmd := "stty raw -echo; NOCLIP_ASK_FAKE=1 NOCLIP_ASK_MODE=" + testherdr.Quote(mode) + " NOCLIP_ASK_LOG=" + testherdr.Quote(logPath)
			if mode == "wizard" {
				cmd += " NOCLIP_ASK_WIZARD=1"
			}
			cmd += " " + testherdr.Quote(executable) + " -test.run='^TestAskTUIProcess$'"
			testherdr.Wait(t, func() bool {
				v, e := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
				return e == nil && strings.Contains(v, "$")
			})
			if e = m.Client.SendText(context.Background(), m.Pane, cmd); e != nil {
				t.Fatal(e)
			}
			if e = m.Client.SendKeys(context.Background(), m.Pane, []string{"Enter"}); e != nil {
				t.Fatal(e)
			}
			m.Report(t, "claude", "blocked")
			var snap screen.Snapshot
			var seq uint64
			testherdr.Wait(t, func() bool {
				a, e := m.Client.Resolve(context.Background(), m.Terminal)
				if e != nil {
					return false
				}
				seq = a.StateSeq
				snap, e = screen.Read(context.Background(), m.Client, a, profile.For("claude"))
				return e == nil && snap.Analysis.AnswerField != nil
			})
			p := coordapi.SendParams{Terminal: m.Terminal, Agent: "claude", Op: "ask", SendID: "typed", Option: "3", Text: "Teal", Dialog: &coordapi.DialogAim{BlockSeq: seq, Hash: snap.Analysis.Dialog.Hash}}
			if mode == "oversize" {
				p.Text = strings.Repeat("x", 2000)
			}
			s := Service{Backend: m.Client, Socket: m.Client.Socket}
			r, e := s.Send(context.Background(), p)
			data, _ := os.ReadFile(logPath)
			want := map[string]string{"empty": "", "filled": "", "wrapped": "", "wizard": "", "desk": "answer_field_busy", "focus": "answer_not_focused", "clear": "answer_not_cleared", "echo": "answer_not_echoed", "dialog": "dialog_changed", "pointer": "answer_not_focused", "oversize": "answer_not_visible"}[mode]
			if e != nil || r.Reason != want {
				t.Fatalf("%+v %v keys=%s", r, e, data)
			}
			if want == "" {
				if r.Outcome != "delivered" || !strings.Contains(string(data), "COMMIT:Teal") {
					t.Fatalf("%+v keys=%s", r, data)
				}
			} else if r.Outcome == "delivered" || strings.Contains(string(data), "COMMIT:") {
				t.Fatalf("unsafe commit: %+v %s", r, data)
			}
			if strings.Contains(string(data), "UNSEEN COMMIT") {
				t.Fatal(string(data))
			}
		})
	}
}
