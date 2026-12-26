package transcript

import "testing"

func TestGuard(tst *testing.T) {
	read := func(fail bool) (got []Event) {
		defer Guard(&got, nil, 7)
		if fail {
			_ = got[0]
		}
		return []Event{{Kind: "text"}}
	}
	if got := read(false); len(got) != 1 || got[0].Kind != "text" {
		tst.Error(got)
	}
	if got := read(true); len(got) != 1 || got[0].Unknown == nil || got[0].ID != (EventID{7, 0}) {
		tst.Error(got)
	}
}
