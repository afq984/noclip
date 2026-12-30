package admin_test

import (
	"context"
	"github.com/afq984/noclip/internal/hub/admin"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateSocketAndSameUIDRequest(t *testing.T) {
	dir, e := os.MkdirTemp("/tmp", "ha")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "admin.sock")
	s, e := admin.Listen(path, func(_ context.Context, r admin.Request) (any, error) {
		return map[string]string{"method": r.Method}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	i, e := os.Stat(path)
	if e != nil || i.Mode().Perm() != 0600 {
		t.Fatal("bad socket mode", e)
	}
	out, e := admin.Call(context.Background(), path, admin.Request{Method: "doctor"})
	if e != nil || string(out) != `{"method":"doctor"}` {
		t.Fatal(string(out), e)
	}
	s.Close()
	if _, e = admin.Call(context.Background(), path, admin.Request{Method: "doctor"}); e == nil {
		t.Fatal("admin client did not refuse stopped server")
	}
}
