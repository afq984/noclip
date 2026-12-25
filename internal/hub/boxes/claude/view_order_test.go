package claude

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
)

// message is one message of a recorded run: its text, and the frame that
// holds all of it.
type message struct {
	text  string
	whole int
	early string         // the first of the prompts in it, which was also echoed alone
	lone  int            // the frame of that echo
	start int            // the first frame of its block, if it streams
	parts map[int]string // the block's text as of each piece
}

// recorded are two runs of the pinned CLI, with the rows it wrote to their
// session files.
var recorded = []struct {
	name     string
	rows     [2]int
	frames   int
	messages []message
}{
	{"busy-tool", [2]int{0, 5}, 28, []message{
		{text: "user:@slowbash:sleep_2;echo_A", whole: 6},
		{text: "call:Bash", start: 8, whole: 10, parts: map[int]string{8: "Bash"}},
		{text: "result:A", whole: 15},
		{text: "user:second prompt", whole: 16},
		{text: "text:after tool: A | with text: separate conversation turn. Address the message above as you continue this turn.", start: 20, whole: 22,
			parts: map[int]string{20: "", 21: "after tool: A | with text: separate conversation turn. Address the message above as you continue this turn."}},
	}},
	{"merge", [2]int{5, 9}, 40, []message{
		{text: "user:@slow:2", whole: 6},
		{text: "text:slow start more more more more more more more", start: 8, whole: 19, parts: map[int]string{8: "", 9: "slow start",
			10: "slow start more", 13: "slow start more more", 14: "slow start more more more", 15: "slow start more more more more",
			16: "slow start more more more more more", 17: "slow start more more more more more more", 18: "slow start more more more more more more more"}},
		{text: "user:queued B\n\nqueued C", whole: 30, early: "user:queued B", lone: 25},
		{text: "text:ok queued B\n\nqueued C", start: 32, whole: 34, parts: map[int]string{32: "", 33: "ok queued B\n\nqueued C"}},
	}},
}

// expect is what a view shows of messages: the first filed from the file,
// the rest from the frames in (from, to].
func expect(messages []message, filed, from, to int) (out []string) {
	for i, m := range messages {
		if i < filed {
			out = append(out, "file "+m.text)
			continue
		}
		if from < m.lone && m.lone <= to && to < m.whole {
			out = append(out, "live "+m.early)
		}
		if from < m.whole && m.whole <= to {
			out = append(out, "live "+m.text)
		}
		if m.start > from && m.start <= to && to < m.whole {
			at := to
			for m.parts[at] == "" && at > m.start {
				at--
			}
			kind, _, _ := strings.Cut(m.text, ":")
			out = append(out, "live "+kind+":"+m.parts[at])
		}
	}
	return out
}

// liveOf decodes a recorded run: its live items, by the number of the line
// each came from, counted from 1.
func liveOf(t *testing.T, name string) map[int]Live {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	_, session, _ := bytes.Cut(b, []byte(`"session_id":"`))
	out, err := Decode(Input{Session: string(session[:len(uuid(0))]), Stdout: b})
	if err != nil || len(out.Faults) > 0 || out.Stdout != int64(len(b)) {
		t.Fatalf("decoding: %v %+v", err, out.Faults)
	}
	live := map[int]Live{}
	for _, l := range out.Live {
		live[bytes.Count(b[:l.End], []byte("\n"))] = l
	}
	return live
}

// Two recorded runs, against the rows the CLI wrote for them. The hub may
// restart after any frame, and the file may be behind the frames or ahead of
// them. Each message shows once, in order, and from the file as soon as it has
// it. A prompt echoed alone and again with the next goes over to that.
func TestViewRecorded(t *testing.T) {
	b, err := os.ReadFile("../../../transcript/testdata/recorded/claude/stream-json.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range recorded {
		live, rows := liveOf(t, run.name), bytes.SplitAfter(b, []byte("\n"))[run.rows[0]:run.rows[1]]
		if len(rows) != len(run.messages) {
			t.Fatalf("%s: %d rows for %d messages", run.name, len(rows), len(run.messages))
		}
		// play takes steps, each the next frame (true) or the next row, after
		// a restart that lost the first from frames.
		play := func(what string, from int, steps []bool) {
			t.Helper()
			f := newFeed()
			f.readers = follow(t, f.View)
			to, filed, data := from, 0, ""
			for _, frame := range steps {
				if frame {
					to++
					if l, ok := live[to]; ok {
						f.Live("child", l)
						f.look(what)
					}
				} else {
					data += string(rows[filed])
					filed++
					f.refresh(t, data)
				}
				wantShownLate(t, fmt.Sprintf("%s %s: frames %d to %d, %d rows", run.name, what, from+1, to, filed), f.View, from > 0, expect(run.messages, filed, from, to)...)
			}
		}
		for from := range run.frames {
			frames, reads := slices.Repeat([]bool{true}, run.frames-from), make([]bool, len(rows))
			for lag := range frames { // The file lags, then arrives, then the rest streams.
				play("lagging file", from, slices.Concat(frames[:lag+1], reads, frames[lag+1:]))
			}
			for ahead := range reads { // The file is ahead of the frames.
				play("late frames", from, slices.Concat(reads[:ahead+1], frames, reads[ahead+1:]))
			}
		}
		rnd := rand.New(rand.NewPCG(7, 332))
		for i := range 100 {
			steps := append(slices.Repeat([]bool{true}, run.frames), make([]bool, len(rows))...)
			rnd.Shuffle(len(steps), func(i, j int) { steps[i], steps[j] = steps[j], steps[i] })
			play(fmt.Sprintf("order %d", i), 0, steps)
		}
	}
}

