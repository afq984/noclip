package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript/conv"
)

func quoted(v any) string { b, _ := json.Marshal(v); return string(b) }

func uuid(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012x", n) }

// piece is one block of a prompt: a text, or an image of size bytes.
type piece struct {
	text string
	size int
}

func (p piece) line() string {
	if p.size > 0 {
		return fmt.Sprint("image ", (p.size+2)/100)
	}
	return strings.TrimRight(p.text, "\n")
}

func contentOf(pieces ...piece) string {
	content := []any{}
	for _, p := range pieces {
		if p.size > 0 {
			content = append(content, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": "image/png", "data": strings.Repeat("A", p.size/3*4)}})
		} else {
			content = append(content, map[string]string{"type": "text", "text": p.text})
		}
	}
	return quoted(content)
}

// userRow is an echo or a file row. extra is more of its JSON fields.
func userRow(id, extra string, pieces ...piece) string {
	return `{"type":"user","uuid":` + quoted(id) + extra + `,"message":{"role":"user","content":` + contentOf(pieces...) + "}}\n"
}

// feed gives a view the frames of one child, and its file.
type feed struct {
	*View
	child    any
	end      int64
	file     rowFile
	*readers // if any, they look after each step
}

func newFeed() *feed { return &feed{View: NewView(), child: "child"} }

func (f *feed) send(frames ...string) (added bool) {
	for _, s := range frames {
		var typ struct{ Type string }
		json.Unmarshal([]byte(s), &typ)
		f.end += int64(len(s))
		added = f.Live(f.child, Live{End: f.end, Type: typ.Type, Frame: []byte(s)})
		if f.readers != nil {
			f.look("after " + s)
		}
	}
	return added
}

func (f *feed) refresh(t *testing.T, data string) (waiting, unfinished bool) {
	t.Helper()
	f.file.data = data
	waiting, unfinished, err := f.Refresh(t.Context(), f.file.read)
	if err != nil {
		t.Fatal(err)
	}
	if f.readers != nil {
		f.look("after a row")
	}
	return waiting, unfinished
}

// screen is what the user sees of the prompts: each line, and each image by its size.
func (f *feed) screen() (out []string) {
	for _, r := range f.Items() {
		for _, e := range r.Events {
			if e.User != nil {
				out = append(out, strings.FieldsFunc(e.User.Text, func(r rune) bool { return r == '\n' })...)
				for _, m := range e.User.Images {
					out = append(out, fmt.Sprint("image ", (m.Bytes+2)/100))
				}
			}
		}
	}
	return out
}

// shown is a view as text: whether each message is live or from the file, and
// what it says. It points out an Off that isn't unique, or that its events don't have.
func shown(v *View) []string {
	var out []string
	offs := map[int64]bool{}
	for _, x := range v.Items() {
		s := "file"
		if x.Off < 0 {
			s = "live"
		}
		if offs[x.Off] {
			s = fmt.Sprint("again at ", x.Off)
		}
		offs[x.Off] = true
		for _, e := range x.Events {
			if e.Thinking != nil && e.Thinking.Hidden {
				s += " hidden"
			}
			s += " " + string(e.Kind) + ":"
			switch {
			case e.User != nil:
				s += e.User.Text + strings.Repeat("+image", len(e.User.Images))
			case e.Text != nil:
				s += e.Text.Text
			case e.Thinking != nil:
				s += e.Thinking.Text
			case e.Call != nil:
				s += e.Call.Name
			case e.Result != nil:
				s += e.Result.Text
			case e.Notice != nil:
				s += e.Notice.Code
			case e.Unknown != nil:
				s += e.Unknown.Type
			}
			if e.ID.Off != x.Off {
				s += fmt.Sprint(" with ID ", e.ID, " at ", x.Off)
			}
		}
		out = append(out, s)
	}
	return out
}

func wantShown(t *testing.T, what string, v *View, want ...string) {
	t.Helper()
	wantShownLate(t, what, v, false, want...)
}

// wantShownLate checks a view that can have joined a message partway. Then it
// may also say so, which TestViewJoinsLate checks.
func wantShownLate(t *testing.T, what string, v *View, late bool, want ...string) {
	t.Helper()
	got := slices.DeleteFunc(shown(v), func(s string) bool { return late && s == "live notice:joined-late" })
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Which row replaces which live message, for IDs and content in each form.
func TestViewTakes(t *testing.T) {
	const a, b, c = 1, 2, 3
	x, y, photo := piece{text: "x"}, piece{text: "y"}, piece{size: 300}
	merged := func(ids ...any) string { return `,"mergedSendUuids":` + quoted(ids) }
	attached := func(source int, content string) string {
		return fmt.Sprintf(`{"type":"attachment","uuid":%q,"attachment":{"type":"queued_command","source_uuid":%q,"prompt":%s}}`+"\n", uuid(90), uuid(source), content)
	}
	assistant := func(id int, extra, text string) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":%q%s,"message":{"id":"m","content":[{"type":"text","text":%q}]}}`+"\n", uuid(id), extra, text)
	}
	result := func(id int, text string) string {
		return fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"content":[{"type":"tool_result","tool_use_id":"t","content":%q}]}}`+"\n", uuid(id), text)
	}
	both := fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"content":[{"type":"text","text":"x"},{"type":"tool_result","tool_use_id":"t","content":"r"}]}}`+"\n", uuid(a))
	plain := func(id int, text string) string {
		return fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"content":%q}}`+"\n", uuid(id), text)
	}
	with := func(data string) string {
		return fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"content":[{"type":"text","text":"x"},{"type":"document","source":{"type":"base64","data":%q}}]}}`+"\n", uuid(a), data)
	}
	bare := func(url string) string {
		return strings.NewReplacer("document", "image", `"data"`, `"url"`).Replace(with(url))
	}
	posing := strings.Replace(userRow(uuid(a), "", y), "}]", `},{"type":"text x"}]`, 1)
	for name, test := range map[string]struct {
		live, file string
		want       []string
	}{
		"its own row":                      {userRow(uuid(a), "", x, photo), userRow(uuid(a), "", x, photo), []string{"file user:x+image"}},
		"a string and a block":             {plain(a, "x"), userRow(uuid(a), "", x), []string{"file user:x"}},
		"a block and a string":             {userRow(uuid(a), "", x), plain(a, "x\n"), []string{"file user:x\n"}},
		"another text":                     {userRow(uuid(a), "", x), userRow(uuid(a), "", y), []string{"live user:x", "file user:y"}},
		"part of the text":                 {userRow(uuid(a), "", x), plain(a, "xx"), []string{"live user:x", "file user:xx"}},
		"another image":                    {userRow(uuid(a), "", photo), userRow(uuid(a), "", piece{size: 303}), []string{"live user:+image", "file user:+image"}},
		"an image's data as text":          {userRow(uuid(a), "", photo), plain(a, strings.Repeat("A", 400)), []string{"live user:+image", "file user:" + strings.Repeat("A", 400)}},
		"another ID":                       {userRow(uuid(a), "", x), userRow(uuid(b), "", x), []string{"file user:x", "live user:x"}},
		"no valid ID":                      {userRow("a", "", x), userRow("a", "", x), []string{"file user:x", "live user:x"}},
		"joined a turn":                    {userRow(uuid(a), "", x), attached(a, contentOf(x)), []string{"file user:x"}},
		"joined it with another text":      {userRow(uuid(a), "", x), attached(a, contentOf(y)), []string{"live user:x", "file user:y"}},
		"an attachment's own ID":           {userRow(uuid(90), "", x), attached(a, contentOf(x)), []string{"file user:x", "live user:x"}},
		"source_uuid on a prompt":          {userRow(uuid(a), "", x), userRow(uuid(b), `,"attachment":{"source_uuid":"`+uuid(a)+`"}`, x), []string{"file user:x", "live user:x"}},
		"two joined":                       {userRow(uuid(a), "", x) + userRow(uuid(b), "", x, y), userRow(uuid(b), merged(uuid(a)), x, y), []string{"file user:x\ny"}},
		"two joined, seen apart":           {userRow(uuid(a), "", x) + userRow(uuid(b), "", y), userRow(uuid(b), merged(uuid(a)), x, y), []string{"file user:x\ny"}},
		"three joined, one ID damaged":     {userRow(uuid(a), "", x) + userRow(uuid(b), "", photo), userRow(uuid(c), merged(uuid(a), 7, "b", uuid(a), uuid(b)), x, photo, y), []string{"file user:x\ny+image"}},
		"joined, not in the list's order":  {userRow(uuid(a), "", x) + userRow(uuid(b), "", y), userRow(uuid(c), merged(uuid(b), uuid(a)), x, y, photo), []string{"live user:x", "file user:x\ny+image"}},
		"joined, but not there":            {userRow(uuid(a), "", x) + userRow(uuid(b), "", y), userRow(uuid(b), merged(uuid(a)), y), []string{"live user:x", "file user:y"}},
		"joined, only the last one's text": {userRow(uuid(a), "", x) + userRow(uuid(b), "", x), userRow(uuid(b), merged(uuid(a)), x), []string{"live user:x", "file user:x"}},
		"joined twice":                     {userRow(uuid(a), "", x) + userRow(uuid(b), "", x), userRow(uuid(c), merged(uuid(a), uuid(b)), x, y), []string{"live user:x", "file user:x\ny"}},
		"joined around another":            {userRow(uuid(a), "", x) + userRow(uuid(b), "", photo, y), userRow(uuid(b), merged(uuid(a)), photo, x, y), []string{"file user:x\ny+image"}},
		"listed twice":                     {userRow(uuid(a), "", x) + userRow(uuid(b), "", x, y), userRow(uuid(b), merged(uuid(a), uuid(a)), x, x, y), []string{"file user:x\nx\ny"}},
		"another document":                 {with("1"), with("2"), []string{"live user:x", "file user:x"}},
		// noclip sends no documents, so they aren't compared: it could cost a crafted row seconds.
		"the same document":                {with("1"), with("1"), []string{"live user:x", "file user:x"}},
		"two images without their data":    {bare("1"), bare("2"), []string{"live user:x+image", "file user:x+image"}},
		"a block posing as a text":         {userRow(uuid(a), "", y, piece{text: "x 0"}), posing, []string{"live user:y\nx 0", "file user:y"}},
		"a listed result":                  {result(a, "r"), userRow(uuid(b), merged(uuid(a)), y), []string{"live result:r", "file user:y"}},
		"two echoes, one in the row":       {userRow(uuid(a), "", x) + userRow(uuid(a), "", y), userRow(uuid(b), merged(uuid(a)), x, y), []string{"live user:y", "file user:x\ny"}},
		"a list on the agent's row":        {userRow(uuid(a), "", x), assistant(b, merged(uuid(a)), "x"), []string{"file text:x", "live user:x"}},
		"a prompt's ID on the agent's row": {userRow(uuid(a), "", x), assistant(a, "", "x"), []string{"live user:x", "file text:x"}},
		"the agent's text":                 {assistant(a, "", "x"), assistant(a, "", "x"), []string{"file text:x"}},
		"a tool's result":                  {result(a, "x"), result(a, "x, but longer"), []string{"file result:x, but longer"}},
		"a result, then with a text":       {result(a, "r"), both, []string{"file user:x result:r"}},
		"a prompt with a result":           {both, userRow(uuid(a), "", x), []string{"live user:x result:r", "file user:x"}},
		"a row that shows nothing":         {userRow(uuid(a), "", x), userRow(uuid(a), `,"isMeta":true`, x), []string{"live user:x"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeed()
			f.send(strings.SplitAfter(strings.TrimSuffix(test.live, "\n"), "\n")...)
			waiting, _ := f.refresh(t, test.file)
			wantShown(t, "live first", f.View, test.want...)
			live := slices.DeleteFunc(slices.Clone(test.want), func(s string) bool { return strings.HasPrefix(s, "file") })
			if waiting != (len(live) > 0) {
				t.Errorf("waiting: %t", waiting)
			}
			// With the row first, the same shows, and a live message goes before its row at the latest.
			f = newFeed()
			f.refresh(t, test.file)
			f.send(strings.SplitAfter(strings.TrimSuffix(test.live, "\n"), "\n")...)
			got := shown(f.View)
			slices.Sort(got)
			slices.Sort(test.want)
			if !slices.Equal(got, test.want) {
				t.Errorf("row first: %q, want %q", got, test.want)
			}
		})
	}
}

