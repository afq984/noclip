package boxes

// The comments the user writes on the lines of a file, sent with a message
// to an agent. The agent gets them written out under the user's words and
// send_comments keeps them as sent, so that the conversation shows them as
// comments.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/changes"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
)

// What a message takes of comments, as welcome.boxes.comments says. They're
// never cut, so they fit a client message and a page of the conversation.
// CommentBytes counts the message's text and each comment's path, lines, text and
// selected text.
const (
	CommentBytes = 16 << 10
	CommentCount = 30

	quotedLines, quotedRunes = 10, 500
)

func badComment(c transcript.Comment) bool {
	badLine := func(line string) bool {
		return utf8.RuneCountInString(line) > quotedRunes || !clean(line) || strings.Contains(line, "\n")
	}
	if a := c.Change; a != nil {
		_, ok := changes.Number(a.ID)
		if !ok || a.Revision <= 0 || c.Path == "" || filepath.IsAbs(c.Path) || len(a.Marks) != len(c.Lines) || len(a.Marks) == 0 ||
			strings.Trim(a.Marks, " +-") != "" || a.Old != (a.Marks[0] == '-') || c.EndLine < 0 ||
			c.EndLine == 0 && (a.EndOld || len(c.Lines) > 1 || c.More > 0) ||
			c.EndLine != 0 && (a.Old == a.EndOld && c.EndLine <= c.Line || c.More == 0 && (len(c.Lines) < 2 || a.EndOld != (a.Marks[len(a.Marks)-1] == '-'))) {
			return true
		}
	} else if !filepath.IsAbs(c.Path) || c.EndLine != 0 && c.EndLine <= c.Line {
		return true
	}
	return !clean(c.Path) || strings.ContainsAny(c.Path, "\n\t") ||
		c.Line < 1 || c.More < 0 || c.SeenAt < 0 ||
		len(c.Lines) < 1 || len(c.Lines) > quotedLines || slices.ContainsFunc(c.Lines, badLine) ||
		c.Text == "" || !clean(c.Text) || c.Selection != nil && badSelection(c)
}

// badSelection checks what c.Selection says by itself: it isn't held against the
// lines, which can be cut.
func badSelection(c transcript.Comment) bool {
	s := c.Selection
	// In one line of the file, the first character comes before the last.
	ordered := c.EndLine != 0 || s.Shown || s.From < s.To
	return s.Text == "" || utf8.RuneCountInString(s.Text) > quotedRunes || !clean(s.Text) ||
		s.From < 0 || s.To < 1 || !ordered ||
		(s.Nth != 0 || s.Of != 0) && (s.Nth < 1 || s.Nth > s.Of || s.Of < 2) ||
		s.Source != nil && (!s.Shown || badSource(*s.Source, max(c.EndLine-c.Line, 0)))
}

// badSource checks a selection's places in the source of a comment whose last
// line is last lines after its first.
func badSource(s transcript.Source, last int) bool {
	bad := func(at []int) bool { return len(at) != 2 || at[0] < 0 || at[0] > last || at[1] < 0 }
	return bad(s.From) || s.To != nil && (bad(s.To) || s.To[1] < 1 || slices.Compare(s.To, s.From) <= 0)
}

func commentsFit(words string, comments []transcript.Comment) bool {
	if len(comments) == 0 {
		return true
	}
	n := len(words)
	for _, c := range comments {
		n += len(c.Path) + len(c.Text)
		for _, line := range c.Lines {
			n += len(line)
		}
		if c.Selection != nil {
			n += len(c.Selection.Text)
		}
	}
	return len(comments) <= CommentCount && n <= CommentBytes
}

// withoutSource is comments as a message's digest has them. A hub that didn't
// know a selection's source saved the message without it, and the app that sends
// it again to a newer one has the same message.
func withoutSource(comments []transcript.Comment) []transcript.Comment {
	out := slices.Clone(comments)
	for i, c := range out {
		if c.Change == nil && c.Selection != nil && c.Selection.Source != nil {
			s := *c.Selection
			s.Source = nil
			out[i].Selection = &s
		}
	}
	return out
}

