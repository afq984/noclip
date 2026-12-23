package transcript

import (
	"cmp"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"regexp"
	"strconv"
	"strings"
)

var genPattern = regexp.MustCompile(`^(?:[0-9a-f]{16})?$`)

func KeyHash(key string) uint32 { return crc32.ChecksumIEEE([]byte(key)) }
func hex32(v uint32) string     { return fmt.Sprintf("%08x", v) }
func hash(s string) (uint32, error) {
	if len(s) != 8 {
		return 0, fmt.Errorf("invalid hash")
	}
	n, e := strconv.ParseUint(s, 16, 32)
	return uint32(n), e
}
func number(s string) (int64, error) {
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || n < 0 {
		return 0, fmt.Errorf("invalid position")
	}
	return n, nil
}
func (p EventID) String() string { return fmt.Sprintf("%d:%d", p.Off, p.N) }
func (p EventID) Compare(other EventID) int {
	if p.Off != other.Off {
		return cmp.Compare(p.Off, other.Off)
	}
	return cmp.Compare(p.N, other.N)
}
func ParseID(s string) (EventID, error) {
	a := strings.Split(s, ":")
	if len(a) != 2 {
		return EventID{}, fmt.Errorf("invalid id")
	}
	o, e := number(a[0])
	if e != nil {
		return EventID{}, e
	}
	n, e := number(a[1])
	if e != nil || int64(int(n)) != n {
		return EventID{}, fmt.Errorf("invalid index")
	}
	return EventID{o, int(n)}, nil
}
func (p EventID) MarshalJSON() ([]byte, error) {
	if p.Off < 0 || p.N < 0 {
		return nil, fmt.Errorf("negative id")
	}
	return json.Marshal(p.String())
}
func (p *EventID) UnmarshalJSON(b []byte) error {
	var s string
	if e := json.Unmarshal(b, &s); e != nil {
		return e
	}
	v, e := ParseID(s)
	*p = v
	return e
}

type Pos struct {
	KeyH uint32
	Gen  string
	Off  int64
}

func (p Pos) String() string { return fmt.Sprintf("%08x:%s:%d", p.KeyH, p.Gen, p.Off) }
func ParsePos(s string) (Pos, error) {
	a := strings.Split(s, ":")
	if len(a) != 3 || !genPattern.MatchString(a[1]) {
		return Pos{}, fmt.Errorf("invalid pos")
	}
	h, e := hash(a[0])
	if e != nil {
		return Pos{}, e
	}
	o, e := number(a[2])
	return Pos{h, a[1], o}, e
}
func (p Pos) MarshalJSON() ([]byte, error) { return json.Marshal(p.String()) }
func (p *Pos) UnmarshalJSON(b []byte) error {
	var s string
	if e := json.Unmarshal(b, &s); e != nil {
		return e
	}
	v, e := ParsePos(s)
	*p = v
	return e
}

type Handle struct {
	Pos
	N     int
	Field string
}

func (h Handle) String() string { return fmt.Sprintf("%s:%d/%s", h.Pos, h.N, h.Field) }
func ParseHandle(s string) (Handle, error) {
	a := strings.Split(s, "/")
	if len(a) != 2 {
		return Handle{}, fmt.Errorf("invalid handle")
	}
	switch a[1] {
	case "text", "command", "prompt", "proposal", "approved", "said", "diff", "summary", "row":
	default:
		return Handle{}, fmt.Errorf("invalid field")
	}
	i := strings.LastIndex(a[0], ":")
	if i < 0 {
		return Handle{}, fmt.Errorf("invalid handle")
	}
	p, e := ParsePos(a[0][:i])
	if e != nil {
		return Handle{}, e
	}
	n, e := number(a[0][i+1:])
	if e != nil || int64(int(n)) != n {
		return Handle{}, fmt.Errorf("invalid index")
	}
	return Handle{p, int(n), a[1]}, nil
}

type Cursor struct {
	KeyH   uint32
	Gen    string
	PV     string
	Off    int64
	Anchor uint32
	// Legacy marks a well-formed cursor in the older seven-field c2 form
	// (c2:<keyh>:<gen>:<pv>:<rv>:<off>:<anchor>). It is accepted only so that a
	// read or watch can answer with a fresh tail and a version reset.
	Legacy bool
}

func (c Cursor) String() string {
	return fmt.Sprintf("c3:%08x:%s:%s:%d:%08x", c.KeyH, c.Gen, c.PV, c.Off, c.Anchor)
}
func ParseCursor(s string) (Cursor, error) {
	a := strings.Split(s, ":")
	legacy := len(a) == 7 && a[0] == "c2" && a[4] != ""
	if legacy {
		// Drop the fifth field; the rest matches the current form.
		a = append(a[:4:4], a[5:]...)
	} else if len(a) != 6 || a[0] != "c3" {
		return Cursor{}, fmt.Errorf("invalid cursor")
	}
	if !genPattern.MatchString(a[2]) || a[3] == "" {
		return Cursor{}, fmt.Errorf("invalid cursor")
	}
	h, e := hash(a[1])
	if e != nil {
		return Cursor{}, e
	}
	o, e := number(a[4])
	if e != nil {
		return Cursor{}, e
	}
	an, e := hash(a[5])
	if e != nil {
		return Cursor{}, e
	}
	return Cursor{h, a[2], a[3], o, an, legacy}, nil
}
func (c Cursor) MarshalJSON() ([]byte, error) { return json.Marshal(c.String()) }
func (c *Cursor) UnmarshalJSON(b []byte) error {
	var s string
	if e := json.Unmarshal(b, &s); e != nil {
		return e
	}
	v, e := ParseCursor(s)
	*c = v
	return e
}
