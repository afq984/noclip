package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/coder/websocket"
)

// box.create answers with what the creation came to, in the hub's words.
func TestBoxCreateReplies(t *testing.T) {
	f := newAPI(t)
	var asked boxes.CreateRequest
	var made boxes.Creation
	var fail error
	f.s.Boxes = &Boxes{Create: func(_ context.Context, q boxes.CreateRequest) (boxes.Creation, error) {
		asked = q
		return made, fail
	}}
	c, _ := connectWelcome(t, f)
	stored := errors.New("sql: no rows in result set")
	for i, tc := range []struct {
		made boxes.Creation
		err  error
		want string
	}{
		{boxes.Creation{ID: "b-1"}, nil, `{"box":"b-1","re":"0","t":"ok"}`},
		{boxes.Creation{ID: "b-1", Missing: []string{".claude/.credentials.json"}}, nil,
			`{"box":"b-1","noLogin":[".claude/.credentials.json"],"re":"1","t":"ok"}`},
		{boxes.Creation{}, boxes.ErrKeyReused, `{"code":"rid_conflict","msg":"rid_conflict","re":"2","t":"err"}`},
		{boxes.Creation{}, stored, `{"code":"box_failed","detail":{"reason":"setup"},"msg":"box_failed","re":"3","t":"err"}`},
		{boxes.Creation{}, NotSetUp("lock /run/me: busy"), `{"code":"box_failed","detail":{"reason":"setup"},"msg":"lock /run/me: busy","re":"4","t":"err"}`},
		{boxes.Creation{ID: "b-1", Incomplete: true}, stored, `{"code":"box_failed","detail":{"box":"b-1","reason":"incomplete"},"msg":"box_failed","re":"5","t":"err"}`},
		{boxes.Creation{ID: "b-1", Pending: true}, stored, `{"code":"box_failed","detail":{"box":"b-1","reason":"pending_install"},"msg":"box_failed","re":"6","t":"err"}`},
	} {
		made, fail = tc.made, tc.err
		send(t, c, map[string]any{"t": "box.create", "id": string(rune('0' + i)), "key": "Key_-1", "label": "my box", "harnesses": []string{"codex", "claude"}})
		got, _ := json.Marshal(read(t, c))
		if string(got) != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
		if asked.Device != f.device.ID || asked.Key != "Key_-1" || asked.Label != "my box" || len(asked.Harnesses) != 2 {
			t.Fatal(asked)
		}
	}
	// The longest key and label, and no harness at all.
	made, fail = boxes.Creation{ID: "b-2"}, nil
	long := "0123456789012345678901234567890123456789012345678901234567890123"
	send(t, c, map[string]any{"t": "box.create", "id": "max", "key": long, "label": long})
	if got := read(t, c); get[string](got, "t") != "ok" || asked.Label != long || len(asked.Harnesses) != 0 {
		t.Fatal(got, asked)
	}
	for id, q := range map[string]map[string]any{
		"no key":     {"label": "one"},
		"long key":   {"key": long + "4", "label": "one"},
		"no label":   {"key": "k"},
		"long label": {"key": "k", "label": long + "4"},
		"a number":   {"key": "k", "label": 1},
		"not a list": {"key": "k", "label": "one", "harnesses": "claude"},
		"not asked":  {"key": "k", "label": "one", "harnesses": []string{"unknown"}},
	} {
		asked = boxes.CreateRequest{}
		q["t"], q["id"] = "box.create", id
		send(t, c, q)
		if got := read(t, c); get[string](got, "code") != "bad_request" || asked.Key != "" {
			t.Fatal(id, got, asked)
		}
	}
}

// A creation holds up neither the connection nor itself: the connection goes on,
// and the creation goes on when the connection drops.
func TestBoxCreateOutlivesTheConnection(t *testing.T) {
	f := newAPI(t)
	entered, release, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	f.s.Boxes = &Boxes{Create: func(ctx context.Context, _ boxes.CreateRequest) (boxes.Creation, error) {
		close(entered)
		<-release
		ended <- ctx.Err()
		return boxes.Creation{ID: "b-1"}, nil
	}}
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "box.create", "id": "1", "key": "k", "label": "one"})
	<-entered
	send(t, c, map[string]any{"t": "ping", "id": "2"})
	if got := read(t, c); get[string](got, "t") != "pong" {
		t.Fatal(got)
	}
	c.Close(websocket.StatusNormalClosure, "")
	time.Sleep(100 * time.Millisecond) // for the hub to see it
	close(release)
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal("cut off with the connection:", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never ended")
	}
}