// commentLine names the side as well as the number in a diff. The
// last row of a selection can have a smaller number than its first.
func commentLine(c transcript.Comment, end bool) string {
	n := c.Line
	if end {
		n = c.EndLine
	}
	line := "line " + strconv.Itoa(n)
	if a := c.Change; a != nil {
		if !end && a.Old || end && a.EndOld {
			return "old " + line
		}
		return "new " + line
	}
	return line
}

// withComments is the user's words and, under them, their comments written out.
func withComments(words string, comments []transcript.Comment) string {
	var b strings.Builder
	if words != "" {
		b.WriteString(words + "\n\n")
	}
	plural := "s"
	if len(comments) == 1 {
		plural = ""
	}
	fmt.Fprintf(&b, "%d comment%s on files. %s", len(comments), plural, transcript.CommentsNote)
	for i, c := range comments {
		at := commentLine(c, false)
		if c.EndLine != 0 {
			at = fmt.Sprintf("lines %d-%d", c.Line, c.EndLine)
		}
		lines := c.Lines
		if a := c.Change; a != nil {
			at = fmt.Sprintf("change %s, revision %d, %s", a.ID, a.Revision, commentLine(c, false))
			if c.EndLine != 0 {
				at += " to " + commentLine(c, true)
			}
			lines = slices.Clone(c.Lines)
			for i, line := range lines {
				lines[i] = a.Marks[i:i+1] + line
			}
		}
		// The time is in the hub's zone, which is the host agent's.
		quoted := lines
		if c.Selection != nil {
			quoted = append(slices.Clone(quoted), c.Selection.Text)
		}
		fence := fence(quoted)
		fmt.Fprintf(&b, "\n\n%d. %s, %s (seen at %s):\n%s\n%s\n%s\n", i+1, printable(c.Path), at,
			time.UnixMilli(c.SeenAt).Format("15:04"), fence, strings.Join(lines, "\n"), fence)
		if c.More > 0 {
			plural := "s"
			if c.More == 1 {
				plural = ""
			}
			fmt.Fprintf(&b, "(%d more line%s)\n", c.More, plural)
		}
		if s := c.Selection; s != nil {
			fmt.Fprintf(&b, "%s:\n%s\n%s\n%s\n", selected(c), fence, s.Text, fence)
		}
		b.WriteString("Comment: " + c.Text)
	}
	return b.String()
}

// shownAt says where text selected in what Markdown shows is in the source of a
// comment that begins at line, as far as that is known.
func shownAt(line int, s *transcript.Source) string {
	const shown = ", as shown without the markup"
	switch {
	case s == nil:
		return "Selected" + shown
	case s.To == nil:
		return fmt.Sprintf("Selected, from line %d, character %d", line+s.From[0], s.From[1]+1) + shown
	case s.To[0] != s.From[0]:
		return fmt.Sprintf("Selected, from line %d, character %d, to line %d, character %d",
			line+s.From[0], s.From[1]+1, line+s.To[0], s.To[1]) + shown
	case s.To[1] == s.From[1]+1:
		return fmt.Sprintf("Selected in line %d, character %d", line+s.From[0], s.To[1]) + shown
	}
	return fmt.Sprintf("Selected in line %d, characters %d-%d", line+s.From[0], s.From[1]+1, s.To[1]) + shown
}

// selected says where c's selected text is, counting characters from 1 with the
// last one included, as people do.
func selected(c transcript.Comment) string {
	s := c.Selection
	var at string
	switch {
	case s.Shown:
		at = shownAt(c.Line, s.Source)
	case c.EndLine != 0:
		at = fmt.Sprintf("Selected, from %s, character %d, to %s, character %d", commentLine(c, false), s.From+1, commentLine(c, true), s.To)
	case s.To == s.From+1:
		at = fmt.Sprintf("Selected in %s, character %d", commentLine(c, false), s.To)
	default:
		at = fmt.Sprintf("Selected in %s, characters %d-%d", commentLine(c, false), s.From+1, s.To)
	}
	if s.Of != 0 {
		at += fmt.Sprintf(" (%s of %d there)", ordinal(s.Nth), s.Of)
	}
	return at
}

