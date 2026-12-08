package agentsock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
)

func TestFileLinkRecordsFollowTheMaskedBody(t *testing.T) {
	dir := t.TempDir()
	const masked = "ghp_012345678901234567890123456789012345"
	for _, name := range []string{masked, "example.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	send := agentwire.Send{CID: "synthetic-id-0000", To: "owner",
		Body: "界 [secret](" + masked + ")\r\n[text](example.txt#L3)"}
	check := agentwire.LinkChecks{Send: send, Key: agentwire.SendKey(send), CWD: dir}
	for _, name := range []string{masked, "example.txt"} {
		id, err := filelink.Identify(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		check.Files = append(check.Files, id)
	}
	raw, _ := json.Marshal(check)
	result, refusal := checkFileLinks(raw)
	if refusal != nil || len(result.links) != 1 || result.links[0].Occurrence != 1 ||
		result.links[0].Line != 3 || result.links[0].Path != filepath.Join(dir, "example.txt") {
		t.Fatalf("result %+v, refusal %v", result, refusal)
	}
	check.Files[0], check.Files[1] = check.Files[1], check.Files[0]
	raw, _ = json.Marshal(check)
	if _, refusal := checkFileLinks(raw); refusal == nil || refusal.Code != "broken_file_link" {
		t.Fatalf("different file was accepted: %v", refusal)
	}
}
