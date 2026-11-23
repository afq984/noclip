package agentwire

import "testing"

func TestAskDisplay(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{"one\rtwo\r\nthree\nfour\tend", "one\ntwo\nthree\nfour\tend"},
		{"report\u202egnp.sh\u200e\u200f\u061c\u2066\u2069", `report\u202egnp.sh\u200e\u200f\u061c\u2066\u2069`},
		{"\x00\x08\x1b\x7f\u0085\u009f", `␀␈␛␡\u0085\u009f`},
	} {
		if got := AskDisplay(tc.got); got != tc.want {
			t.Errorf("display of %q = %q, want %q", tc.got, got, tc.want)
		}
	}
}
