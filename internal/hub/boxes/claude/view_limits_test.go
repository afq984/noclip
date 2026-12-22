package claude

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

// A crafted output can hold many messages with one ID, or blocks that are dear
// to compare. All of them show, and only the first few can be replaced.
func TestViewCrafted(t *testing.T) {
	for i, want := range map[int]int{0: 20, 7: 20, 8: 21, 19: 21} { // the row, and those that it doesn't replace
		g := newFeed()
		for i := range 20 {
			g.send(userRow(uuid(1), "", piece{text: fmt.Sprint("a", i)}))
		}
		g.refresh(t, userRow(uuid(1), "", piece{text: fmt.Sprint("a", i)}))
		if n := len(g.Items()); n != want {
			t.Errorf("%d messages with the row of number %d, want %d", n, i, want)
		}
	}
	nested, err := transcript.Decode([]byte(`{"type":"user","message":{"content":[` + strings.Repeat(`{"a":`, 200) + `"` + strings.Repeat("x", mib) + `"` + strings.Repeat("}", 200) + `]}}`))
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	new(Row).link(nested)
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > mib/2 {
		t.Errorf("%d bytes to compare a nested block", n)
	}
}

func heap() int {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC() // empties what a sync.Pool kept through the first
	runtime.ReadMemStats(&m)
	return int(m.HeapAlloc)
}

// Held is never less than what live messages take, and falls when rows replace
// them. Lines of one letter keep the most, 338 bytes a value. But they aren't
// here, as the race detector rounds each tiny string up to 16 bytes.
func TestViewHeld(t *testing.T) {
	agent := func(id int, content string) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"id":"m","content":[%s]}}`+"\n", uuid(id), content)
	}
	for name, frame := range map[string]func(id int) string{
		"small prompts": func(id int) string { return userRow(uuid(id), "", piece{text: "yes"}) },
		"long prompts":  func(id int) string { return userRow(uuid(id), "", piece{text: strings.Repeat("a word ", 20000)}) },
		"letters":       func(id int) string { return userRow(uuid(id), "", piece{text: strings.Repeat("a", mib)}) },
		"many texts":    func(id int) string { return userRow(uuid(id), "", slices.Repeat([]piece{{text: "a"}}, 2000)...) },
		"tiny blocks":   func(id int) string { return agent(id, "0"+strings.Repeat(",0", 100000)) },
		"texts":         func(id int) string { return agent(id, `{"type":"text"}`+strings.Repeat(`,{"type":"text"}`, 20000)) },
		"calls": func(id int) string {
			return agent(id, `{"type":"tool_use"}`+strings.Repeat(`,{"type":"tool_use"}`, 20000))
		},
		"a file of lines": func(id int) string {
			return agent(id, `{"type":"tool_use","name":"Edit","input":{"old_string":"`+strings.Repeat(`\n`, 9000)+`"}}`)
		},
	} {
		f, n := newFeed(), 20
		if size := len(frame(0)); size < 40000 { // to stand out from the noise
			n = 200 + 4000000/size
		}
		before := heap()
		for i := range n {
			f.send(frame(i))
		}
		kept, held := heap()-before, f.Held()
		t.Logf("%s: %d KiB kept, %d KiB held", name, kept>>10, held>>10)
		if held < kept-4*mib { // other tests' garbage is a few MiB
			t.Errorf("%s: %d bytes held, but %d kept", name, held, kept)
		}
		f.refresh(t, frame(0))
		if now := f.Held(); now >= held {
			t.Errorf("%s: %d held after a row, before it %d", name, now, held)
		}
	}
}

// One turn can write more than a window holds. Refreshing each time Held has
// risen by 4 MiB finds all its rows. Refreshing only at its end doesn't.
func TestViewLongTurn(t *testing.T) {
	for _, during := range []bool{true, false} {
		f, last, refreshes := newFeed(), 0, 0
		var file strings.Builder
		for i := range 2000 {
			row := userRow(uuid(i), `,"pad":[`+strings.Repeat("0,", 90)+"0]", piece{text: fmt.Sprint("m", i)})
			f.send(row)
			file.WriteString(row)
			if during && f.Held() > last+4*mib {
				f.refresh(t, file.String())
				last = f.Held()
				refreshes++
			}
		}
		if waiting, _ := f.refresh(t, file.String()); waiting == during {
			t.Errorf("refreshed %d times during the turn: waiting %t", refreshes, waiting)
		}
	}
}
