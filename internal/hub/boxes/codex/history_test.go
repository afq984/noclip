package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func rollout(t *testing.T, home, session, data string) string {
	t.Helper()
	dir := filepath.Join(home, ".codex/sessions/2026/12/26")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-26T00-00-00-"+session+".jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Selected fields from the stdio scenario, with repeated prompts and
// enough escapable text to cross both input batches and wire pages.
const promptRow = `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Again"}],"internal_chat_message_metadata_passthrough":{"turn_id":"a"}}}
`
const completedRow = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"a","item":{"type":"UserMessage","client_id":"%s","content":[{"type":"text","text":"Again"}]}}}
`
const callRow = `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"print","arguments":"{\"cmd\":\"printf hello\"}","internal_chat_message_metadata_passthrough":{"turn_id":"a"}}}
`
const commandRow = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"a","item":{"type":"CommandExecution","id":"print","command":["/usr/bin/bash","-lc","printf hello"],"status":"completed","exit_code":0,"aggregated_output":"%s"}}}
`
const outputRow = `{"type":"response_item","payload":{"type":"function_call_output","call_id":"print","output":"wrapper","internal_chat_message_metadata_passthrough":{"turn_id":"a"}}}
`

// at is a home whose files are read as a box's are, through what noclip-ops does.
func at(home string) ops.Place {
	return ops.Box(home, func(ctx context.Context, asked []byte, most int32) ([]byte, error) {
		var out bytes.Buffer
		err := ops.Serve(ctx, bytes.NewReader(asked), &out, Ops)
		if out.Len() > int(most) {
			return nil, fmt.Errorf("%d bytes, and at most %d", out.Len(), most)
		}
		return out.Bytes(), cmp.Or(ctx.Err(), err)
	})
}

func readHistory(ctx context.Context, home, thread string) (History, conv.Update, error) {
	h, _, entries, fromStart, err := (History{place: at(home), thread: thread}).Since(ctx)
	return h, conv.Update{Gen: h.Gen, Whole: true, Entries: entries, FromStart: fromStart}, err
}

