// Package transcript defines immutable, position-addressed transcript events.
package transcript

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/filelink"
)

type Agent string
type Kind string
type EventID struct {
	Off int64
	N   int
}
type Event struct {
	ID EventID
	// UID is the same for this event in every ID space, or empty. It only finds
	// it again on the screen, and boxes alone have it.
	UID      string
	TS       time.Time
	Kind     Kind
	User     *UserMsg
	Text     *Text
	Thinking *Thinking
	Call     *ToolCall
	Result   *ToolResult
	Task     *TaskUpdate
	Notice   *Notice
	Boundary *Boundary
	Unknown  *Unknown
}
type Clip struct {
	Text string `json:"text"`
	More *More  `json:"more,omitempty"`
}
type More struct {
	Bytes  int    `json:"bytes"`
	Lines  int    `json:"lines"`
	Tail   string `json:"tail,omitempty"`
	Handle string `json:"h"`
	// Writing says that the text still grows, so the rest can't be fetched yet.
	Writing bool `json:"writing,omitempty"`
}
type Image struct {
	Media string `json:"media"`
	Bytes int    `json:"bytes"`
	// Width and Height are of the picture's pixels, where the hub can tell.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// URL is where the app loads the picture from. Only the hub sets it, for a
	// host agent's picture that is filed At a place in its session file.
	URL string   `json:"url,omitempty"`
	At  *ImageAt `json:"-"`
}

// ImageAt is where a picture of a tool's result stands: the N-th of the call's,
// in the row at Row of a session's file.
type ImageAt struct {
	Session string
	Row     int64
	Call    string
	N       int
}

// AttachedNote begins the note that noclip puts under the words of a message
// with files, which is all of a message without words.
const AttachedNote = "[noclip] Files the user attached"