func orders(steps []string) (out [][]string) {
	if len(steps) < 2 {
		return [][]string{steps}
	}
	for i := range steps {
		for _, rest := range orders(slices.Concat(steps[:i:i], steps[i+1:])) {
			out = append(out, append([]string{steps[i]}, rest...))
		}
	}
	return out
}

// changed is a block as Claude Code can change it in a joint echo and a row.
func (p piece) changed(how string) piece {
	switch {
	case how == "newline" && p.size == 0:
		p.text += "\n"
	case how == "shrunk" && p.size > 0:
		p.size -= 3
	case how == "unreadable" && p.size > 0:
		p = piece{text: "could not be processed"}
	}
	return p
}

// Prompts that start a turn together, in every order in which their early
// echoes, the joint echo and the row can arrive, with a restart of the hub at
// every point. The echo or the row may leave out the first prompt or half of
// it, and pictures and texts may be changed. The file may be cut, replaced or
// written again. What a view showed stays on screen, unless its row was cut
// away. As the CLI behaves, everything shows once in the end, but for a
// picture that it changed. The contents are drawn at random.
func TestViewTakeover(t *testing.T) {
	text := func(s string) piece { return piece{text: s} }
	image := func(n int) piece { return piece{size: 300 * n} }
	contents := [][][]piece{
		{{text("a")}, {image(1)}, {text("yes")}, {text("a"), image(1)}},
		{{text("b")}, {text("b"), text("b2")}, {text("yes")}, {text("yes"), text("b")}, {image(2)}, {image(2), text("b")}},
		{{text("c")}, {text("yes")}, {image(3), text("c")}},
	}
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 3))
	runs, once := 0, 0
	session := func(n int, order []string, restart int, asCLI bool) {
		var prompts [][]piece
		var merged []string
		for i := range n {
			prompts = append(prompts, contents[i][rnd.IntN(len(contents[i]))])
			merged = append(merged, uuid(i+1))
		}
		how := []string{"kept", "newline", "shrunk", "unreadable"}[rnd.IntN(4)]
		whole := func(part int) (out []piece) { // 0 is all, 1 without the first prompt, 2 with half of it
			for i, p := range prompts {
				if i == 0 {
					p = [][]piece{p, nil, p[:1]}[part]
				}
				for _, x := range p {
					out = append(out, x.changed(how))
				}
			}
			return out
		}
		echoPart, rowPart, extra := rnd.IntN(3), rnd.IntN(3), `,"mergedSendUuids":`+quoted(merged[:n-1])
		if rnd.IntN(4) == 0 {
			extra = ""
		}
		plan, changes := slices.Clone(order[restart:]), rnd.IntN(3) == 0
		if asCLI {
			echoPart, rowPart, extra, changes = 0, 0, `,"mergedSendUuids":`+quoted(merged[:n-1]), false
		}
		row, echo := userRow(uuid(n), extra, whole(rowPart)...), whole(echoPart)
		f := newFeed()
		f.readers = follow(t, f.View)
		if slices.Index(order, "row") < restart {
			f.refresh(t, row)
		}
		if changes {
			after := slices.Index(plan, "row") + 1
			change := [][]string{{"cut"}, {"replaced"}, {"cut", "row"}}[rnd.IntN(3)]
			plan = slices.Insert(plan, after+rnd.IntN(len(plan)-after+1), change...)
		}
		runs++
		var showed []piece
		went := map[string]bool{}
		for i, step := range plan {
			switch step {
			case "row":
				f.refresh(t, row)
				clear(went)
			case "cut", "replaced":
				had := f.screen()
				f.refresh(t, map[string]string{"replaced": userRow(uuid(99), "", text("z"))}[step])
				for _, s := range had {
					if !slices.Contains(f.screen(), s) && slices.ContainsFunc(whole(rowPart), func(p piece) bool { return p.line() == s }) {
						went[s] = true
					}
				}
			case "echo":
				f.send(userRow(uuid(n), "", echo...))
				showed = append(showed, echo...)
			default:
				k := int(step[0] - '0')
				f.send(userRow(uuid(k+1), "", prompts[k]...))
				showed = append(showed, prompts[k]...)
			}
			screen := f.screen()
			for _, p := range showed {
				if s := p.line(); !slices.Contains(screen, s) && !went[s] && !(p.size > 0 && slices.Contains(screen, "could not be processed")) {
					t.Fatalf("seed %d: %q lost: prompts %+v %s, echo %d, row %d %s: %q up to %d: %q", seed, s, prompts, how, echoPart, rowPart, extra, plan, i, screen)
				}
			}
		}
		if !asCLI || how == "shrunk" || how == "unreadable" {
			return
		}
		var want []string
		for _, p := range whole(0) {
			want = append(want, p.line())
		}
		got := f.screen()
		slices.Sort(want)
		slices.Sort(got)
		if once++; !slices.Equal(got, want) {
			t.Fatalf("seed %d: %+v %s after %q: %q, want %q", seed, prompts, how, plan, got, want)
		}
	}
	for _, test := range []struct {
		prompts int
		steps   []string
	}{
		{2, []string{"0", "echo", "row"}},
		{2, []string{"0", "1", "echo", "row"}}, // the last one echoed alone too
		{3, []string{"0", "1", "echo", "row"}},
		{3, []string{"0", "1", "2", "echo", "row"}},
	} {
		for _, order := range orders(test.steps) {
			for restart := range order {
				for range takeoverRuns {
					session(test.prompts, order, restart, false)
				}
				for range 5 * takeoverRuns {
					if len(order) == test.prompts+1 && slices.IsSorted(order) {
						session(test.prompts, order, restart, true)
					}
				}
			}
		}
	}
	t.Logf("%d runs, %d of them as the CLI behaves", runs, once)
}