// What a live item adds, and what it doesn't.
func TestViewLiveItems(t *testing.T) {
	f, x := newFeed(), piece{text: "x"}
	for _, step := range []struct {
		name, frame string
		added       bool
	}{
		{"a prompt", userRow(uuid(1), "", x), true},
		{"the same again", userRow(uuid(1), "", x), false},
		{"with a new line", userRow(uuid(1), "", piece{text: "x\n"}), false},
		{"with other content", userRow(uuid(1), "", x, x), true},
		{"a subagent's", userRow(uuid(2), `,"parent_tool_use_id":"t"`, x), false},
		{"the CLI's own text", userRow(uuid(3), `,"isSynthetic":true`, x), false},
		{"an empty one", userRow(uuid(4), ""), false},
		{"a piece of no message", `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text","text":"x"}}}` + "\n", false},
		{"a list", `{"type":"system","subtype":"init","user_message_uuids":["` + uuid(1) + `"]}` + "\n", false},
		{"a result", `{"type":"result","subtype":"success"}` + "\n", false},
		{"broken JSON", `{"type":"user"` + "\n", false},
		{"as large as can be", strings.Replace(userRow(uuid(7), `,"pad":" "`, piece{text: "y"}), " ", strings.Repeat(" ", 16*valueBound-1), 1), true},
		{"too large", userRow(uuid(5), "", piece{text: strings.Repeat(" ", 16*valueBound+16)}), true},
		{"too large, but no message", `{"type":"system","a":"` + strings.Repeat(" ", 16*valueBound+16) + `"}` + "\n", false},
	} {
		if added := f.send(step.frame); added != step.added {
			t.Errorf("%s: added %t", step.name, added)
		}
	}
	want := []string{"live user:x", "live user:x\nx", "live user:y", "live notice:row-too-large"}
	wantShown(t, "live items", f.View, want...)
	late := []byte(userRow(uuid(6), "", x))
	if f.Live("child", Live{End: f.end, Type: "user", Frame: late}) || f.Live("child", Live{End: f.end + 1, Type: "user", Frame: late, Unrecognized: true}) {
		t.Error("an old item or an unrecognized one was added")
	}
	wantShown(t, "after an old item", f.View, want...)
	if !f.Live("another", Live{End: 1, Type: "user", Frame: late}) {
		t.Error("another child's first item wasn't added")
	}
	wantShown(t, "after another child's", f.View, append(want, "live user:x")...)
}

