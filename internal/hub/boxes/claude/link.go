package claude

import (
	"crypto/sha256"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
)

// digest stands for the content of one block of a prompt.
type digest [sha256.Size]byte

// link reads what ties a live message and a row together: IDs, each only
// from the forms that carry it, and a prompt's content.
func (r *Row) link(v *transcript.Value) {
	own, content := v.Get("uuid"), v.Get("message", "content")
	switch v.Get("type").String() {
	case "assistant":
		r.block, content = blockID(v.Get("message", "id"), v.Get("apiBlockIndex")), nil
	case "attachment":
		own, content = v.Get("attachment", "source_uuid"), v.Get("attachment", "prompt")
	case "user":
		seen := map[string]bool{}
		for _, x := range v.Get("mergedSendUuids").List() {
			if id := x.String(); !seen[id] {
				seen[id], r.merged = true, append(r.merged, id)
			}
		}
	}
	if validUUID(own.String()) {
		r.id = own.String()
	}
	if s := content.String(); s != "" {
		r.blocks = []digest{digestOf("text", s)}
	}
	results := 0
	for _, b := range content.List() {
		typ, s := b.Get("type").String(), b.Get("text").String()
		if typ == "tool_result" {
			results++
		}
		if data := b.Get("source", "data").String(); typ == "image" && data != "" {
			s = data
		} else if typ != "text" { // PromptLine sends no other block, so it just equals no other message's.
			typ, s = "other", strconv.FormatInt(r.Off, 10)
		}
		r.blocks = append(r.blocks, digestOf(typ, s))
	}
	if results == len(r.blocks) {
		r.blocks = nil // Tool results aren't a prompt, and their ID is enough.
	}
}

// idBound is the longest message ID a View looks at, as it keeps them. Claude
// Code's have about 30 bytes. A longer one's text shows once it's finished.
const idBound = 100

func blockID(message, index *transcript.Value) string {
	if n := len(message.String()); n == 0 || n > idBound || index == nil {
		return ""
	}
	return message.String() + "/" + strconv.Itoa(index.Int())
}

// The CLI can add a newline to a text.
func digestOf(typ, s string) digest {
	return sha256.Sum256([]byte(typ + " " + strings.TrimRight(s, "\n")))
}
