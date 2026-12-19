package agentsock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
)

// Links whose target looks like a token are recorded like any other link.
func TestFileLinkRecordsFollowTheBody(t *testing.T) {
	dir := t.TempDir()
	const token = "ghp_012345678901234567890123456789012345"
	for _, name := range []string{token, "example.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	send := agentwire.Send{CID: "synthetic-id-0000", To: "owner",
		Body: "界 [secret](" + token + ")\r\n[text](example.txt#L3)"}
	check := agentwire.LinkChecks{Send: send, Key: agentwire.SendKey(send), CWD: dir}
	for _, name := range []string{token, "example.txt"} {
		id, err := filelink.Identify(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		check.Files = append(check.Files, id)
	}
	raw, _ := json.Marshal(check)
	result, refusal := checkFileLinks(raw)
	display := filelink.Find(agentwire.AskDisplay(agentwire.Separators.Replace(send.Body)))
	if refusal != nil || len(result.links) != 2 ||
		result.links[0].Occurrence != 0 || result.links[0].Digest != display[0].Digest() || result.links[0].Path != filepath.Join(dir, token) ||
		result.links[1].Occurrence != 1 || result.links[1].Digest != display[1].Digest() ||
		result.links[1].Line != 3 || result.links[1].Path != filepath.Join(dir, "example.txt") {
		t.Fatalf("result %+v, refusal %v", result, refusal)
	}
	check.Files[0], check.Files[1] = check.Files[1], check.Files[0]
	raw, _ = json.Marshal(check)
	if _, refusal := checkFileLinks(raw); refusal == nil || refusal.Code != "broken_file_link" {
		t.Fatalf("different file was accepted: %v", refusal)
	}
}

// Token-shaped working directories, decoded paths and headings reach the record unchanged.
func TestResolvedFileLinkFieldsAreRecordedAsResolved(t *testing.T) {
	const token = "ghp_012345678901234567890123456789012345"
	base := t.TempDir()
	for _, sample := range []struct {
		name, cwd, filename, destination, heading string
	}{
		{"working directory", filepath.Join(base, token), "note.txt", "note.txt", ""},
		{"decoded path", filepath.Join(base, "encoded"), token, "%67" + token[1:], ""},
		{"decoded heading", base, "note.txt", "note.txt#%67" + token[1:], token},
	} {
		t.Run(sample.name, func(t *testing.T) {
			path := filepath.Join(sample.cwd, sample.filename)
			if err := os.MkdirAll(sample.cwd, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
				t.Fatal(err)
			}
			id, err := filelink.Identify(path)
			if err != nil {
				t.Fatal(err)
			}
			send := agentwire.Send{CID: "synthetic-id-0000", To: "owner", Body: "[sample](" + sample.destination + ")"}
			check := agentwire.LinkChecks{Send: send, Key: agentwire.SendKey(send), CWD: sample.cwd, Files: []filelink.Identity{id}}
			raw, _ := json.Marshal(check)
			result, refusal := checkFileLinks(raw)
			if refusal != nil || len(result.links) != 1 || result.links[0].Path != path || result.links[0].Heading != sample.heading {
				t.Fatalf("record %+v, refusal %v", result, refusal)
			}
		})
	}
}

func TestFileLinkScanNormalizesSeparatorsBeforeChecking(t *testing.T) {
	dir := t.TempDir()
	for _, separator := range []string{"\r", "\u0085", "\u2028", "\u2029"} {
		body := "[note][r]" + separator + "[r]: missing.txt"
		req := agentwire.LinkChecks{
			Send: agentwire.Send{Body: body}, CWD: dir, Files: []filelink.Identity{{}},
		}
		raw, _ := json.Marshal(req)
		if _, refusal := checkFileLinks(raw); refusal == nil || refusal.Code != "broken_file_link" {
			t.Fatalf("separator %q: %v", separator, refusal)
		}
	}
}