func TestHistoryPages(t *testing.T) {
	home := t.TempDir()
	var data strings.Builder
	const turns = 8
	output := strings.Repeat("<>&界", 24000)
	for i := 1; i <= turns; i++ {
		turn := promptRow + fmt.Sprintf(completedRow, id(i)) + callRow + fmt.Sprintf(commandRow, output) + outputRow
		data.WriteString(strings.ReplaceAll(turn, `"turn_id":"a"`, fmt.Sprintf(`"turn_id":"t%d"`, i)))
	}
	rollout(t, home, thread, data.String())
	h, u, err := readHistory(t.Context(), home, thread)
	if err != nil {
		t.Fatal(err)
	}
	const envelope = 512
	pages := conv.Pages{Key: "codex/" + thread}
	live := conv.Liveness{State: "exited"}
	page := pages.Take(u, live, "opened", envelope)[0]
	var prompts, commands, results int
	var handle string
	for n := 0; ; n++ {
		b, err := json.Marshal(page)
		if err != nil || len(b)+envelope > 64<<10 || n > turns*3 {
			t.Fatal(n, len(b), err)
		}
		for _, event := range slices.Backward(page.Events) {
			switch {
			case event.User != nil:
				entry, err := h.Entry(t.Context(), event.ID.Off)
				if err != nil || event.User.Text != "Again" || !slices.Equal(entry.Events[0].User.Sends, []string{id(turns - prompts)}) {
					t.Fatalf("prompt %d: %+v %v", prompts, event.User, err)
				}
				prompts++
			case event.Call != nil:
				if event.Call.Command.Text != "printf hello" {
					t.Fatal(event.Call)
				}
				commands++
			case event.Result != nil:
				if event.Result.More == nil || event.Result.More.Bytes != len(output) || event.Result.Status != "ok" || event.ID.N != 1 {
					t.Fatal(event.Result)
				}
				handle = event.Result.More.Handle
				results++
			default:
				t.Fatal(event)
			}
		}
		if page.FromStart {
			if n == 0 || prompts != turns || commands != turns || results != turns {
				t.Fatal(n, prompts, commands, results)
			}
			break
		}
		before := page.Start.String()
		first, err := pages.From(before)
		if err != nil {
			t.Fatal(err)
		}
		entries, top, err := h.Before(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		page, err = pages.Earlier(before, entries, top, live, envelope)
		if err != nil || page.Cursor.Off != first || len(entries) > 0 && page.Start.Off >= first {
			t.Fatal(err, page.Start, first)
		}
	}
	entryID, err := pages.Handle(handle)
	if err != nil {
		t.Fatal(err)
	}
	e, err := h.Entry(t.Context(), entryID)
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for got.Len() < len(output) {
		reply, err := pages.Text(handle, e, got.Len(), 1<<20, envelope)
		if err != nil || reply.Offset != got.Len() || reply.Total != len(output) || reply.Text == "" {
			t.Fatal(got.Len(), err)
		}
		b, err := json.Marshal(reply)
		if err != nil || len(b)+envelope > 20<<10 {
			t.Fatal(len(b), err)
		}
		got.WriteString(reply.Text)
	}
	if got.String() != output {
		t.Fatal("lost or repeated output")
	}
}

func TestHistorySnapshot(t *testing.T) {
	home := t.TempDir()
	ctx := t.Context()
	if _, _, err := readHistory(ctx, home, thread); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	path := rollout(t, home, thread, promptRow+callRow+"{")
	h, u, err := readHistory(ctx, home, thread)
	if err != nil || len(u.Entries) != 2 || !u.FromStart {
		t.Fatal(err, u)
	}
	if _, _, err = h.Before(ctx, 2); !errors.Is(err, ErrReplaced) {
		t.Fatal("inside row", err)
	}
	if _, err = h.Entry(ctx, 2); !errors.Is(err, ErrReplaced) {
		t.Fatal("inside row", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err = h.Before(canceled, u.Entries[1].ID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Finish the pending row. The completion cannot hide a call that an
	// older snapshot has already shown.
	rollout(t, home, thread, promptRow+callRow+fmt.Sprintf(commandRow, "hello"))
	if e, err := h.Entry(ctx, u.Entries[1].ID); err != nil || e.Events[0].Call == nil {
		t.Fatal(err, e)
	}
	if err = os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.Before(ctx, 1); !errors.Is(err, ErrReplaced) {
		t.Fatal("shorter file", err)
	}
	rollout(t, home, thread, promptRow)
	h, _, err = readHistory(ctx, home, thread)
	if err != nil {
		t.Fatal(err)
	}
	rollout(t, home, thread+"_"+id(7), `{"type":"session_meta","payload":{"history_base":{}}}`+"\n"+promptRow)
	if _, err = h.Entry(ctx, 1); !errors.Is(err, ErrReplaced) {
		t.Fatal("rewind", err)
	}
	_, u, err = readHistory(ctx, home, thread)
	if err != nil || len(u.Entries) != 2 || u.Entries[0].Events[0].Boundary.Type != "rewound" {
		t.Fatal(err, u)
	}
}

func TestHistoryDoesNotGuess(t *testing.T) {
	home := t.TempDir()
	// No client ID on the first, even though the second has the same text.
	// A command in another turn doesn't replace the older function rows.
	other := strings.Replace(fmt.Sprintf(commandRow, "new"), `"turn_id":"a"`, `"turn_id":"b"`, 1)
	rollout(t, home, thread, promptRow+promptRow+fmt.Sprintf(completedRow, id(2))+callRow+other+outputRow)
	_, u, err := readHistory(t.Context(), home, thread)
	if err != nil || len(u.Entries) != 5 {
		t.Fatal(err, u)
	}
	if len(u.Entries[0].Events[0].User.Sends) != 0 || !slices.Equal(u.Entries[1].Events[0].User.Sends, []string{id(2)}) {
		t.Fatal(u.Entries)
	}
	if u.Entries[2].Events[0].Call == nil || u.Entries[3].Events[1].Result.Text != "new" || u.Entries[4].Events[0].Result.Text != "wrapper" {
		t.Fatal(u.Entries)
	}
}

// Empty values can cost much more to parse than a longer string.
func TestHistoryDense(t *testing.T) {
	home := t.TempDir()
	text := strings.Repeat(`[,{\"`, 30000)
	data := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}` + "\n"
	data += `{"type":"response_item","payload":{"type":"reasoning","summary":[` + strings.Repeat("{},", 1<<16) + `{}]}}` + "\n"
	rollout(t, home, thread, data)
	h, u, err := readHistory(t.Context(), home, thread)
	if err != nil || len(u.Entries) != 1 || u.Entries[0].Events[0].Notice.Code != "row-too-large" {
		t.Fatal(err, u)
	}
	entries, top, err := h.Before(t.Context(), u.Entries[0].ID)
	if err != nil || !top || len(entries) != 1 || entries[0].Events[0].User == nil {
		t.Fatal(err, top, entries)
	}
}

// Older files can have no completed items at all, or separate code-mode
// calls alongside structured commands. The terminal reader remains the
// reference for all their rows, including the rewind boundary.
func TestHistoryMatchesRollouts(t *testing.T) {
	root := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), "internal/transcript/testdata")
	for _, pattern := range []string{"collie/codex/*.jsonl", "collie/codex/rewind/*.jsonl", "synthetic/codex/*.jsonl"} {
		names, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil || len(names) == 0 {
			t.Fatal(pattern, err)
		}
		for _, name := range names {
			t.Run(filepath.Base(name), func(t *testing.T) {
				data, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				home := t.TempDir()
				rollout(t, home, thread, string(data))
				r := conv.Resolver{Home: home}
				svc := r.Service(r.ByKey("codex/" + thread))
				var want, got []string
				wire := func(event transcript.Event) string {
					b, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					return string(b)
				}
				if err := svc.Scan(t.Context(), func(e transcript.Event) bool {
					e.ID.Off++ // ID 0 is reserved in a host view.
					want = append(want, wire(e))
					return true
				}); err != nil {
					t.Fatal(err)
				}
				_, u, err := readHistory(t.Context(), home, thread)
				if err != nil || !u.FromStart {
					t.Fatal(err, u.FromStart)
				}
				for _, entry := range u.Entries {
					for _, e := range entry.Events {
						e.UID = "" // the terminal reader names none
						got = append(got, wire(e))
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("host %q, terminal %q", got, want)
				}
			})
		}
	}
}

func TestHistoryBackgroundCommand(t *testing.T) {
	home := t.TempDir()
	early := strings.Replace(outputRow, "wrapper", "Process running with session ID 7", 1)
	prefix := callRow + early + `{"type":"turn_context"}` + "\n"
	rollout(t, home, thread, prefix+fmt.Sprintf(commandRow, "finished"))
	h, u, err := readHistory(t.Context(), home, thread)
	if err != nil || !u.FromStart || len(u.Entries) != 1 {
		t.Fatalf("want just the completed command, got %d entries, %v", len(u.Entries), err)
	}
	e := u.Entries[0]
	if e.ID != int64(len(prefix)+1) || len(e.Events) != 2 ||
		e.Events[0].Call == nil || e.Events[0].Call.Command.Text != "printf hello" ||
		e.Events[1].Result == nil || e.Events[1].Result.Text != "finished" {
		t.Fatal(e)
	}
	if _, err := h.Entry(t.Context(), int64(len(callRow)+1)); !errors.Is(err, ErrReplaced) {
		t.Fatal("interim output still available", err)
	}
}

func TestHistoryCommandSearch(t *testing.T) {
	const hidden = `{"type":"turn_context"}` + "\n"
	command := fmt.Sprintf(commandRow, "done")
	for _, tc := range []struct {
		name, gap string
		want      int
	}{
		{"row 32", strings.Repeat(hidden, 31), 1},
		{"row 33", strings.Repeat(hidden, 32), 3},
		{"turn ended", `{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			rollout(t, home, thread, callRow+tc.gap+command+tc.gap+outputRow)
			_, u, err := readHistory(t.Context(), home, thread)
			if err != nil || !u.FromStart || len(u.Entries) != tc.want {
				t.Fatal(err, u)
			}
		})
	}
}

func TestHistoryPromptTurn(t *testing.T) {
	home := t.TempDir()
	other := strings.Replace(fmt.Sprintf(completedRow, id(1)), `"turn_id":"a"`, `"turn_id":"b"`, 1)
	rollout(t, home, thread, promptRow+other)
	_, u, err := readHistory(t.Context(), home, thread)
	if err != nil || len(u.Entries) != 1 || len(u.Entries[0].Events[0].User.Sends) != 0 {
		t.Fatal(err, u)
	}
}

func TestHistoryAnchor(t *testing.T) {
	home := t.TempDir()
	rollout(t, home, thread, promptRow+outputRow)
	h, _, err := readHistory(t.Context(), home, thread)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the inode, first line and length. Change only the last 64 bytes.
	rollout(t, home, thread, promptRow+strings.Replace(outputRow, `"turn_id":"a"`, `"turn_id":"b"`, 1))
	if _, err := h.Entry(t.Context(), 1); !errors.Is(err, ErrReplaced) {
		t.Fatal("changed tail", err)
	}
}

func TestHistoryOversize(t *testing.T) {
	home := t.TempDir()
	path := rollout(t, home, thread, "")
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// A sparse row one byte over the 32 MiB limit.
	_, err = f.WriteAt([]byte{'\n'}, (32<<20)+1)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	wantTooLarge(t, home)
}

func wantTooLarge(t *testing.T, home string) {
	t.Helper()
	_, u, err := readHistory(t.Context(), home, thread)
	if err != nil || len(u.Entries) != 1 || len(u.Entries[0].Events) != 1 {
		t.Fatalf("want one notice, got %d entries, %v", len(u.Entries), err)
	}
	event := u.Entries[0].Events[0]
	if event.Notice == nil || event.Notice.Code != "row-too-large" {
		t.Fatalf("want row-too-large, got %s %v", event.Kind, event.Notice)
	}
}

func TestHistoryDenseToolJSON(t *testing.T) {
	values := `{"items":[` + strings.Repeat("0,", 1<<17) + `0]}`
	inner, err := json.Marshal(map[string]string{"stdout": values})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, field, raw string }{
		{"function_call", "arguments", values},
		{"custom_tool_call", "input", values},
		{"function_call_output", "output", values},
		{"custom_tool_call_output", "output", strings.ReplaceAll(string(inner), ",", `\u002c`)},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			home := t.TempDir()
			data, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]string{"type": tc.kind, tc.field: tc.raw}})
			if err != nil {
				t.Fatal(err)
			}
			rollout(t, home, thread, string(data)+"\n")
			wantTooLarge(t, home)
		})
	}
}

