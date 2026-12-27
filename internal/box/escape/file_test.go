package escape

import (
	"net"
	"os"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

func TestFileLinksStayInsideBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	rb := h.startReal(t, boxID, nil)
	defer rb.stop(t)
	home := h.data + "/boxes/" + boxID + "/home"
	write(t, home+"/notes", "inside", 0600)
	c, err := net.Dial("unix", rb.path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	var hello wire.Hello
	if err := wire.Read(c, &hello); err != nil {
		t.Fatal(err)
	}
	if err := wire.Write(c, hello); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"own": "notes", "host": h.spec.Files["hub-db"], "other": h.spec.Files["other-box-home"]} {
		if err := os.Symlink(target, home+"/"+name); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(home + "/" + name); err != nil || len(data) == 0 {
			t.Fatalf("outside %s: %q %v", name, data, err)
		}
		if err := wire.Write(c, wire.Request{Op: "file", Path: h.home + "/" + name, Count: 128}); err != nil {
			t.Fatal(err)
		}
		var r wire.FileReply
		if err := wire.Read(c, &r); err != nil {
			t.Fatal(err)
		}
		if name == "own" {
			if r.Chunk == nil || string(r.Chunk.Data) != "inside" {
				t.Fatalf("box file: %+v", r)
			}
		} else if r.Error != "gone" || r.Chunk != nil {
			t.Errorf("link to %s: %+v", name, r)
		}
	}
}
