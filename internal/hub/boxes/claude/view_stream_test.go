package claude

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// The frames of one block of an agent's message, and its row.
func streamed(message, event string) string {
	return fmt.Sprintf(`{"type":"stream_event","api_message_id":%q,"event":%s}`+"\n", message, event)
}

func begins(message string) string { return streamed(message, `{"type":"message_start","message":{}}`) }

func starts(message string, block int, text string) string {
	return streamed(message, fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":%q}}`, block, text))
}

func grows(message string, block int, text string) string {
	return streamed(message, fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%q}}`, block, text))
}

func whole(id int, message, extra, text string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q%s,"message":{"id":%q,"content":[{"type":"text","text":%q}]}}`+"\n", uuid(id), extra, message, text)
}

const late = "live notice:joined-late"

// A view that joins a message at any of its frames says so. That goes when the
// message's rows are there, or when the child goes on.
func TestViewJoinsLate(t *testing.T) {
	const m = "m-1"
	frames := []string{begins(m)}
	for i, s := range []string{"one", "two"} {
		frames = append(frames, starts(m, i, ""), grows(m, i, s[:1]), grows(m, i, s[1:]), whole(i+1, m, "", s), streamed(m, fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i)))
	}
	frames = append(frames, streamed(m, `{"type":"message_delta","delta":{}}`), streamed(m, `{"type":"message_stop"}`))
	rows := whole(1, m, `,"apiBlockIndex":0`, "one") + whole(2, m, `,"apiBlockIndex":1`, "two")
	for from := range frames {
		var want []string
		if from > 0 {
			want = append(want, late)
		}
		if from <= 4 {
			want = append(want, "live text:one")
		}
		if from <= 9 {
			want = append(want, "live text:two")
		}
		if from == 4 || from == 9 { // The whole of a block doesn't tell, but the next frame does.
			want[0], want[1] = want[1], want[0]
		}
		without := slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == late })
		for name, test := range map[string]struct {
			row, frame string
			want       []string
			ended      bool
		}{
			"its rows":              {row: rows, want: []string{"file text:one", "file text:two"}},
			"a result":              {frame: `{"type":"result"}` + "\n", want: without},
			"the process died":      {ended: true, want: without},
			"the next message":      {frame: begins("m-2"), want: without},
			"a next one, not begun": {frame: whole(3, "m-2", "", "three"), want: append(slices.Clone(without), "live text:three")},
			"a prompt":              {frame: userRow(uuid(9), "", piece{text: "p"}), want: append(slices.Clone(want), "live user:p")},
			"another message's row": {row: whole(5, "m-11", `,"apiBlockIndex":0`, "x"), want: append([]string{"file text:x"}, want...)},
			"a subagent's":          {frame: strings.Replace(begins("m-3"), `{`, `{"parent_tool_use_id":"t",`, 1), want: want},
		} {
			f := newFeed()
			f.send(frames[from:]...)
			wantShown(t, fmt.Sprint("from ", from), f.View, want...)
			if f.send(test.frame); test.row != "" {
				f.refresh(t, test.row)
			}
			if test.ended {
				f.Ended("another")
				wantShown(t, fmt.Sprint("another process died, from ", from), f.View, want...)
				f.Ended(f.child)
			}
			wantShown(t, fmt.Sprintf("from %d, then %s", from, name), f.View, test.want...)
		}
		if from > 4 && from != 9 { // The first row is enough, and it needn't be one that the view knows.
			f := newFeed()
			f.send(frames[from:]...)
			f.refresh(t, whole(1, m, `,"apiBlockIndex":0`, "one"))
			wantShown(t, fmt.Sprint("the first row, from ", from), f.View, append([]string{"file text:one"}, without...)...)
		}
	}
}