const takeoverRuns = 10

// Messages of two children, some filed before they are seen live and some
// never, with a restart of the hub, repeats, and a window that slides down the
// file. In any order nothing is lost or shown twice, and waiting messages keep
// theirs. If the file has the live order, all of them are in it.
func TestViewOrder(t *testing.T) {
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 5))
	ordered := 0
	for range orderRuns {
		file := strings.Split("abcdef"[:2+rnd.IntN(5)], "")
		early := rnd.IntN(len(file) + 1)
		lead := slices.DeleteFunc(slices.Clone(file[:early]), func(string) bool { return rnd.IntN(5) == 0 })
		if rnd.IntN(10) < 3 { // repeats
			rnd.Shuffle(len(lead), func(i, j int) { lead[i], lead[j] = lead[j], lead[i] })
		}
		queues := [][]string{lead, file[early:], strings.Split("XYZ"[:1+rnd.IntN(3)], "")}
		var kinds []int
		for k, q := range queues {
			kinds = append(kinds, slices.Repeat([]int{k}, len(q))...)
		}
		rnd.Shuffle(len(kinds), func(i, j int) { kinds[i], kinds[j] = kinds[j], kinds[i] })
		var live []string
		for _, k := range kinds {
			live = append(live, queues[k][0])
			queues[k] = queues[k][1:]
		}
		second, restart, had := rnd.IntN(len(live)+1), 0, early
		if rnd.IntN(2) == 0 {
			restart = rnd.IntN(len(live) + 1)
			had = max(had, rnd.IntN(len(file)+1))
		}
		rows := func(n int) (out string) {
			for _, x := range file[:n] {
				out += userRow(uuid(int(x[0])), "", piece{text: x})
			}
			return out
		}
		f := newFeed()
		f.readers = follow(t, f.View)
		f.refresh(t, rows(had))
		var waiting []string
		for i, x := range live[restart:] {
			if f.child = "one"; restart+i >= second {
				f.child = "two"
			}
			f.send(userRow(uuid(int(x[0])), "", piece{text: x}))
			if x < "a" {
				waiting = append(waiting, x)
			}
		}
		f.refresh(t, rows(len(file)))
		shown := f.screen()
		filed := func(x string) bool { return x >= "a" }
		inOrder := slices.IsSorted(slices.DeleteFunc(slices.Clone(live), func(x string) bool { return !filed(x) }))
		if inOrder {
			ordered++
		}
		fail := func(what string) {
			t.Helper()
			t.Errorf("seed %d: %s: live %q from %d, file %q, shown %q", seed, what, live, restart, file, shown)
		}
		if got := slices.DeleteFunc(slices.Clone(shown), filed); !slices.Equal(got, waiting) || !slices.Equal(slices.DeleteFunc(slices.Clone(shown), func(x string) bool { return !filed(x) }), file) {
			fail("lost, twice or moved")
		}
		for i, x := range live[restart:] {
			for _, y := range live[restart+i+1:] {
				above := slices.Index(shown, y) < slices.Index(shown, x)
				if above && !filed(x) || above && inOrder {
					fail(y + " above " + x)
				}
			}
		}
		cut := 1 + rnd.IntN(len(file)-1)
		f.window.Rows, f.window.start, f.dirty = f.window.Rows[cut:], f.window.Rows[cut].Off, true
		wholes := f.all[0].wholes
		if f.look("after the window slid"); f.all[0].wholes != wholes {
			fail("a reader who had all got it again")
		}
		if !slices.Equal(f.screen(), slices.DeleteFunc(slices.Clone(shown), func(x string) bool { return slices.Contains(file[:cut], x) })) {
			fail("moved when the window slid")
		}
		f.send(userRow(uuid(1), "", piece{text: "new"}))
		if shown = f.screen(); shown[len(shown)-1] != "new" {
			fail("a new message isn't last")
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("%d of %d runs in the order of the file", ordered, orderRuns)
}

const orderRuns = 3000
