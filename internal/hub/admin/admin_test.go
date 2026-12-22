package admin_test

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"os"
	"path/filepath"
	"strings"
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

func TestAgentsCLIOverAdminSocket(t *testing.T) {
	ctx := context.Background()
	registry := state.New(hubtest.Store(t))
	if err := registry.Snapshot(ctx, "remote", []hub.Agent{{M: "remote", Term: "worker", Pane: "w3:p6", Status: "working"}, {M: "remote", Term: "owner", Pane: "w3:p5", Status: "idle"}}); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "private", "admin.sock")
	server, err := admin.Listen(socket, func(ctx context.Context, r admin.Request) (any, error) { return admin.Agents(ctx, registry, r) })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for _, args := range [][]string{
		{"agents", "manage", "w3:p6", "--by", "w3:p5", "--machine", "remote"},
		{"agents", "unmanage", "worker", "--machine=remote"},
	} {
		request, err := admin.AgentsRequest(args)
		if err != nil {
			t.Fatal(err)
		}
		result, err := admin.Call(ctx, socket, request)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			M, Term string
			Managed bool
			By      *hub.AgentRef
		}
		if err = json.Unmarshal(result, &out); err != nil {
			t.Fatal(err)
		}
		if out.M != "remote" || out.Term != "worker" || out.Managed != (args[1] == "manage") {
			t.Fatal(string(result))
		}
		got, _, _ := registry.Get("remote", "worker")
		if (got.Managed != nil) != out.Managed {
			t.Fatal(got)
		}
		if request.Params["by"] != "" && (got.Managed.By == nil || got.Managed.By.Term != "owner") {
			t.Fatal(got)
		}
		if request.Params["by"] == "" && got.Managed != nil && got.Managed.By != nil {
			t.Fatal("unexpected by")
		}
	}
	request, err := admin.AgentsRequest([]string{"agents", "unmanage", "worker"})
	if err != nil || request.Params["machine"] != "local" {
		t.Fatal(request, err)
	}
	for _, args := range [][]string{{"agents", "manage"}, {"agents", "manage", "worker"}, {"agents", "manage", "t", "--machine"}, {"agents", "unmanage", "t", "--by", "owner"}, {"agents", "manage", "a", "b"}} {
		if _, err := admin.AgentsRequest(args); err == nil {
			t.Fatal("accepted invalid command", args)
		}
	}
}

// A box's agent has no pane for `noclip agents manage` to claim.
func TestManageNamingABox(t *testing.T) {
	registry := state.New(hubtest.Store(t))
	registry.Box(hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running"})
	registry.BoxAgents("b-1", []hub.Agent{{M: "box:b-1", Term: "a-1"}})
	socket := filepath.Join(t.TempDir(), "private", "admin.sock")
	server, err := admin.Listen(socket, func(ctx context.Context, r admin.Request) (any, error) { return admin.Agents(ctx, registry, r) })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	request, err := admin.AgentsRequest([]string{"agents", "manage", "a-1", "--by", "a-1", "--machine", "box:b-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Call(t.Context(), socket, request); err == nil || !strings.Contains(err.Error(), "not_supported") {
		t.Fatal(err)
	}
}
