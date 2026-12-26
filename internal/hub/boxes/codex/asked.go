package codex

import (
	"encoding/json"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// maxAsked bounds the text of what Codex asked, in bytes.
const maxAsked = 16 << 10

// Asked is what Codex asked of noclip, which refuses it all: a notice for the user, at the
// row of Item. That is Codex's ID of the call that asked, or else of the last thing that
// the thread's file has.
type Asked struct {
	Method string `json:"method"`
	Item   string `json:"item,omitempty"`
	Text   string `json:"text,omitempty"`
	// About is missing where an earlier hub saved the request.
	About *transcript.Asked `json:"about,omitempty"`
}

// ask is what a request says to the user. One that isn't known is there by its method.
func ask(method string, params json.RawMessage, foreign bool, last string) Asked {
	var p struct {
		ItemID, ServerName, Message, URL, Command, Cwd, Reason string
		Questions                                              []struct {
			Header, Question string
			IsSecret         bool
			Options          []struct{ Label, Description string }
		}
		Permissions struct {
			Network    struct{ Enabled bool }
			FileSystem struct{ Read, Write []string }
		}
	}
	json.Unmarshal(params, &p) // what has another type is left out
	about := &transcript.Asked{Subagent: foreign}
	var lines []string
	switch method {
	case "item/tool/requestUserInput":
		about.What, about.Several = "question", len(p.Questions) > 1
		for _, q := range p.Questions {
			about.Secret = about.Secret || q.IsSecret
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			if about.Several && q.Header != "" {
				lines = append(lines, q.Header)
			}
			lines = append(lines, q.Question)
			for _, o := range q.Options {
				if o.Description != "" {
					o.Label += " – " + o.Description
				}
				lines = append(lines, "• "+o.Label)
			}
		}
	case "mcpServer/elicitation/request":
		about.What, about.From, lines = "server", clip(p.ServerName), []string{p.Message, p.URL}
	case "item/commandExecution/requestApproval":
		about.What, about.Folder, about.Reason, lines = "command", clip(p.Cwd), clip(p.Reason), []string{p.Command}
	case "item/fileChange/requestApproval":
		about.What, lines = "files", []string{p.Reason}
	case "item/permissions/requestApproval":
		about.What = "access"
		if p.Permissions.Network.Enabled {
			lines = append(lines, "The network")
		}
		for _, path := range p.Permissions.FileSystem.Read {
			lines = append(lines, "To read "+path)
		}
		for _, path := range p.Permissions.FileSystem.Write {
			lines = append(lines, "To write "+path)
		}
		lines = append(lines, p.Reason)
	default:
		about.What, lines = "other", []string{method}
	}
	a := Asked{Method: clip(method), Item: last, About: about,
		Text: head(strings.TrimSpace(strings.Join(lines, "\n")), maxAsked)}
	if p.ItemID != "" && len(p.ItemID) <= maxID && !foreign {
		a.Item = p.ItemID
	}
	return a
}

// withAsked has what was asked in the rows of a page. A question takes the place of its
// call, whose words are the same, and of what the call got back.
func withAsked(rows []conv.Entry, asked []Asked) []conv.Entry {
	if len(asked) == 0 {
		return rows
	}
	at, questions := map[string][]Asked{}, map[string]bool{}
	for _, a := range asked {
		if a.Item != "" && a.About != nil {
			at[a.Item] = append(at[a.Item], a)
			questions[a.Item] = questions[a.Item] || a.About.What == "question"
		}
	}
	var out []conv.Entry
	for _, e := range rows {
		if r := e.Events[0].Result; r != nil && questions[r.CallID] {
			continue
		}
		name := keyOf(e)
		here := at[name]
		delete(at, name) // the file can name a call in two rows
		if len(here) > 0 && questions[name] && e.Events[0].Call != nil {
			e.Events = nil
		}
		for _, a := range here {
			e.Events = append(e.Events, transcript.Event{ID: transcript.EventID{Off: e.ID, N: len(e.Events)}, Kind: "notice",
				Notice: &transcript.Notice{Code: "refused", Clip: transcript.Clip{Text: a.Text}, Asked: a.About}})
		}
		if len(here) > 0 {
			e.Events[0].UID = name
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return rows // a page has something
	}
	return out
}
