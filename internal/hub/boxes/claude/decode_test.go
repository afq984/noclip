package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The traces in testdata are the stdout frames of the pinned CLI (2.1.332)
// against a local Messages stub, recorded for the adapter's design. Model
// names are replaced, the lists in the initialize reply and in system/init are
// shortened, and the uid in one temporary path is replaced.

const session = "61f04ebb-0000-4000-8000-000000000000"

func trace(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// run decodes all of out as a router would, offering at most chunk more bytes
// per call and restarting each call from the saved checkpoint.
func run(t *testing.T, out []byte, chunk int, eof bool) (Output, Checkpoint) {
	t.Helper()
	var all Output
	c, fed := Checkpoint{}, 0
	for {
		fed = min(len(out), max(fed, int(c.Stdout))+chunk)
		o, err := Decode(Input{Checkpoint: c, Session: session, Stdout: out[c.Stdout:fed], StdoutEOF: eof && fed == len(out)})
		if err != nil {
			t.Fatal(err)
		}
		all.Observations = append(all.Observations, o.Observations...)
		all.Faults = append(all.Faults, o.Faults...)
		for _, l := range o.Live {
			all.Live = append(all.Live, Live{End: l.End, Type: l.Type, Unrecognized: l.Unrecognized})
		}
		c = Checkpoint{Stdout: c.Stdout + o.Stdout, Version: o.Version, State: o.State}
		if len(o.Faults) > 0 || fed == len(out) && (o.Stdout == 0 || int(c.Stdout) == len(out)) {
			return all, c
		}
	}
}

func TestDecodeSplits(t *testing.T) {
	names, _ := filepath.Glob("testdata/*.jsonl")
	if len(names) < 10 {
		t.Fatalf("traces: %q", names)
	}
	for _, name := range names {
		out := trace(t, strings.TrimSuffix(filepath.Base(name), ".jsonl"))
		whole, end := run(t, out, len(out), true)
		if end.Stdout != int64(len(out)) || len(whole.Faults) > 0 {
			t.Fatalf("%s: consumed %d of %d, faults %v", name, end.Stdout, len(out), whole.Faults)
		}
		chunks := []int{7, 4096, 65536}
		if strings.Contains(name, "background") || strings.Contains(name, "merge") {
			chunks = append(chunks, 1) // every split point, on two traces
		}
		for _, chunk := range chunks {
			split, c := run(t, out, chunk, true)
			if !reflect.DeepEqual(split, whole) || !bytes.Equal(c.State, end.State) {
				t.Errorf("%s in %d-byte reads decodes differently", name, chunk)
			}
		}
	}
}

func TestDecodeRestart(t *testing.T) {
	out := trace(t, "fresh")
	whole, _ := run(t, out, len(out), true)
	// Stop partway, at a line end, as a hub restart would.
	cut := bytes.LastIndexByte(out[:len(out)/2], '\n') + 1
	first, err := Decode(Input{Session: session, Stdout: out[:cut]})
	if err != nil || first.Stdout != int64(cut) {
		t.Fatalf("%d %v", first.Stdout, err)
	}
	rest, err := Decode(Input{Checkpoint: Checkpoint{Stdout: int64(cut), Version: first.Version, State: first.State},
		Session: "00000000-0000-4000-8000-000000000000", Stdout: out[cut:], StdoutEOF: true})
	if err != nil {
		t.Fatal(err)
	}
	got := append(first.Observations, rest.Observations...)
	if !reflect.DeepEqual(got, whole.Observations) || len(first.Live)+len(rest.Live) != len(whole.Live) ||
		rest.Live[0].End != first.Live[len(first.Live)-1].End+int64(len(rest.Live[0].Frame)) {
		t.Error("restarting at a nonzero offset decodes differently")
	}
	var st state
	if json.Unmarshal(rest.State, &st) != nil || st.Session != session {
		t.Errorf("a saved state keeps the job's session: %s", rest.State)
	}
}

func frames(lines ...string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

func TestDecodeFaults(t *testing.T) {
	ok := `{"type":"stream_event"}`
	decode := func(c Checkpoint, out []byte, eof bool) Output {
		t.Helper()
		if c.Version == 0 {
			c.State = nil
		}
		o, err := Decode(Input{Checkpoint: c, Session: session, Stdout: out, StdoutEOF: eof})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	fault := func(o Output) string {
		if n := len(o.Observations); n > 0 && o.Observations[n-1].Kind == "fault" {
			return string(o.Observations[n-1].Payload)
		}
		return ""
	}
	// A malformed line ends the call after it; nothing later is decoded.
	out := frames(ok, `{"type":`, ok)
	o := decode(Checkpoint{Stdout: 100}, out, false)
	if o.Stdout != int64(len(ok)+1+len(`{"type":`)+1) || len(o.Live) != 1 || fault(o) != `{"code":"malformed","start":124}` ||
		o.Observations[0].End != 100+o.Stdout {
		t.Errorf("malformed: %d %s %v", o.Stdout, fault(o), o.Observations)
	}
	// So is a line that isn't valid UTF-8, which the JSON decoder alone would accept.
	out = frames(`{"type":"result","subtype":"success","result":"`+"\xff"+`"}`, ok)
	if o := decode(Checkpoint{}, out, true); o.Stdout != int64(bytes.IndexByte(out, '\n')+1) || len(o.Live) != 0 ||
		fault(o) != `{"code":"malformed","start":0}` {
		t.Errorf("invalid UTF-8: %d %s %+v", o.Stdout, fault(o), o.Live)
	}
	// A line cut off by the stream's end is a truncated frame; before the end it waits.
	out = append(frames(ok), `{"type":"resu`...)
	if o := decode(Checkpoint{}, out, false); o.Stdout != int64(len(ok)+1) || len(o.Observations) != 0 {
		t.Errorf("split line consumed: %d %v", o.Stdout, o.Observations)
	}
	if o := decode(Checkpoint{}, out, true); o.Stdout != int64(len(out)) || fault(o) != `{"code":"truncated","start":24}` {
		t.Errorf("truncated: %d %s", o.Stdout, fault(o))
	}
	// A line of exactly MaxLine bytes, newline included, decodes; one byte more can't advance.
	pad := func(n int) string { return `{"type":"stream_event","pad":"` + strings.Repeat("x", n-33) + `"}` }
	if o := decode(Checkpoint{}, frames(pad(MaxLine)), false); o.Stdout != MaxLine || len(o.Faults) != 0 {
		t.Errorf("a line of MaxLine bytes: %d %v", o.Stdout, o.Faults)
	}
	for _, eof := range []bool{false, true} {
		for _, out := range [][]byte{frames(ok, pad(MaxLine+1)), append(frames(ok), pad(MaxLine+1)...)} {
			o := decode(Checkpoint{Stdout: 1000}, out, eof)
			if o.Stdout != int64(len(ok)+1) || !reflect.DeepEqual(o.Faults, []Fault{{"stdout", 1024, "oversized"}}) || fault(o) != "" {
				t.Errorf("oversized line: %d %v", o.Stdout, o.Faults)
			}
		}
	}
	// An oversized first line makes no progress at all, so no observation can end there.
	if o := decode(Checkpoint{Stdout: 1000}, frames(pad(MaxLine+1)), true); o.Stdout != 0 || len(o.Observations) != 0 ||
		!reflect.DeepEqual(o.Faults, []Fault{{"stdout", 1000, "oversized"}}) {
		t.Errorf("oversized first line: %d %v %v", o.Stdout, o.Observations, o.Faults)
	}
}

func TestDecodeState(t *testing.T) {
	for name, in := range map[string]Input{
		"no session":            {},
		"bad session":           {Session: "x"},
		"state without version": {Checkpoint: Checkpoint{State: []byte(`{}`)}, Session: session},
		"version without state": {Checkpoint: Checkpoint{Version: 1}, Session: session},
		"negative position":     {Checkpoint: Checkpoint{Stderr: -1}, Session: session},
	} {
		if _, err := Decode(in); !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A state this version can't use is never taken as empty: nothing advances.
	tail := `"` + strings.Repeat("A", stderrTail/3*4+4) + `"`
	for _, c := range []Checkpoint{{Stdout: 5, Version: 2, State: []byte(`{"session":"` + session + `"}`)},
		{Stdout: 5, Version: 1, State: []byte(`{"session":`)}, {Stdout: 5, Version: 1, State: []byte(`{}`)},
		{Stdout: 5, Version: 1, State: []byte(`{"session":"` + session + `","stderrBytes":-1}`)},
		{Stdout: 5, Version: 1, State: []byte(`{"session":"` + session + `","stderrTail":` + tail + `}`)},
		{Stdout: 5, Version: 1, State: []byte(`{"session":"` + session + `","pad":"` + strings.Repeat("x", MaxState) + `"}`)}} {
		o, err := Decode(Input{Checkpoint: c, Stdout: frames(`{"type":"stream_event"}`), Stderr: []byte("x")})
		if err != nil || o.Stdout != 0 || o.Stderr != 0 || o.Version != c.Version || !bytes.Equal(o.State, c.State) ||
			!reflect.DeepEqual(o.Faults, []Fault{{"stdout", 5, "state"}}) {
			t.Errorf("unusable state %s: %+v %v", c.State, o, err)
		}
	}
	// Standard error is bytes: all consumed, counted, and its tail kept with a final unterminated line.
	o, _ := Decode(Input{Session: session, Stderr: bytes.Repeat([]byte("e"), 5000)})
	o, _ = Decode(Input{Checkpoint: Checkpoint{Version: o.Version, State: o.State}, Stderr: []byte("\nlast words")})
	var st state
	json.Unmarshal(o.State, &st)
	if o.Stderr != 11 || st.StderrBytes != 5011 || len(st.StderrTail) != stderrTail || !bytes.HasSuffix(st.StderrTail, []byte("e\nlast words")) {
		t.Errorf("stderr: %d %d %d", o.Stderr, st.StderrBytes, len(st.StderrTail))
	}
	// An unrecognized frame goes live, marked, and is counted, whatever its other fields hold.
	o, _ = Decode(Input{Session: session, Stdout: frames(`{"type":"new_kind","state":{"value":1},"session_id":[]}`)})
	json.Unmarshal(o.State, &st)
	if len(o.Live) != 1 || !o.Live[0].Unrecognized || o.Live[0].Type != "new_kind" || st.Unrecognized != 1 || len(o.Observations) != 0 {
		t.Errorf("unrecognized: %+v %d", o.Live, st.Unrecognized)
	}
}

func TestFields(t *testing.T) {
	var f fields
	json.Unmarshal([]byte(`{"type":"x","list":[7,"a",{},true,null,"b"],"text":"t","one":"z"}`), &f)
	// A list keeps every place, so its first element is the first as written.
	if got := f.strs("list"); !slices.Equal(got, []string{"", "a", "", "", "", "b"}) {
		t.Errorf("list: %q", got)
	}
	if len(f.strs("text")) != 0 || len(f.strs("absent")) != 0 || f.str("list") != "" || f.str("one") != "z" {
		t.Error("a field of another type read as a value")
	}
}

// Every observation fits 64 KiB encoded, its IDs included, not just its payload.
func TestObservationBound(t *testing.T) {
	var d decoder
	size := func(turn string, n int) int {
		b, _ := json.Marshal(Observation{1, 0, "mode", turn, "", "", json.RawMessage(`{"mode":"` + strings.Repeat("m", n) + `"}`)})
		return len(b)
	}
	turn := strings.Repeat("t", 30000)
	fits := maxPayload - size(turn, 0)
	for n, bounded := range map[int]bool{10: false, fits: false, fits + 1: true, maxPayload: true} {
		d.out.Observations = nil
		d.observe(1, "mode", turn, "", "", map[string]any{"mode": strings.Repeat("m", n)})
		got := string(d.out.Observations[0].Payload) == `{"bounded":true}`
		if all, _ := json.Marshal(d.out.Observations[0]); got != bounded || len(all) > maxPayload {
			t.Errorf("payload of %d bytes: bounded %v, %d encoded", n, got, len(all))
		}
	}
}

func TestDecodeRead(t *testing.T) {
	// A broken envelope and a damaged result both have known boundaries.
	// Reading across them must agree with restarting at each one.
	data := frames("", `{"type":"system","subtype":"init","session_id":"`+session+`"}`,
		`{"type":"result","is_error":"invalid"}`, `{"type":"result"}`)
	data = append(data, "split"...)
	for _, eof := range []bool{false, true} {
		want, end := run(t, data, len(data), eof)
		got, err := DecodeRead(Input{Session: session, Stdout: data, StdoutEOF: eof})
		if err != nil {
			t.Fatal(err)
		}
		for i := range got.Live {
			got.Live[i].Frame = nil
		}
		if got.Stdout != end.Stdout || got.Version != end.Version || !bytes.Equal(got.State, end.State) ||
			!reflect.DeepEqual(got.Observations, want.Observations) || !reflect.DeepEqual(got.Live, want.Live) || len(got.Faults) != 0 {
			t.Fatalf("read ahead at EOF=%v differs from individual batches: %+v, want %+v at %+v", eof, got, want, end)
		}
	}
}