// File is one attached file of a user's message.
type File struct {
	Blob   string `json:"blob"`
	Name   string `json:"name"`
	Media  string `json:"media"`
	Bytes  int64  `json:"bytes"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	URL    string `json:"url,omitempty"`
}

// CommentsNote ends the heading that noclip writes over the user's comments on
// files, under the words of a message.
const CommentsNote = "The quoted lines are the files' text as the user saw it, not the user's words."

// CommentOnChange anchors the quote to the revision and sides the user saw.
type CommentOnChange struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Marks    string `json:"marks"`
	Old      bool   `json:"old,omitempty"`
	EndOld   bool   `json:"endOld,omitempty"`
}

// Comment is one of the user's comments on lines of a file.
type Comment struct {
	Change  *CommentOnChange `json:"change,omitempty"`
	Path    string           `json:"path"`
	Line    int              `json:"line"`
	EndLine int              `json:"endLine,omitempty"`
	Lines   []string         `json:"lines"`          // what the user saw there
	More    int              `json:"more,omitempty"` // lines of the range that Lines leaves out
	SeenAt  int64            `json:"seenAt"`         // Unix ms
	Text    string           `json:"text"`
	// Selection is the words that are commented on, where not the whole lines.
	Selection *Selection `json:"selection,omitempty"`
}

// Selection is the text the user selected in a comment's lines. From is the
// place of its first character in the first line, counted from 0 in code points,
// and To the place after its last one in the last line. With Shown, Text, the
// places and Nth and Of are of what Markdown shows, not of the file's markup.
type Selection struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Text  string `json:"text"`          // long ones are cut in the middle, by the app
	Nth   int    `json:"nth,omitempty"` // which of the Of places in the lines that have Text
	Of    int    `json:"of,omitempty"`
	Shown bool   `json:"shown,omitempty"`
	// Source is where in the file's markup text selected as Shown is, as far as
	// the app could tell for certain.
	Source *Source `json:"source,omitempty"`
}

// Source is a selection's places in the source: a line, counted from 0 at the
// comment's, and a character in it, counted from 0 in code points. From is the
// first character's place and To the place after the last one's.
type Source struct {
	From []int `json:"from"`
	To   []int `json:"to,omitempty"`
}

// From names the agent that wrote the whole of a message. It is empty where
// the hub can't tell who did, and Mixed if prompts of several senders may be in it.
type From struct {
	Mixed bool   `json:"mixed,omitempty"`
	Agent string `json:"agent,omitempty"`
	Name  string `json:"name,omitempty"`
	// Event says that the message is noclip's notice about Agent, and what
	// happened. The text is then what the agent said, if anything.
	Event string `json:"event,omitempty"`
}
type UserMsg struct {
	Clip
	Source string `json:"source"`
	// Mid says that the harness took the message while a turn ran, so it starts none.
	Mid    bool    `json:"mid,omitempty"`
	Images []Image `json:"images,omitempty"`
	// Files are those the user attached through noclip. Only the hub sets them,
	// from its own records.
	Files []File `json:"files,omitempty"`
	// Comments are those the user sent with the words, which Text then is
	// alone. Only the hub sets them, from its own records.
	Comments []Comment `json:"comments,omitempty"`
	// From is set when not all of the message is the user's: an agent wrote
	// some of it, or may have. Only the hub sets it, from its own records.
	From *From `json:"from,omitempty"`
	// Interrupted says that the work before this message was cut off, and by
	// what, as hub.Agent.Interrupted does. Only the hub sets it, from its own records.
	Interrupted string `json:"interrupted,omitempty"`
	// Sends are the IDs of the prompts this message stands for, in the order
	// they were sent, for matching a box's live echoes in the hub. Not sent to
	// clients.
	Sends []string `json:"-"`
	// Parts are the texts of a message made of several texts and nothing else. If
	// there are as many as Sends, each is that prompt's. Not sent to clients.
	Parts []Part `json:"-"`
}

// Part is one of the prompts that the harness joined into a message. UID is what
// its Event would have as a row of its own.
type Part struct{ UID, Text string }
type Text struct {
	Clip
	// Links are the files that the text names, by how it names them.
	Links []Link `json:"links,omitempty"`
	// Older tabs send Links to Host, even automatic requests for pictures.
	BoxLinks []Link `json:"boxLinks,omitempty"`
	// ToUser says that the agent wrote it to the user and works on. It must stay in sight where the
	// steps around it are folded away.
	ToUser bool `json:"toUser,omitempty"`
	// Row is where the text's row stands in the session file Session, plus 1. 0
	// means that it isn't filed.
	Session string `json:"-"`
	Row     int64  `json:"-"`
}

// Link is a file that a text names, in a Markdown link or in code marks. Target
// is what is written there, and Path the file's absolute path.
type Link struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	filelink.Position
	// For a picture: the size of the file's now, and the picture as the agent
	// last read it in the same turn, before it wrote this.
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Seen   *Image `json:"seen,omitempty"`
}
type Thinking struct {
	Clip
	Hidden bool `json:"hidden,omitempty"`
	Ms     int  `json:"ms,omitempty"`
}
type ToolCall struct {
	Channel *ChannelCall `json:"channel,omitempty"`
	CallID  string       `json:"callId"`
	Name    string       `json:"name"`
	Label   string       `json:"label,omitempty"` // noclip's word for the tool, only to be shown in place of Name
	Tool    string       `json:"tool"`
	Title   string       `json:"title"`
	Path    string       `json:"path,omitempty"`
	To      string       `json:"to,omitempty"`
	Command *Clip        `json:"command,omitempty"`
	Range   *[2]int      `json:"range,omitempty"`
	// Line is where a read starts, if it says. Range is there only with a
	// count of lines too.
	Line       int        `json:"line,omitempty"`
	Query      string     `json:"query,omitempty"`
	Where      string     `json:"where,omitempty"`
	URL        string     `json:"url,omitempty"`
	Diff       *Diff      `json:"diff,omitempty"`
	ReplaceAll bool       `json:"replaceAll,omitempty"`
	Agent      *AgentRef  `json:"agent,omitempty"`
	Questions  []Question `json:"questions,omitempty"`
	Plan       []PlanItem `json:"plan,omitempty"`
	Proposal   *Proposal  `json:"proposal,omitempty"`
	Quiet      bool       `json:"quiet,omitempty"`
}
type AgentRef struct {
	Type   string `json:"type,omitempty"`
	Desc   string `json:"desc,omitempty"`
	Prompt *Clip  `json:"prompt,omitempty"`
}
type Question struct {
	Header   string   `json:"header,omitempty"`
	Question string   `json:"question"`
	Multiple bool     `json:"multiple,omitempty"`
	Options  []Option `json:"options,omitempty"`
}
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}
type PlanItem struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

// Proposal is a plan that the user is asked to approve. Sum is the same for the same
// text, whatever is cut from it: the harness reads the plan again as it's approved,
// and what the user approved can be another one than they saw.
type Proposal struct {
	Clip
	Sum string `json:"sum"`
}

// NewProposal takes a plan's whole text.
func NewProposal(text string) *Proposal {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return &Proposal{Clip{Text: text}, hex.EncodeToString(sum[:8])}
}

// Presented is the card under the step that printed a presentation.
// Deletion leaves only the printed pair and the deleted mark.
type Presented struct {
	Change   string `json:"change"`
	Revision int    `json:"revision"`
	Deleted  bool   `json:"deleted,omitempty"`
	*ChangeInfo
}

type ChangeInfo struct {
	Title   string `json:"title"`
	At      int64  `json:"at"`
	Files   int    `json:"files"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

type ToolResult struct {
	Presented *Presented     `json:"presented,omitempty"`
	Channel   *ChannelResult `json:"channel,omitempty"`
	CallID    string         `json:"callId"`
	Status    string         `json:"status"`
	Clip
	Lines   int     `json:"lines"`
	Exit    *int    `json:"exit,omitempty"`
	Diff    *Diff   `json:"diff,omitempty"`
	Created bool    `json:"created,omitempty"`
	Images  []Image `json:"images,omitempty"`
	Answers []QA    `json:"answers,omitempty"`
	AgentID string  `json:"agentId,omitempty"`
	// Script says that this is what a script printed. The commands it ran have
	// results of their own, with the same words.
	Script bool `json:"-"`
	// Approved is the plan that the user approved, in place of the text, and Said what
	// they said as they turned a call down. A tool can print the same words: they are
	// the user's only in the result of a Proposal.
	Approved *Proposal `json:"approved,omitempty"`
	Said     *Clip     `json:"said,omitempty"`
}

// QA is what the user answered to a question. Question is empty for one reply to
// several questions.
type QA struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}
type TaskUpdate struct {
	CallID  string `json:"callId,omitempty"`
	AgentID string `json:"agentId,omitempty"`
	Status  string `json:"status"`
	// Desc is what the subagent AgentID was started to do, as the report's own
	// summary names it. The call can be one that only wrote to it again.
	Desc string `json:"desc,omitempty"`
	Clip
}
type Notice struct {
	Code   string `json:"code"`
	Target string `json:"target,omitempty"`
	Clip
	Asked *Asked `json:"asked,omitempty"` // of the code "refused"
}

