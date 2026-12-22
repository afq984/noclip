package api

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/coder/websocket"
)

var varying = regexp.MustCompile(`"(nonce|hubId|epoch|vapidKey|now|since|asOf|turnStartedAt|settledAt)":("[^"]*"|[0-9]+)|"(id)":"dev_[^"]*"`)

// proto2Session is what a version 2 app gets for the same few actions, with
// the values that change from run to run taken out. during runs once it has its
// snapshot.
func proto2Session(t *testing.T, f *apiFixture, during func()) string {
	t.Helper()
	c := dialFixture(t, f, websocket.CompressionDisabled)
	var got []string
	next := func() {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, varying.ReplaceAllString(string(b), "$1$3"))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, varying.ReplaceAllString(string(b), "$1$3"))
	var hello map[string]json.RawMessage
	if err := json.Unmarshal(b, &hello); err != nil {
		t.Fatal(err)
	}
	send(t, c, map[string]any{"t": "auth", "proto": 2, "device": f.device.ID, "sig": signFixtureHello(t, f, hello)})
	next() // welcome
	send(t, c, map[string]any{"t": "resume", "id": "r1"})
	next() // snapshot
	during()
	f.s.State.Snapshot(context.Background(), "local", []hub.Agent{{M: "local", Term: "t1", Kind: "claude", Status: "working",
		Conv: &hub.Conv{Key: "claude/session"}, Process: coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40}}})
	next() // delta
	for i, q := range []map[string]any{
		{"t": "box.create", "key": "k1", "label": "one", "harnesses": []string{"claude"}},
		{"t": "box.start", "box": "b-1"}, {"t": "box.stop", "box": "b-1"}, {"t": "box.delete", "box": "b-1"},
		{"t": "box.send"}, {"t": "agent.start"}, {"t": "agent.stop"}, {"t": "agent.resume"}, {"t": "agent.discard"}, {"t": "ping"},
	} {
		q["id"] = string(rune('a' + i))
		send(t, c, q)
		next()
	}
	return strings.Join(got, "\n")
}

// Delete this file, and internal/hub/api/boxes.go's proto 2 path, when the web
// app speaks 3.
func TestProto2MessagesUnchanged(t *testing.T) {
	if got := proto2Session(t, newAPI(t), func() {}); got != proto2Recorded {
		t.Fatalf("version 2 messages changed:\n%s", got)
	}
}

// A hub with boxes, one of them changing while the app is connected, says the
// same to a version 2 app. Only v counts the changes it isn't sent.
func TestProto2SeesNoBoxes(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Off: "why"}
	f.s.State.Box(hub.Box{Box: "b-1", Label: "one", Phase: "stopped"})
	got := proto2Session(t, f, func() {
		f.s.State.Box(hub.Box{Box: "b-1", Label: "one", Phase: "starting"})
		time.Sleep(300 * time.Millisecond) // the publisher sends on its own tick
	})
	v := regexp.MustCompile(`"v":[0-9]+`)
	if v.ReplaceAllString(got, "v") != v.ReplaceAllString(proto2Recorded, "v") {
		t.Fatalf("version 2 messages changed:\n%s", got)
	}
}

// Recorded from the hub before it served boxes (main 1e4c4100).
const proto2Recorded = `{hubId,nonce,now,"proto":2,"t":"hello"}
{"device":{id,"name":"Phone"},epoch,"limits":{"queuePerAgent":8,"textBytes":16384},now,"settings":{"delays":{"needsYouS":20}},"t":"welcome",vapidKey}
{"t":"agents.snapshot",epoch,"v":1,"agents":[{"approvals":{"hold":true,"defaultHold":true},"m":"local","term":"t1","kind":"claude","harnessName":"Claude","capabilities":{"hold":true,"typedAnswers":true,"holdShowsDialog":true},"name":".","status":"idle","stateSeq":0,"completionSeq":0,since,"conv":{"key":"claude/session"},"transcript":false,"queued":0,"stale":false,asOf}],"machines":[],"approvalDefaults":[{"kind":"claude","name":"Claude","hold":true,"holdShowsDialog":true},{"kind":"codex","name":"Codex","hold":false,"holdShowsDialog":false}]}
{"t":"agents.delta",epoch,"v":2,"upsert":[{"approvals":{"hold":true,"defaultHold":true},"m":"local","term":"t1","kind":"claude","harnessName":"Claude","capabilities":{"hold":true,"typedAnswers":true,"holdShowsDialog":true},"name":".","status":"working","stateSeq":0,"completionSeq":0,since,turnStartedAt,"conv":{"key":"claude/session"},"transcript":false,"queued":0,"stale":false,asOf}],"remove":[]}
{"code":"bad_request","msg":"bad_request","re":"a","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"b","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"c","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"d","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"e","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"f","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"g","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"h","t":"err"}
{"code":"bad_request","msg":"bad_request","re":"i","t":"err"}
{now,"re":"j","t":"pong"}`