func TestHistoryPlainToolOutput(t *testing.T) {
	home := t.TempDir()
	text := "plain text " + strings.Repeat(",", 1<<17)
	rollout(t, home, thread, strings.Replace(outputRow, "wrapper", text, 1))
	_, u, err := readHistory(t.Context(), home, thread)
	if err != nil || len(u.Entries) != 1 {
		t.Fatal(err, len(u.Entries))
	}
	if result := u.Entries[0].Events[0].Result; result == nil || result.Text != text {
		t.Fatal("lost plain text")
	}
}

// A box can answer anything: it's refused, or shown as that box's conversation, and the hub goes on.
func TestHistoryLies(t *testing.T) {
	row := func(off int64, text string) line {
		return line{Off: off, Data: fmt.Appendf(nil, `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`, text)}
	}
	is := func(end int64, lines ...line) sinceIs {
		return sinceIs{stretch: stretch{Lines: lines}, Now: mark{Gen: "b", End: end}}
	}
	same := is(500, row(0, "a"))
	same.Same = true
	was, again := mark{Gen: "b", End: 1000}, same
	again.Now = mark{Gen: "c", End: 2000}
	long := is(2000)
	long.Now.Gen = strings.Repeat("b", 65)
	many := is(1 << 40)
	for i := range int64(maxPage*(1+joinPages) + 1) {
		many.Lines = append(many.Lines, row(i*1000, "a"))
	}
	for name, tc := range map[string]struct {
		says any
		was  mark
		good bool
	}{
		"rows":                    {is(2000, row(0, "a"), row(1000, "b"), line{Off: 1500, Large: true}), mark{}, true},
		"nothing":                 {is(0), mark{}, true},
		"out of order":            {is(2000, row(1000, "b"), row(0, "a")), mark{}, false},
		"twice":                   {is(2000, row(0, "a"), row(0, "a")), mark{}, false},
		"one in another":          {is(2000, row(0, "a"), row(5, "b")), mark{}, false},
		"after the end":           {is(10, row(0, "a")), mark{}, false},
		"before the start":        {is(2000, row(-1000, "a")), mark{}, false},
		"at no place":             {is(2000, row(math.MaxInt64, "a")), mark{}, false},
		"an end too far":          {is(math.MaxInt64, row(0, "a")), mark{}, false},
		"an end before the start": {is(-1), mark{}, false},
		"no row":                  {is(2000, line{Off: 0, Data: []byte("made-up")}), mark{}, false},
		"nothing in a row":        {is(2000, line{Off: 0}), mark{}, false},
		"a prompt's false name":   {is(2000, line{Off: 0, Data: row(0, "a").Data, Send: "../x"}), mark{}, false},
		"too many":                {many, mark{}, false},
		"a long name":             {long, mark{}, false},
		"the same, but shorter":   {same, was, false},
		"the same, but another":   {again, was, false},
		"another form":            {[]string{"a"}, mark{}, false},
	} {
		place := ops.Box("/home/x", func(context.Context, []byte, int32) ([]byte, error) {
			return json.Marshal(map[string]any{"A": tc.says})
		})
		_, _, entries, _, err := (History{place: place, thread: thread, mark: tc.was}).Since(t.Context())
		if tc.good && err != nil || !tc.good && (!errors.Is(err, ops.ErrAnswer) || len(entries) != 0) {
			t.Errorf("%s: %d entries, %v", name, len(entries), err)
		}
	}
	other := ops.Box("/home/x", func(context.Context, []byte, int32) ([]byte, error) {
		return json.Marshal(map[string]any{"A": stretch{Lines: []line{row(100, "a")}}})
	})
	h := History{place: other, thread: thread, mark: was}
	if e, err := h.Entry(t.Context(), 1); !errors.Is(err, ops.ErrAnswer) || len(e.Events) != 0 {
		t.Errorf("another row than the one asked for: %+v, %v", e, err)
	}
	if entries, _, err := h.Before(t.Context(), 50); !errors.Is(err, ops.ErrAnswer) || len(entries) != 0 {
		t.Errorf("a later row than those asked for: %+v, %v", entries, err)
	}
}

