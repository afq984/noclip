package agentsock

import (
	"encoding/json"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/redact"
)

type checkedSend struct {
	cid   string
	shape [32]byte
	key   [32]byte
	links []filelink.Record
}

func checkFileLinks(raw json.RawMessage) (*checkedSend, *agentwire.Refusal) {
	var req agentwire.LinkChecks
	if json.Unmarshal(raw, &req) != nil || len(req.Send.Body) > agentwire.MaxBody || len(req.Send.Attachments) != 0 {
		return nil, agentwire.Refuse("bad_request")
	}
	links := filelink.Find(agentwire.Separators.Replace(req.Send.Body))
	if len(links) == 0 || len(links) != len(req.Files) {
		return nil, agentwire.Refuse("bad_request")
	}

	// Redaction preserves code-point offsets. Project them into the normalized
	// display body, then key records by their order in that body's Markdown.
	masked := []rune(agentwire.Separators.Replace(redact.Text(req.Send.Body)))
	display := filelink.Find(agentwire.AskDisplay(string(masked)))
	cursor, displayStart, ordinal := 0, 0, 0
	result := &checkedSend{cid: req.Send.CID, shape: agentwire.SendKey(req.Send), key: req.Key}
	for index, link := range links {
		path, position, err := filelink.Resolve(link.Target, req.CWD, req.Home)
		if err == nil {
			err = filelink.Check(path, req.Files[index])
		}
		if err != nil {
			return nil, agentwire.BrokenLink(link.Target, req.CWD, path, err)
		}
		displayStart += len([]rune(agentwire.AskDisplay(string(masked[cursor:link.Start]))))
		cursor = link.Start
		for ordinal < len(display) && display[ordinal].Start < displayStart {
			ordinal++
		}
		if ordinal < len(display) && display[ordinal].Start == displayStart && display[ordinal].Target == link.Target &&
			redact.Text(path) == path && redact.Text(position.Heading) == position.Heading {
			result.links = append(result.links, filelink.Record{
				Occurrence: ordinal, Digest: display[ordinal].Digest(), Path: path, Position: position,
			})
		}
	}
	encoded, _ := json.Marshal(result.links)
	if len(encoded) > agentwire.MaxFrame/2 {
		return nil, agentwire.Refuse("too_large")
	}
	return result, nil
}