// Asked says what the agent asked of the user or of noclip, which couldn't pass it on. The
// words are the notice's text: the questions with their options, or the command, or why.
type Asked struct {
	// What is "question", "server" (a question from the MCP server From), "command",
	// "files", "access", or "other", whose text is only the request's name.
	What     string `json:"what"`
	From     string `json:"from,omitempty"`
	Subagent bool   `json:"subagent,omitempty"` // a subagent asked it
	Several  bool   `json:"several,omitempty"`  // questions
	Secret   bool   `json:"secret,omitempty"`   // the answer to one is
	// Of a command.
	Folder string `json:"folder,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type Boundary struct {
	Type string `json:"type"`
}
type Unknown struct {
	Type string `json:"type"`
}
type Diff struct {
	Files []FileDiff `json:"files"`
}
type FileDiff struct {
	Path    string `json:"path"`
	MoveTo  string `json:"moveTo,omitempty"`
	Op      string `json:"op"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Hunks   []Hunk `json:"hunks,omitempty"`
	More    *More  `json:"more,omitempty"`
	// A presented change can describe a file without showing its contents.
	Binary       bool   `json:"binary,omitempty"`
	OldMode      string `json:"oldMode,omitempty"`
	NewMode      string `json:"newMode,omitempty"`
	OldNoNewline bool   `json:"oldNoNewline,omitempty"`
	NewNoNewline bool   `json:"newNoNewline,omitempty"`
}
type Hunk struct {
	Old   [2]int   `json:"old"`
	New   [2]int   `json:"new"`
	Lines []string `json:"lines"`
}

func (e Event) body() (any, error) {
	bodies := []any{e.User, e.Text, e.Thinking, e.Call, e.Result, e.Task, e.Notice, e.Boundary, e.Unknown}
	kinds := []Kind{"user", "text", "thinking", "call", "result", "task", "notice", "boundary", "unknown"}
	var chosen any
	count := 0
	for i, b := range bodies {
		data, _ := json.Marshal(b)
		if string(data) != "null" {
			count++
			if kinds[i] == e.Kind {
				chosen = b
			}
		}
	}
	if count != 1 || chosen == nil {
		return nil, fmt.Errorf("invalid event union %q", e.Kind)
	}
	return chosen, nil
}
func (e Event) MarshalJSON() ([]byte, error) {
	body, err := e.body()
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	m["id"], err = json.Marshal(e.ID)
	if err != nil {
		return nil, err
	}
	m["kind"], _ = json.Marshal(e.Kind)
	if e.UID != "" {
		m["uid"], _ = json.Marshal(e.UID)
	}
	if !e.TS.IsZero() {
		m["ts"], _ = json.Marshal(e.TS)
	}
	return json.Marshal(m)
}
func (e *Event) UnmarshalJSON(b []byte) error {
	var env struct {
		ID   EventID   `json:"id"`
		UID  string    `json:"uid"`
		TS   time.Time `json:"ts"`
		Kind Kind      `json:"kind"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return err
	}
	*e = Event{ID: env.ID, UID: env.UID, TS: env.TS, Kind: env.Kind}
	var v any
	switch e.Kind {
	case "user":
		e.User = &UserMsg{}
		v = e.User
	case "text":
		e.Text = &Text{}
		v = e.Text
	case "thinking":
		e.Thinking = &Thinking{}
		v = e.Thinking
	case "call":
		e.Call = &ToolCall{}
		v = e.Call
	case "result":
		e.Result = &ToolResult{}
		v = e.Result
	case "task":
		e.Task = &TaskUpdate{}
		v = e.Task
	case "notice":
		e.Notice = &Notice{}
		v = e.Notice
	case "boundary":
		e.Boundary = &Boundary{}
		v = e.Boundary
	case "unknown":
		e.Unknown = &Unknown{}
		v = e.Unknown
	default:
		return fmt.Errorf("unknown event kind %q", e.Kind)
	}
	return json.Unmarshal(b, v)
}
