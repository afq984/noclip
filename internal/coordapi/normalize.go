package coordapi

func decompose(r rune, out *[]rune) {
	if r >= 0xac00 && r < 0xd7a4 {
		n := r - 0xac00
		*out = append(*out, 0x1100+n/588, 0x1161+(n%588)/28)
		if n%28 != 0 {
			*out = append(*out, 0x11a7+n%28)
		}
		return
	}
	if d, ok := decompositions[r]; ok {
		for _, v := range d {
			decompose(v, out)
		}
	} else {
		*out = append(*out, r)
	}
}
func compose(a, b rune) rune {
	if a >= 0x1100 && a < 0x1113 && b >= 0x1161 && b < 0x1176 {
		return 0xac00 + (a-0x1100)*588 + (b-0x1161)*28
	}
	if a >= 0xac00 && a < 0xd7a4 && (a-0xac00)%28 == 0 && b > 0x11a7 && b < 0x11c3 {
		return a + b - 0x11a7
	}
	return compositions[[2]rune{a, b}]
}
func nfc(s string) string {
	var d []rune
	for _, r := range s {
		decompose(r, &d)
	}
	for i := 1; i < len(d); i++ {
		for j := i; j > 0 && combiningClass[d[j]] != 0 && combiningClass[d[j-1]] > combiningClass[d[j]]; j-- {
			d[j], d[j-1] = d[j-1], d[j]
		}
	}
	out := make([]rune, 0, len(d))
	starter := -1
	last := 0
	for _, r := range d {
		cc := combiningClass[r]
		if starter >= 0 && (last == 0 || last < cc) {
			if c := compose(out[starter], r); c != 0 {
				out[starter] = c
				continue
			}
		}
		if cc == 0 {
			starter = len(out)
		}
		out = append(out, r)
		last = cc
	}
	return string(out)
}