// A read can take long, and the view goes on without it. When it fails, what
// was there stays. What a row held before doesn't come back when it's gone.
func TestViewRefresh(t *testing.T) {
	f, a, b := newFeed(), userRow(uuid(1), "", piece{text: "a"}), userRow(uuid(2), "", piece{text: "b"})
	f.send(a)
	f.refresh(t, a)
	reading, finish, done := make(chan bool), make(chan bool), make(chan error)
	broken := errors.New("broken")
	go func() {
		_, _, err := f.Refresh(t.Context(), func(int64, int64) (Range, error) {
			reading <- true
			<-finish
			return Range{}, broken
		})
		done <- err
	}()
	<-reading
	f.send(b)
	wantShown(t, "during a read", f.View, "file user:a", "live user:b")
	finish <- true
	if err := <-done; err != broken {
		t.Fatalf("error %v", err)
	}
	wantShown(t, "after it failed", f.View, "file user:a", "live user:b")
	if waiting, unfinished := f.refresh(t, a+b[:9]); !waiting || !unfinished {
		t.Errorf("an unfinished row: waiting %t, unfinished %t", waiting, unfinished)
	}
	if waiting, unfinished := f.refresh(t, a+b); waiting || unfinished {
		t.Errorf("a finished row: waiting %t, unfinished %t", waiting, unfinished)
	}
	wantShown(t, "the row", f.View, "file user:a", "file user:b")
	f.refresh(t, b)
	wantShown(t, "another file", f.View, "file user:b")
	f.refresh(t, "")
	wantShown(t, "an empty file", f.View)
	f.send(a)
	wantShown(t, "a known message again", f.View)

	// A row can change in place. What it had taken over doesn't come back, and takes no memory.
	f = newFeed()
	f.send(a, b)
	joined := userRow(uuid(2), `,"mergedSendUuids":`+quoted([]string{uuid(1)}), piece{text: "a"}, piece{text: "b"})
	f.refresh(t, joined)
	wantShown(t, "both in a row", f.View, "file user:a\nb")
	f.refresh(t, strings.Replace(joined, `"b"`, `"c"`, 1))
	wantShown(t, "b changed", f.View, "file user:a\nc")
	f.refresh(t, strings.Replace(joined, `"a"`, `"c"`, 1))
	wantShown(t, "a changed", f.View, "file user:c\nb")
	if f.live[0].Events != nil || f.live[1].Events != nil {
		t.Error("a replaced message keeps its content")
	}

	// Live items and showing the view go on beside a refresh, and refreshes wait for each other.
	for range 2 {
		go func() {
			for range 50 {
				f.Refresh(t.Context(), func(int64, int64) (Range, error) { return Range{ID: "1"}, nil })
			}
			done <- nil
		}()
	}
	for i := range 50 {
		f.send(userRow(uuid(i+100), "", piece{text: "more"}))
		f.Items()
		f.Since(int64(i))
		f.Held()
	}
	<-done
	<-done
	if n := len(f.Items()); n != 50 { // the file is empty now
		t.Errorf("%d messages, want 50", n)
	}

	// A row that another file doesn't have places nothing any more.
	f, c := newFeed(), userRow(uuid(3), "", piece{text: "c"})
	f.send(c, a)
	f.refresh(t, a+b)
	wantShown(t, "waiting before a", f.View, "live user:c", "file user:a", "file user:b")
	f.refresh(t, strings.Replace(a+b, uuid(1), uuid(4), 1))
	wantShown(t, "without a", f.View, "file user:a", "file user:b", "live user:c")

	// All of a file that didn't exist before is new, however long it is.
	f = newFeed()
	missing := func(int64, int64) (Range, error) { return Range{}, nil }
	if _, _, err := f.Refresh(t.Context(), missing); err != ErrNoFile {
		t.Fatalf("error %v", err)
	}
	f.refresh(t, a+fileRow("long", 2*mib)+b)
	wantShown(t, "a new file", f.View, "file user:a", "file user:long", "file user:b")
}

