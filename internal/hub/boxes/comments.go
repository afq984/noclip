package boxes

// The comments the user writes on the lines of a host file, sent with a message
// to a host agent. The agent gets them written out under the user's words;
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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/transcript"
)

// What a message takes of comments, as welcome.boxes.comments says. They're
// never cut, so they fit a client message and a page of the conversation.
// CommentBytes counts the message's text and each comment's path, lines and text.
const (
	CommentBytes = 16 << 10
	CommentCount = 30

	quotedLines, quotedRunes = 10, 500
)

func badComment(c transcript.Comment) bool {
	badLine := func(line string) bool {
		return utf8.RuneCountInString(line) > quotedRunes || !clean(line) || strings.Contains(line, "\n")
	}
	return !filepath.IsAbs(c.Path) || !clean(c.Path) || strings.ContainsAny(c.Path, "\n\t") ||
		c.Line < 1 || c.EndLine != 0 && c.EndLine <= c.Line || c.More < 0 || c.SeenAt < 0 ||
		len(c.Lines) < 1 || len(c.Lines) > quotedLines || slices.ContainsFunc(c.Lines, badLine) ||
		c.Text == "" || !clean(c.Text)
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
	}
	return len(comments) <= CommentCount && n <= CommentBytes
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
		at := fmt.Sprintf("line %d", c.Line)
		if c.EndLine != 0 {
			at = fmt.Sprintf("lines %d-%d", c.Line, c.EndLine)
		}
		// The time is in the hub's zone, which is the host agent's.
		fence := fence(c.Lines)
		fmt.Fprintf(&b, "\n\n%d. %s, %s (seen at %s):\n%s\n%s\n%s\n", i+1, printable(c.Path), at,
			time.UnixMilli(c.SeenAt).Format("15:04"), fence, strings.Join(c.Lines, "\n"), fence)
		if c.More > 0 {
			plural := "s"
			if c.More == 1 {
				plural = ""
			}
			fmt.Fprintf(&b, "(%d more line%s)\n", c.More, plural)
		}
		b.WriteString("Comment: " + c.Text)
	}
	return b.String()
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
