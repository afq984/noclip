package agentsock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/redact"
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
		result.links[0].Digest != filelink.Find(agentwire.Separators.Replace(redact.Text(send.Body)))[1].Digest() ||
		result.links[0].Line != 3 || result.links[0].Path != filepath.Join(dir, "example.txt") {
		t.Fatalf("result %+v, refusal %v", result, refusal)
	}
	check.Files[0], check.Files[1] = check.Files[1], check.Files[0]
	raw, _ = json.Marshal(check)
	if _, refusal := checkFileLinks(raw); refusal == nil || refusal.Code != "broken_file_link" {
		t.Fatalf("different file was accepted: %v", refusal)
	}
}

func TestResolvedFileLinkFieldsCannotDiscloseCredentials(t *testing.T) {
	const credential = "ghp_012345678901234567890123456789012345"
	base := t.TempDir()
	for _, sample := range []struct {
		name, cwd, filename, destination string
	}{
		{"working directory", filepath.Join(base, credential), "note.txt", "note.txt"},
		{"decoded path", filepath.Join(base, "encoded"), credential, "%67" + credential[1:]},
		{"decoded heading", base, "note.txt", "note.txt#%67" + credential[1:]},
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
			if refusal != nil || len(result.links) != 0 {
				t.Fatalf("resolved credential got a record or refusal, count/refusal: %v, %v", result != nil && len(result.links) > 0, refusal)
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
