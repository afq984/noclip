package transcript

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// A list of messages counts up to 64 of them, and the rest costs no memory.
func TestChannelResultMessages(t *testing.T) {
	list := func(n int, rest string) string {
		var all []string
		for i := range n {
			all = append(all, fmt.Sprintf(`{"msg":"msg_%s%c%c","from":"owner"}`, strings.Repeat("a", 14), 'a'+i/26, 'a'+i%26))
		}
		return `{"messages":[` + strings.Join(all, ",") + rest + `]}`
	}
	for _, test := range []struct{ n, want int }{{1, 1}, {64, 64}, {65, 64}, {200, 64}} {
		r := ParseChannelResult(list(test.n, ""))
		if r == nil || len(r.Msgs) != test.want {
			t.Fatalf("%d messages gave %+v, want %d", test.n, r, test.want)
		}
		for i, m := range r.Msgs {
			if want := fmt.Sprintf("msg_%s%c%c", strings.Repeat("a", 14), 'a'+i/26, 'a'+i%26); m.Msg != want || m.By != "owner" || !m.Owner {
				t.Errorf("message %d is %+v, want %s", i, m, want)
			}
		}
	}
	long := list(1, strings.Repeat(",0", 1<<20))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	ParseChannelResult(long)
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > uint64(3*len(long)) {
		t.Errorf("%d bytes allocated for %d", n, len(long))
	}
}
