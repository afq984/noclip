package claude

import (
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func TestCut(t *testing.T) {
	texts := func(s string) []transcript.Event {
		return []transcript.Event{{Kind: "text", Text: &transcript.Text{Clip: transcript.Clip{Text: s}}}}
	}
	whole := strings.Repeat("x", textBound)
	if got := cut(texts(whole))[0].Text.Text; got != whole {
		t.Error("a text of 1 MiB isn't whole:", len(got))
	}
	if got := cut(texts(whole + "y"))[0].Text.Text; got != whole+"\n"+cutMark {
		t.Error("one byte more:", len(got))
	}
	// Never inside a character.
	if got := cut(texts(whole[1:] + "é"))[0].Text.Text; got != whole[1:]+"\n"+cutMark {
		t.Error("a character at the bound:", len(got))
	}

	diff := func(lines ...string) []string {
		d := &transcript.Diff{Files: []transcript.FileDiff{{Hunks: []transcript.Hunk{{Lines: lines}, {Lines: []string{"+next"}}}}}}
		cut([]transcript.Event{{Kind: "call", Call: &transcript.ToolCall{Diff: d}}})
		var out []string
		for _, h := range d.Files[0].Hunks {
			out = append(out, h.Lines...)
		}
		return out
	}
	half := "+" + whole[:textBound/2]
	if got := diff("+a", half); len(got) != 3 {
		t.Error("a small diff:", len(got))
	}
	if got := diff(half, half); len(got) != 3 || len(got[0])+1+len(got[1]) != textBound || got[2] != " "+cutMark {
		t.Error("a long diff:", len(got))
	}
}

// A long answer is cut where the file is read: its row still takes the live
// message's place, and a fetch of it ends at the cut.
func TestCutView(t *testing.T) {
	answer := strings.Repeat("é", textBound) // 2 MiB
	row := fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"id":"m","role":"assistant","content":[{"type":"text","text":%q}]}}`, uuid(1), answer)
	f := newFeed()
	f.send(row)
	f.refresh(t, row+"\n")
	u, _ := f.Since(0)
	if len(u.Entries) != 1 || len(u.Entries[0].Events) != 1 {
		t.Fatal("entries:", len(u.Entries))
	}
	want := answer[:textBound] + "\n" + cutMark
	if got := u.Entries[0].Events[0].Text.Text; got != want {
		t.Fatal("kept", len(got))
	}

	pages := conv.Pages{Key: "k"}
	handle := pages.Take(u, conv.Liveness{State: "live"}, "opened", 200)[0].Events[0].Text.More.Handle
	e, ok := f.Entry(u.Gen, u.Entries[0].ID)
	if !ok {
		t.Fatal("no entry")
	}
	var got strings.Builder
	for {
		reply, err := pages.Text(handle, e, got.Len(), 0, 200)
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(reply.Text)
		if got.Len() >= reply.Total || reply.Text == "" {
			break
		}
	}
	if got.String() != want {
		t.Error("fetched", got.Len(), "of", len(want))
	}
}

// The prompts of a joined row are pieces of its text. A cut row has none, or it
// would keep the whole text for them, and a page of the two gets the one message.
func TestCutJoined(t *testing.T) {
	half := strings.Repeat("x", textBound/2)
	one, two := piece{text: half + "\n"}, piece{text: half + "y"}
	f := newFeed()
	f.send(userRow(uuid(1), "", piece{text: half}))
	f.send(userRow(uuid(2), "", one, two))
	u, count := f.Since(0)
	if len(u.Entries) != 1 || len(u.Entries[0].Events[0].User.Parts) != 2 {
		t.Fatalf("live: %d entries", len(u.Entries))
	}
	f.refresh(t, userRow(uuid(2), fmt.Sprintf(`,"mergedSendUuids":[%q]`, uuid(1)), one, two))
	u, _ = f.Since(count)
	if len(u.Entries) != 1 || !u.Whole {
		t.Fatalf("%d entries, whole: %t", len(u.Entries), u.Whole)
	}
	if got := u.Entries[0].Events[0].User; got.Parts != nil || !strings.HasSuffix(got.Text, cutMark) {
		t.Errorf("%d parts beside %d bytes", len(got.Parts), len(got.Text))
	}
}
