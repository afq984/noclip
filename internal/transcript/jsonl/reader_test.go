package jsonl

import (
	"bytes"
	"flag"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestCompleteEnd(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	for _, fragment := range []int{8, 32 << 10} {
		if err := os.WriteFile(p, append([]byte("{}\n"), bytes.Repeat([]byte{'x'}, fragment)...), 0600); err != nil {
			t.Fatal(err)
		}
		var want int64 = 3
		if fragment == 32<<10 {
			want = 0
		}
		if got, err := CompleteEnd(p); got != want || err != nil {
			t.Fatalf("fragment length %d: got %d, %v, want %d", fragment, got, err, want)
		}
	}
}

func TestRows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	os.WriteFile(p, []byte("α\r\nb\nfragment"), 0600)
	r, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if r.End != 6 || r.Gen == "" {
		t.Fatal(r.End, r.Gen)
	}
	for _, tc := range []struct {
		off   int64
		want  string
		start int64
	}{{0, "α", 0}, {1, "b", 4}, {4, "b", 4}} {
		row, ok, e := r.Next(tc.off)
		if e != nil || !ok || string(row.Data) != tc.want || row.Off != tc.start {
			t.Fatal(row, ok, e)
		}
	}
	row, ok, e := r.Prev(r.Size)
	if e != nil || !ok || string(row.Data) != "b" {
		t.Fatal(row, ok, e)
	}
	row, ok, e = r.Prev(row.Off)
	if e != nil || !ok || string(row.Data) != "α" {
		t.Fatal(row, ok, e)
	}
	if _, ok, _ = r.Next(r.End); ok {
		t.Fatal("fragment parsed")
	}
}
func TestOversizeAndGen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	os.WriteFile(p, []byte("unfinished"), 0600)
	r, _ := Open(p)
	if r.Gen != "" || r.End != 0 {
		t.Fatal(r)
	}
	r.Close()
	os.WriteFile(p, []byte("123456789\nx\n"), 0600)
	r, _ = Open(p)
	r.Max = 4
	row, _, e := r.Next(0)
	if e != nil || !row.TooLarge || row.Next != 10 {
		t.Fatal(row, e)
	}
	a, _ := r.Anchor(row.Next)
	r.Close()
	os.WriteFile(p, []byte("123456788\nx\n"), 0600)
	r, _ = Open(p)
	defer r.Close()
	b, _ := r.Anchor(10)
	if a == b {
		t.Fatal("same anchor")
	}
}
func TestTornWritesP4(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	data := []byte("{\"α\":1}\n{}\r\nlast\nfragment")
	rng := rand.New(rand.NewSource(4))
	f, _ := os.Create(p)
	defer f.Close()
	var off int64
	var out []byte
	for n := 0; n < len(data); {
		k := 1 + rng.Intn(4)
		if n+k > len(data) {
			k = len(data) - n
		}
		f.Write(data[n : n+k])
		n += k
		r, e := Open(p)
		if e != nil {
			t.Fatal(e)
		}
		for {
			row, ok, e := r.Next(off)
			if e != nil {
				t.Fatal(e)
			}
			if !ok {
				break
			}
			out = append(out, row.Data...)
			out = append(out, '\n')
			off = row.Next
		}
		for pos := r.Size; pos > 0; {
			row, ok, e := r.Prev(pos)
			if e != nil {
				t.Fatal(e)
			}
			if !ok {
				break
			}
			if row.Next > r.End {
				t.Fatal("torn backward row")
			}
			pos = row.Off
		}
		r.Close()
	}
	if !bytes.Equal(out, []byte("{\"α\":1}\n{}\nlast\n")) {
		t.Fatal(string(out))
	}
}
func TestContainment(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, nil, 0600)
	os.Symlink(outside, filepath.Join(root, "link"))
	if _, e := Contained(root, filepath.Join(root, "link")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	os.WriteFile(filepath.Join(root, "ok"), nil, 0600)
	if _, e := Contained(root, filepath.Join(root, "ok")); e != nil {
		t.Fatal(e)
	}
}

var _ = flag.Bool("update", false, "reserved for fixture regeneration")