// Prompts that start together show once from the echo on that repeats them, and
// the row changes nothing then. What the echo doesn't repeat stays.
func TestViewJoinedEcho(t *testing.T) {
	alone := func(id int, s string) string { return userRow(uuid(id), "", piece{text: s}) }
	all := func(extra string, texts ...string) string {
		var blocks []piece
		for i, s := range texts {
			if i < len(texts)-1 {
				s += "\n"
			}
			blocks = append(blocks, piece{text: s})
		}
		return userRow(uuid(3), extra, blocks...)
	}
	for _, test := range []struct {
		name string
		live []string
		want []string
	}{
		{"three", []string{alone(1, "a"), alone(2, "b"), all("", "a", "b", "c")}, []string{"live user:a\n\nb\n\nc"}},
		{"the same text", []string{alone(1, "a"), alone(2, "a"), all("", "a", "a", "a")}, []string{"live user:a\n\na\n\na"}},
		{"one more before them", []string{alone(4, "x"), alone(1, "a"), all("", "a", "c")}, []string{"live user:x", "live user:a\n\nc"}},
		{"the first echo was missed", []string{alone(2, "b"), all("", "a", "b", "c")}, []string{"live user:b", "live user:a\n\nb\n\nc"}},
		{"another text", []string{alone(1, "a"), alone(2, "x"), all("", "a", "b", "c")}, []string{"live user:a", "live user:x", "live user:a\n\nb\n\nc"}},
		{"another order", []string{alone(2, "b"), alone(1, "a"), all("", "a", "b", "c")}, []string{"live user:b", "live user:a", "live user:a\n\nb\n\nc"}},
	} {
		f := newFeed()
		f.readers = follow(t, f.View)
		f.send(test.live...)
		wantShown(t, test.name, f.View, test.want...)
	}

	f := newFeed()
	f.send(alone(1, "a"), alone(2, "b"), all("", "a", "b", "c"))
	before, count := f.Since(0)
	f.refresh(t, all(`,"mergedSendUuids":`+quoted([]string{uuid(1), uuid(2)}), "a", "b", "c"))
	wantShown(t, "the row", f.View, "file user:a\n\nb\n\nc")
	after, _ := f.Since(count)
	if after.Whole || len(after.Entries) != 1 || after.Entries[0].ID != before.Entries[0].ID || after.Entries[0].Events[0].UID != before.Entries[0].Events[0].UID {
		t.Errorf("the row came as %+v after %+v", after, before)
	}

	// Each prompt has the uid of its own echo, from the joined echo on.
	own := []string{UID(uuid(1)) + ":0", UID(uuid(2)) + ":0", UID(uuid(3)) + ":0"}
	uids := func(e conv.Entry) (out []string) {
		for _, part := range e.Events[0].User.Parts {
			out = append(out, part.UID)
		}
		return out
	}
	if a, b := uids(before.Entries[0]), uids(after.Entries[0]); !slices.Equal(a, own) || !slices.Equal(b, own) {
		t.Errorf("the prompts have the uids %q and then %q, want %q", a, b, own)
	}
	// Also if the row gets a new entry, as the file has another order.
	f = newFeed()
	f.send(alone(1, "a"), alone(2, "b"), all("", "a", "b", "c"), alone(4, "d"))
	before, _ = f.Since(0)
	f.refresh(t, alone(4, "d")+all(`,"mergedSendUuids":`+quoted([]string{uuid(1), uuid(2)}), "a", "b", "c"))
	after, _ = f.Since(0)
	if a, b := uids(before.Entries[0]), uids(after.Entries[1]); !slices.Equal(a, own) || !slices.Equal(b, own) || before.Entries[0].ID == after.Entries[1].ID {
		t.Errorf("in another order they have the uids %q and then %q, want %q", a, b, own)
	}
}

