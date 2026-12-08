package agentcli

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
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
				"missing-attachment.txt", "[Read](missing.txt:2)"}, strings.NewReader(""), &out, &stderr)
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