func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

// fence is a run of tildes that nothing in the lines can end: longer than any in
// them. Wherever it stands, as a reader may break a line where a file has U+2028
// and the like.
func fence(lines []string) string {
	n := 3
	for _, line := range lines {
		run := 0
		for _, r := range line {
			if r == '~' {
				run++
				n = max(n, run+1)
			} else {
				run = 0
			}
		}
	}
	return strings.Repeat("~", n)
}

// saveComments records the comments of the message s, whose whole text is said:
// the table has a digest of it, which nothing reads.
func saveComments(ctx context.Context, c *sql.Conn, s boxSend, said string) error {
	list, err := json.Marshal(s.Comments)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(said))
	_, err = c.ExecContext(ctx, "INSERT INTO send_comments(box,source,request_key,said_sha,words,comments) VALUES(?,?,?,?,?,?)",
		s.Box, s.Device, s.request().Key, sum[:], s.Text, string(list))
	return err
}

// A draft on another device may outlive the change. Its quote still
// belongs to the message. The marker no longer knows how many revisions
// there were. A live change, however, must already have that revision.
func checkRevisions(ctx context.Context, c *sql.Conn, s boxSend) error {
	for _, comment := range s.Comments {
		a := comment.Change
		if a == nil {
			continue
		}
		n, _ := changes.Number(a.ID)
		var ok bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM presented_changes WHERE box=?1 AND number=?2 AND
   (deleted OR EXISTS(SELECT 1 FROM change_revisions WHERE box=?1 AND number=?2 AND revision=?3)))`, s.Box, n, a.Revision).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return sendError("not_found")
		}
	}
	return nil
}

type SentChangeComment struct {
	At      int64              `json:"at"`
	Agent   string             `json:"agent"`
	Comment transcript.Comment `json:"comment"`
}

// ChangeComments reads the same quotes as the conversation. A later
// cancellation or refusal removes that message's comments from this view.
func ChangeComments(ctx context.Context, db *store.Store, box string, n int64, rev int) ([]SentChangeComment, error) {
	out := []SentChangeComment{}
	id := fmt.Sprintf("c%d", n)
	err := db.Tx(ctx, func(c *sql.Conn) error {
		var found int
		if err := c.QueryRowContext(ctx, "SELECT 1 FROM change_revisions WHERE box=? AND number=? AND revision=?", box, n, rev).Scan(&found); err != nil {
			return err
		}
		rows, err := c.QueryContext(ctx, `SELECT m.accepted_at,m.agent,c.comments,`+sentReceipts+`
    FROM send_comments c JOIN box_requests r USING(box,source,request_key)
    JOIN box_sends m ON m.box=r.box AND m.hub_id=r.hub_id
    LEFT JOIN box_inputs i USING(box,source,request_key)
    WHERE c.box=? AND r.state<>'discarded' AND i.outcome IS NOT 'notWritten'
    AND EXISTS(SELECT 1 FROM json_each(c.comments) WHERE value->>'$.change.id'=?)
    ORDER BY m.accepted_at,r.hub_id`, box, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SentChangeComment
			var raw string
			var said int
			if err := rows.Scan(&item.At, &item.Agent, &raw, &said); err != nil {
				return err
			}
			if said&saidStarted == 0 && said&(saidRefused|8|16) != 0 {
				continue
			}
			var comments []transcript.Comment
			if json.Unmarshal([]byte(raw), &comments) != nil {
				return changes.ErrUnreadable
			}
			for _, comment := range comments {
				if comment.Change != nil && comment.Change.ID == id {
					item.Comment = comment
					out = append(out, item)
				}
			}
		}
		return rows.Err()
	})
	return out, err
}
