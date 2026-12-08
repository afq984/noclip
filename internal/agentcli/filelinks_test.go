package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
)

func TestOwnerFileLinkRefusesBeforeUploadOrReplays(t *testing.T) {
	for _, replay := range []bool{false, true} {
		name := "broken"
		if replay {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			path := socketFixture(t)
			t.Chdir(t.TempDir())
			fakePeer(t, path, func(_ int, decoder *json.Decoder, encoder *json.Encoder) {
				if !peerHello(decoder, encoder) {
					return
				}
				var request agentwire.Request
				if err := decoder.Decode(&request); err != nil || request.Op != "send.prepare" {
					t.Error(request, err)
					return
				}
				var lookup agentwire.SendLookup
				if err := json.Unmarshal(request.Params, &lookup); err != nil || lookup.To != "owner" {
					t.Error(lookup, err)
					return
				}
				reply := agentwire.SendPrepared{Owner: true}
				if replay {
					reply.Sent = &agentwire.Sent{Owner: true, Msg: "msg_fixture", Thread: "thr_fixture", Dup: true}
				}
				raw, _ := json.Marshal(reply)
				_ = encoder.Encode(agentwire.Frame{ID: request.ID, OK: raw})
				if err := decoder.Decode(&request); err != io.EOF {
					t.Errorf("unexpected operation after lookup: %q (%v)", request.Op, err)
				}
			})
			var out, stderr bytes.Buffer
			code := Run(t.Context(), []string{"msg", "send", "--to", "owner", "--cid", "synthetic-cid-123", "--attach",
				"missing-attachment.txt", "[Read][r]\r[r]: missing.txt:2"}, strings.NewReader(""), &out, &stderr)
			if replay {
				if code != 0 || !strings.Contains(out.String(), "msg_fixture") || stderr.Len() != 0 {
					t.Fatal(code, out.String(), stderr.String())
				}
			} else if code != 2 || !strings.Contains(stderr.String(), "broken_file_link: file link \"missing.txt:2\"") ||
				!strings.Contains(stderr.String(), "working directory") || !strings.Contains(stderr.String(), "attempted path") ||
				!strings.Contains(stderr.String(), "Correct the link, name the path as text, or attach the file.") {
				t.Fatal(code, out.String(), stderr.String())
			}
		})
	}
}

func TestLinkedAttachmentCanOutlastPreparationDeadline(t *testing.T) {
	path := socketFixture(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("note.txt", []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	const preparation = 350 * time.Millisecond
	fakePeer(t, path, func(_ int, decoder *json.Decoder, encoder *json.Encoder) {
		if !peerHello(decoder, encoder) {
			return
		}
		for _, operation := range []struct{ op, reply string }{
			{"send.prepare", `{"owner":true}`},
			{"filelinks.check", `{}`},
			{"blob.put", `{"blob":"blob_fixture","chunk":1024}`},
			{"blob.data", `{}`},
			{"send", `{"msg":"msg_fixture"}`},
		} {
			var request agentwire.Request
			if err := decoder.Decode(&request); err != nil || request.Op != operation.op {
				t.Errorf("want %s, got %q (%v)", operation.op, request.Op, err)
				return
			}
			if operation.op == "blob.data" {
				time.Sleep(preparation + 50*time.Millisecond)
			}
			if err := encoder.Encode(agentwire.Frame{ID: request.ID, OK: json.RawMessage(operation.reply)}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var sent agentwire.Sent
	req := agentwire.Send{CID: "synthetic-cid-123", To: "owner", Body: "[note](note.txt)"}
	err := sendLinkedMessage(ctx, "send", req, []string{"note.txt"}, filelink.Find(req.Body), &sent, preparation)
	if err != nil || sent.Msg != "msg_fixture" {
		t.Fatal(sent, err)
	}
}