// 1,800 prompts, one with an image, start together. Every echo but the last
// comes alone, then one repeats them all, and one row replaces the lot. A
// crafted row with many equal blocks can't hold the view for long.
func TestViewTogether(t *testing.T) {
	const last = 1800
	f := newFeed()
	var all []piece
	var merged []any
	for i := 1; i <= last; i++ {
		own := []piece{{text: fmt.Sprint("prompt ", i)}}
		if i == 7 {
			own = append(own, piece{size: 300})
		}
		if i < last {
			f.send(userRow(uuid(i), "", own...))
			merged = append(merged, uuid(i))
			own[0].text += "\n"
		}
		all = append(all, own...)
	}
	f.send(userRow(uuid(last), "", all...))
	if got := len(f.Items()); got != last {
		t.Fatalf("%d live messages, want %d", got, last)
	}
	row := userRow(uuid(last), `,"mergedSendUuids":`+quoted(append(merged, uuid(3), "", 7)), all...)
	f.refresh(t, row)
	if got := shown(f.View); len(got) != 1 || !strings.HasPrefix(got[0], "file user:prompt 1\n") {
		t.Fatalf("%d messages, first %.99q", len(got), got[0])
	}

	v, blocks, ids := NewView(), slices.Repeat([]digest{{1}}, 13000), []string{}
	for i := range 2000 {
		ids = append(ids, uuid(i))
		v.known[uuid(i)] = []*liveMessage{{Row: Row{blocks: append(blocks[:6500:6500], digest{2})}}}
	}
	v.window.Rows, v.dirty = []Row{{blocks: blocks, merged: ids}, {blocks: blocks, merged: ids}}, true
	start := time.Now()
	v.settle()
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("%v for a crafted list", took)
	}
}
