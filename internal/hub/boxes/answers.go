package boxes

// The user answers a question of an agent's from the app (docs/design/api.md §2.9).
// An answer goes at once, as an Interrupt does, and is written once. Only the hub's
// own record of the request says what is answered, a question that the agent asked
// with AskUserQuestion or a plan, and so which line goes: words never approve a plan.
// Nothing else gets one. A request for permission is no question here and is refused
// by itself.

import (
	"context"
	"database/sql"
	"errors"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/store"
)

// reply is what the user's answer goes to the harness as. What a question asks never
// changes, so it's made before the transaction that saves the answer.
type reply struct {
	end            int64  // where the question stands
	turn, question string // and what the harness calls them; empty if there's no such question
	refused        error  // why it can't go though the question waits
	line           inputLine
}

// errRefused is a refusal for good, for the reason it says.
type errRefused string

func (e errRefused) Error() string { return "refused: " + string(e) }

// replyTo reads the question that an answer is aimed at, and makes the answer's
// line. limit bounds the user's own words.
func (r records) replyTo(ctx context.Context, s boxSend, limit int) (a reply, err error) {
	var ok bool
	if a.end, ok = questionEnd(s.Run, s.Question); !ok {
		return a, nil
	}
	var harness string
	var payload []byte
	err = r.db.DB.QueryRowContext(ctx, `SELECT s.harness,q.turn,q.question,q.payload FROM box_starts s JOIN box_events q USING(box,instance,process)
		WHERE s.box=? AND s.job=? AND q.stream='stdout' AND q.end_offset=? AND q.kind='question' AND q.decision='applied'`,
		s.Box, s.Run, a.end).Scan(&harness, &a.turn, &a.question, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	codec := codecs[harness]
	asked := codec.question(payload)
	size := len(s.Text)
	for _, part := range s.Answers {
		size += len(part.Text)
	}
	with := adapter.Answer{Text: s.Text, Approve: s.Approve}
	fits := s.Text != "" || s.Approve == (asked.Kind == "plan")
	if fits && s.Answers != nil {
		with.Values, fits = agentwire.QuestionAnswers(asked.Questions, s.Answers)
	}
	switch {
	case asked.Kind == "" || codec.answerLine == nil:
		a.refused = errRefused("not_supported")
	case size > limit:
		a.refused = errRefused("too_large")
	case !fits:
		a.refused = sendError("bad_request")
	default:
		q := s.request()
		a.line, err = codec.answerLine(asked, adapter.LineID(s.Box, q.Source, q.Key), a.question, with)
	}
	return a, err
}

// claimed picks the request that has the question q of the run d: the first answer
// that was saved, unless the box said that nothing of it was written.
const claimed = `FROM box_requests r INDEXED BY box_question_claim
	WHERE r.box=q.box AND r.job=d.job AND r.turn=q.turn AND r.question=q.question AND r.claimed=1`

// check says for which reason an answer to k can't go.
func (a reply) check(ctx context.Context, c *sql.Conn, k child) (reason string, err error) {
	if a.question == "" {
		return "question_gone", nil
	}
	var open, taken, answered bool
	if err := c.QueryRowContext(ctx, `SELECT s.harness,q.turn IS d.turn AND `+openQuestion+`,EXISTS (SELECT 1 `+claimed+`),
		EXISTS (SELECT 1 FROM box_events a INDEXED BY box_event_turn WHERE a.box=q.box AND a.instance=q.instance AND a.process=q.process
			AND a.turn=q.turn AND a.question=q.question AND a.kind='answer' AND a.decision='applied')
		FROM box_events q JOIN box_drivers d ON d.box=q.box AND d.job=?
		WHERE q.box=? AND q.instance=? AND q.process=? AND q.stream='stdout' AND q.end_offset=? AND q.kind='question'`,
		k.Job, k.Box, k.Instance, k.Process, a.end).Scan(&open, &taken, &answered); err != nil {
		return "", err
	}
	switch refused, _ := errors.AsType[errRefused](a.refused); {
	case refused == "not_supported":
		return string(refused), nil
	case answered || open && taken:
		return "question_answered", nil
	case !open:
		return "question_gone", nil
	case refused != "":
		return string(refused), nil
	}
	return "", a.refused
}

// MaxBy bounds a device's name as encoded, for the budget of a state (api.md §2.9).
const MaxBy = 128

// answeredBy is the name of the device whose answer a question has.
func answeredBy(ctx context.Context, db *store.Store, s boxSend) (name string, err error) {
	end, _ := questionEnd(s.Run, s.Question)
	err = db.DB.QueryRowContext(ctx, `SELECT name FROM devices WHERE id IN (SELECT (SELECT r.source `+claimed+`)
		FROM box_starts d JOIN box_events q USING(box,instance,process)
		WHERE d.box=? AND d.job=? AND q.stream='stdout' AND q.end_offset=? AND q.kind='question')`, s.Box, s.Run, end).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	cut := []rune(agentwire.FilenameDisplay(name))
	for encodedLen(string(cut)) > MaxBy {
		cut = cut[:len(cut)-1]
	}
	return string(cut), err
}
