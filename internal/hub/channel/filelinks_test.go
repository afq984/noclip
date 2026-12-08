package channel

import (
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/hub"
)

func TestOwnerFileLinksPersistAndReplayByCID(t *testing.T) {
	c, _, sender, peer, agents := fixture(t)
	ctx := t.Context()
	process := ownerProcess{boot: "test", pid: 2, start: 3}
	if err := c.bind(ctx, ref(sender), process, "example"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('dev_test','Phone',x'00',x'00',1,1)`); err != nil {
		t.Fatal(err)
	}
	service := NewService(c, func() []hub.Agent { return agents }, false)
	if err := service.SetChat(ctx, sender, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	owner, err := service.SendOwner(ctx, sender, "dev_test", Send{CID: "owner-cid-000000", Body: "Request"})
	if err != nil {
		t.Fatal(err)
	}
	req := Send{CID: "reply-cid-000000", ReplyTo: owner.Msg, Body: "[sample](a.txt#L2)"}
	key := agentwire.SendKey(req)
	lookup := agentwire.SendLookup{CID: req.CID, ReplyTo: owner.Msg, Key: key}
	if prepared, err := c.prepareSend(ctx, sender, agents, lookup, process); err != nil || !prepared.Owner || prepared.Sent != nil {
		t.Fatalf("reply route: %+v, %v", prepared, err)
	}
	links := []filelink.Record{{Digest: filelink.Find(req.Body)[0].Digest(), Path: "/fixtures/a.txt", Position: filelink.Position{Line: 2}}}
	sent, err := c.sendWithLinks(ctx, sender, agents, req, &key, nil, nil, links, process)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Get(ctx, []string{sent.Msg})
	if err != nil || len(got) != 1 || len(got[0].FileLinks) != 1 {
		t.Fatalf("chat projection: %+v, %v", got, err)
	}
	links[0].Machine = sender.M
	if got[0].FileLinks[0] != links[0] || got[0].Body == nil || *got[0].Body != req.Body {
		t.Fatalf("file link: %+v, body %v", got[0].FileLinks, got[0].Body)
	}
	prepared, err := c.prepareSend(ctx, sender, agents, lookup, process)
	if err != nil || prepared.Sent == nil || !prepared.Sent.Dup || prepared.Sent.Msg != sent.Msg {
		t.Fatalf("replay: %+v, %v", prepared, err)
	}
	lookup.Key[0] ^= 0xff
	_, err = c.prepareSend(ctx, sender, agents, lookup, process)
	checkCode(t, err, "cid_conflict")
	peerMsg, err := c.Send(ctx, peer, agents, Send{CID: "peer-cid-0000000", To: "planner", Body: "[sample](missing.txt)"})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err = c.prepareSend(ctx, sender, agents, agentwire.SendLookup{CID: "new-peer-0000000", ReplyTo: peerMsg.Msg}, process)
	if err != nil || prepared.Owner {
		t.Fatalf("peer reply route: %+v, %v", prepared, err)
	}
}