// Two children write messages of a few blocks each, in pieces and then whole.
// Now and then the CLI tries a message again, and prompts and a subagent's
// messages come between. The rows of a message come after its end, at any
// time. An unfinished block goes when its child begins another message, ends
// its turn or dies. Everything else shows once, in the order it came.
func TestViewBlocks(t *testing.T) {
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 9))
	for range 1500 {
		f, data, id, n := newFeed(), "", 0, 0
		f.readers = follow(t, f.View)
		type block struct{ name, text string }
		var live, filed []block
		var rows []string // of messages that have ended, each with the names of its blocks
		var names [][]string
		set := func(name, text string) {
			i := slices.IndexFunc(live, func(b block) bool { return b.name == name })
			if i < 0 {
				i, live = len(live), append(live, block{name: name})
			}
			live[i].text = text
		}
		check := func(after string) {
			t.Helper()
			var want []string
			for _, b := range filed {
				want = append(want, "file "+b.text)
			}
			for _, b := range live {
				want = append(want, "live "+b.text)
			}
			got := shown(f.View)
			slices.SortStableFunc(got, func(a, b string) int { return strings.Compare(a[:4], b[:4]) }) // TestViewOrder checks the rest.
			if !slices.Equal(got, want) {
				t.Fatalf("seed %d, after %s: %q, want %q", seed, after, got, want)
			}
		}
		send := func(frame string) {
			t.Helper()
			f.send(frame)
			check(frame)
			for rnd.IntN(4) == 0 {
				switch id++; rnd.IntN(3) {
				case 0:
					set(fmt.Sprint("prompt", id), fmt.Sprint("user:prompt ", id))
					f.send(userRow(uuid(id), "", piece{text: fmt.Sprint("prompt ", id)}))
				case 1:
					f.send(strings.Replace(whole(id, "m-sub", "", "sub"), `{`, `{"parent_tool_use_id":"t",`, 1))
				case 2:
					if len(rows) > 0 {
						data += rows[0]
						for _, name := range names[0] {
							i := slices.IndexFunc(live, func(b block) bool { return b.name == name })
							filed, live = append(filed, live[i]), slices.Delete(live, i, i+1)
						}
						rows, names = rows[1:], names[1:]
						f.refresh(t, data)
					}
				}
				check("something between")
			}
		}
		for range 1 + rnd.IntN(4) {
			n++
			message, row, own := fmt.Sprint("m-", n), "", []string{}
			giveUp := func() {
				live = slices.DeleteFunc(live, func(b block) bool { return strings.HasPrefix(b.name, "open") })
			}
			giveUp()
			send(begins(message))
			again := false
			for i := range 1 + rnd.IntN(3) {
				name, text := fmt.Sprint("open ", message, " ", i), "text:"
				set(name, text)
				send(starts(message, i, ""))
				for p := range 1 + rnd.IntN(3) {
					part := fmt.Sprintf("%s.%d.%d ", message, i, p)
					text += part
					set(name, text)
					send(grows(message, i, part))
				}
				if again = rnd.IntN(5) == 0; again {
					break
				}
				id++
				own = append(own, fmt.Sprint("whole ", message, " ", i))
				live[slices.IndexFunc(live, func(b block) bool { return b.name == name })].name = own[i]
				row += whole(id, message, fmt.Sprint(`,"apiBlockIndex":`, i), text[5:])
				send(whole(id, message, "", text[5:]))
			}
			if !again && row != "" {
				rows, names = append(rows, row), append(names, own)
			}
			switch rnd.IntN(4) {
			case 0:
				giveUp()
				send(`{"type":"result"}` + "\n")
			case 1: // The process died, and another one goes on.
				giveUp()
				f.Ended(f.child)
				f.child, f.end = n, 0
				check("the process ended")
			}
		}
	}
}