// A read goes back to where the last one ended, but not through any amount of text.
func TestHistoryJoins(t *testing.T) {
	home := t.TempDir()
	row := `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + strings.Repeat("a", 3<<20) + `"}]}}` + "\n"
	rollout(t, home, thread, row)
	first, _, err := readHistory(t.Context(), home, thread)
	if err != nil {
		t.Fatal(err)
	}
	for _, more := range []int{2, 9} {
		rollout(t, home, thread, strings.Repeat(row, 1+more))
		_, same, entries, fromStart, err := first.Since(t.Context())
		if !same || err != nil || len(entries) != 3 || fromStart != (more == 2) {
			t.Errorf("%d more: %d entries, the start %v, the same %v, %v", more, len(entries), fromStart, same, err)
		}
	}
}

// What the hub shows is the same whether it reads the file itself or in a box.
func TestHistoryPlaces(t *testing.T) {
	home := t.TempDir()
	rows := promptRow + fmt.Sprintf(completedRow, id(1)) + callRow + fmt.Sprintf(commandRow, "<a>&\\u2028") + outputRow + "\nnot JSON\n" +
		strings.Repeat(strings.Replace(promptRow, "Again", "\\ud800 lone", 1), 70) + "[" + strings.Repeat("[],", valueLimit) + "[]]\n" + promptRow
	rollout(t, home, thread, rows)
	read := func(place ops.Place) (all []conv.Entry, now mark) {
		h, _, all, top, err := (History{place: place, thread: thread}).Since(t.Context())
		for err == nil && !top {
			var older []conv.Entry
			older, top, err = h.Before(t.Context(), all[0].ID)
			all = append(older, all...)
		}
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range all[:4] {
			if all[i], err = h.Entry(t.Context(), e.ID); err != nil || !reflect.DeepEqual(all[i], e) {
				t.Errorf("by itself %+v, on a page %+v, %v", all[i], e, err)
			}
		}
		return all, h.mark
	}
	host, end := read(ops.Host(home))
	box, boxEnd := read(at(home))
	if end != boxEnd || !reflect.DeepEqual(host, box) {
		t.Errorf("on the host %+v, in a box %+v", host, box)
	}
	large := slices.IndexFunc(host, func(e conv.Entry) bool {
		return e.Events[0].Notice != nil && e.Events[0].Notice.Code == "row-too-large"
	})
	if !slices.Equal(host[0].Events[0].User.Sends, []string{id(1)}) || large < 1 || !host[len(host)-1].Writing {
		t.Errorf("the rows don't have what this is about: %+v", host)
	}
}