// Kinds of blocks other than plain text, and frames that don't fit.
func TestViewBlockKinds(t *testing.T) {
	const m = "m-1"
	start := func(i int, block string) string {
		return streamed(m, fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, i, block))
	}
	delta := func(i int, d string) string {
		return streamed(m, fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, i, d))
	}
	all := func(id int, block string) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"id":%q,"content":[%s]}}`+"\n", uuid(id), m, block)
	}
	f := newFeed()
	for _, step := range []struct {
		frame string
		want  []string
	}{
		{begins(m), nil},
		{start(0, `{"type":"thinking","thinking":""}`), []string{"live hidden thinking:"}},
		{delta(0, `{"type":"signature_delta","signature":"x"}`), []string{"live hidden thinking:"}},
		{delta(0, `{"type":"thinking_delta","thinking":"hm"}`), []string{"live thinking:hm"}},
		{delta(0, `{"type":"signature_delta","signature":"x"}`), []string{"live thinking:hm"}},
		{all(1, `{"type":"thinking","thinking":"hm","signature":"x"}`), []string{"live thinking:hm"}},
		{start(1, `{"type":"tool_use","id":"t","name":"Bash","input":{}}`), []string{"live thinking:hm", "live call:Bash"}},
		{delta(1, `{"type":"input_json_delta","partial_json":"{"}`), []string{"live thinking:hm", "live call:Bash"}},
		{delta(7, `{"type":"text_delta","text":"of no block"}`), []string{"live thinking:hm", "live call:Bash"}},
		{delta(1, `{}`), []string{"live thinking:hm", "live call:Bash"}},
		{streamed(m, `{"type":"content_block_start","index":2}`), []string{"live thinking:hm", "live call:Bash", "live unknown:claude:block/"}},
		{delta(2, `{"type":"text_delta","text":"x"}`), []string{"live thinking:hm", "live call:Bash", "live unknown:claude:block/"}},
	} {
		f.send(step.frame)
		wantShown(t, step.frame, f.View, step.want...)
	}
	f.send(begins("m-2"), starts("m-2", 0, "a"))
	early := f.Items()
	f.send(grows("m-2", 0, "b"))
	if got := early[1].Events[0].Text.Text; got != "a" {
		t.Errorf("what Items gave out changed to %q", got)
	}
	wantShown(t, "the next message", f.View, "live thinking:hm", "live text:ab")
	if waiting, _ := f.refresh(t, all(1, `{"type":"thinking","thinking":"hm"}`)); waiting {
		t.Error("waits for the row of an unfinished block")
	}
	wantShown(t, "one row", f.View, "file thinking:hm", "live text:ab")
	f.child = "another"
	f.send(begins("m-3"), starts("m-3", 0, "c"), `{"type":"result"}`+"\n")
	wantShown(t, "another child's message", f.View, "file thinking:hm", "live text:ab")
	if waiting, _ := f.refresh(t, all(1, `{"type":"thinking","thinking":"hm"}`)+whole(3, "m-2", `,"apiBlockIndex":0`, "ab")); waiting {
		t.Error("something still waits")
	}
	wantShown(t, "the rows", f.View, "file thinking:hm", "file text:ab")
}

// What the CLI hasn't been seen to do. No text may go away for it.
func TestViewOddStreams(t *testing.T) {
	const m = "m-1"
	result := `{"type":"result"}` + "\n"
	f := newFeed()
	for _, step := range []struct {
		frame string
		added bool
	}{{begins(m), false}, {starts(m, 0, "a"), true}, {grows(m, 0, "b"), false}, {whole(1, m, "", "ab"), false}, {grows("m-2", 0, "x"), true}, {grows("m-2", 0, "x"), false}} {
		if added := f.send(step.frame); added != step.added {
			t.Errorf("%s: added %t", step.frame, added)
		}
	}
	wantShown(t, "added", f.View, "live text:ab", late)

	f = newFeed()
	f.send(begins(m), starts(m, 0, "a"), grows(m, 7, "of no block"))
	wantShown(t, "a piece of another block", f.View, "live text:a")
	f.send(strings.Replace(whole(1, m, "", ""), `{"type":"text","text":""}`, "", 1))
	wantShown(t, "all of it is nothing", f.View)

	f = newFeed()
	for i := range 20 {
		want := slices.DeleteFunc(shown(f.View), func(x string) bool { return x == late })
		id := fmt.Sprint("m-", i)
		f.send(grows(id, 0, "x"), userRow(uuid(i), "", piece{text: "p"}), starts(id, 1, "a"), whole(i+100, id, "", "a"))
		wantShown(t, "a prompt within a message seen partway", f.View, append(want, late, "live user:p", "live text:a")...)
	}

	f = newFeed()
	f.send(begins(m), starts(m, 0, "a"), result, whole(1, m, "", "ab"))
	wantShown(t, "all of it after the turn", f.View, "live text:ab")

	f = newFeed()
	f.send(begins(""), starts("", 0, "a"))
	f.refresh(t, whole(1, "", `,"apiBlockIndex":0`, "b"))
	wantShown(t, "messages without an ID", f.View, "file text:b", "live text:a")

	f = newFeed()
	f.send(begins(m), starts(m, 0, "a"), grows(m, 0, "b"))
	text := whole(1, m, "", strings.Repeat("a", 5000))
	f.send(text)
	if n := f.Held(); n != size([]byte(text)) {
		t.Errorf("%d held for the whole of a block, want %d", n, size([]byte(text)))
	}
	f = newFeed()
	f.send(begins(m), starts(m, 0, "a"))
	f.refresh(t, whole(1, m, `,"apiBlockIndex":0`, "ab"))
	f.send(grows(m, 0, strings.Repeat("a", 5000)))
	if n := f.Held(); n > 1000 {
		t.Errorf("%d held for pieces of a block that has a row", n)
	}

	// A block that didn't grow isn't parsed again, and a longer ID isn't kept.
	f = newFeed()
	f.send(begins(m), starts(m, 0, "a"))
	first, again := f.Items(), f.Items()
	if &first[0].Events[0] != &again[0].Events[0] {
		t.Error("parsed again, though nothing grew")
	}
	f.send(grows(m, 0, "b"))
	wantShown(t, "it grew", f.View, "live text:ab")
	longest := strings.Repeat("i", idBound)
	f = newFeed()
	f.send(begins(longest), starts(longest, 0, "a"), grows(longest+"i", 0, "x"), starts(longest+"i", 0, "x"))
	wantShown(t, "a message with a longer ID", f.View, "live text:a")
	f.send(whole(1, longest+"i", "", "x"))
	wantShown(t, "all of it", f.View, "live text:x")
}
