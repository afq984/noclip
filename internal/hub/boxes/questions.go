package boxes

// The open questions of an agent's turn, as the app shows them: the harness's
// words, made safe to show and cut to the contract's budgets (api.md §2.9).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/store"
)

const (
	maxQuestionItem = 1024 // one question, as encoded
	maxQuestionList = 3072 // and an agent's list of them
	// leastQuestion is as far as a question's text is cut while its header and
	// its answers' labels stay.
	leastQuestion = 64
)

func (c codec) question(payload []byte) adapter.Asked {
	if c.readAsked == nil {
		return adapter.Asked{}
	}
	return c.readAsked(payload)
}

// openQuestion picks from box_events q those still waiting for an answer: not
// withdrawn or answered since, nor closed by their turn's result.
const openQuestion = `q.kind='question' AND q.decision='applied' AND NOT EXISTS
	(SELECT 1 FROM box_events w INDEXED BY box_event_turn WHERE w.box=q.box AND w.instance=q.instance
	AND w.process=q.process AND w.turn=q.turn AND w.kind IN ('result','answer','withdrawn') AND w.decision='applied'
	AND (w.kind='result' AND w.end_offset>q.end_offset OR w.question=q.question
	AND (w.kind='answer' OR w.kind='withdrawn' AND w.end_offset>q.end_offset)))`

// readQuestions is run job's open questions, oldest first: those that fit, and
// how many more there are. Each is dated now. Only what is shown is read.
func readQuestions(ctx context.Context, db *store.Store, box, job string) (shown []hub.BoxQuestion, more int, err error) {
	open, err := openAt(ctx, db, box, job)
	if err != nil {
		return nil, 0, err
	}
	now := time.Now().UnixMilli()
	for i, at := range open {
		var payload []byte
		if err := db.DB.QueryRowContext(ctx, `SELECT payload FROM box_events
			WHERE box=? AND instance=? AND process=? AND stream=? AND end_offset=? AND ordinal=?`,
			box, at.instance, at.process, at.stream, at.end, at.ordinal).Scan(&payload); err != nil {
			return nil, 0, err
		}
		asked := codecs[at.harness].question(payload)
		q := fitQuestion(hub.BoxQuestion{ID: questionID(job, at.end), Kind: asked.Kind, Since: now, Parts: questionParts(asked),
			Clipped: slices.ContainsFunc(asked.Questions, hasPreview)})
		if encodedLen(append(shown, q)) > maxQuestionList {
			return shown, len(open) - i, nil
		}
		shown = append(shown, q)
	}
	return shown, 0, nil
}

// askedAt is when run a asked each of its open questions, by their IDs: the time
// of the tool call that asks, as calls has it from the session's file. The
// records have no time of their own.
func askedAt(ctx context.Context, db *store.Store, a AgentRun, calls map[string]time.Time) (map[string]int64, error) {
	open, err := openAt(ctx, db, a.Box, a.Run)
	if err != nil {
		return nil, err
	}
	asked := map[string]int64{}
	for _, at := range open {
		var call sql.NullString
		if err := db.DB.QueryRowContext(ctx, `SELECT correlation FROM box_events
			WHERE box=? AND instance=? AND process=? AND stream=? AND end_offset=? AND ordinal=?`,
			a.Box, at.instance, at.process, at.stream, at.end, at.ordinal).Scan(&call); err != nil {
			return nil, err
		}
		if when, ok := calls[call.String]; ok {
			asked[questionID(a.Run, at.end)] = pastMilli(when)
		}
	}
	return asked, nil
}

// hasPreview says that a question has more than its part shows.
func hasPreview(q agentwire.Question) bool {
	return slices.ContainsFunc(q.Options, func(o agentwire.QuestionOption) bool { return o.Preview != "" })
}

// ReadQuestion returns the whole of an agent's open question, for a plan one part
// with its text. It isn't ok if there's no such question or it has no words.
func ReadQuestion(ctx context.Context, db *store.Store, box, agent, id string) (parts []agentwire.Question, ok bool, err error) {
	var job, harness string
	var payload []byte
	end, _ := strconv.ParseInt(id[strings.LastIndexByte(id, '-')+1:], 10, 64)
	err = db.DB.QueryRowContext(ctx, `SELECT d.job,s.harness,q.payload FROM box_drivers d JOIN box_starts s USING(box,job)
		JOIN box_events q ON q.box=s.box AND q.instance=s.instance AND q.process=s.process AND q.turn=d.turn
		WHERE d.box=? AND d.agent=? AND q.stream='stdout' AND q.end_offset=? AND `+openQuestion, box, agent, end).Scan(&job, &harness, &payload)
	if errors.Is(err, sql.ErrNoRows) || err == nil && questionID(job, end) != id {
		return nil, false, nil
	}
	asked := codecs[harness].question(payload)
	if asked.Plan != "" {
		return []agentwire.Question{{Header: "Plan", Question: asked.Plan}}, true, err
	}
	return asked.Questions, asked.Kind == "ask", err
}

// questionID names a question to the app by where in its run's output it stands.
func questionID(job string, end int64) string { return fmt.Sprintf("q-%s-%d", job, end) }

// questionEnd is where that is. It isn't ok for the name of anything else.
func questionEnd(job, id string) (end int64, ok bool) {
	end, err := strconv.ParseInt(strings.TrimPrefix(id, "q-"+job+"-"), 10, 64)
	return end, err == nil && questionID(job, end) == id
}

// eventAt is where one event is kept.
type eventAt struct {
	harness, instance, stream string
	process, end, ordinal     int64
}

// openAt is where run job's open questions are, oldest first, their text unread.
func openAt(ctx context.Context, db *store.Store, box, job string) (open []eventAt, err error) {
	rows, err := db.DB.QueryContext(ctx, `SELECT s.harness,q.instance,q.process,q.stream,q.end_offset,q.ordinal
		FROM box_drivers d JOIN box_starts s USING(box,job)
		JOIN box_events q INDEXED BY box_event_turn
		ON q.box=s.box AND q.instance=s.instance AND q.process=s.process AND q.turn=d.turn
		WHERE d.box=? AND d.job=? AND `+openQuestion+` ORDER BY q.end_offset`, box, job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var at eventAt
		if err := rows.Scan(&at.harness, &at.instance, &at.process, &at.stream, &at.end, &at.ordinal); err != nil {
			return nil, err
		}
		open = append(open, at)
	}
	return open, rows.Err()
}

// dateQuestions keeps the date of a question the app already has.
func dateQuestions(now, old []hub.BoxQuestion) {
	for i := range now {
		for _, q := range old {
			if q.ID == now[i].ID {
				now[i].Since = q.Since
			}
		}
	}
}

// waits stands for whatever else an agent wants the user for, and for a damaged
// request.
const waits = "The agent is waiting for something that can't be answered here yet."

// questionParts are the words of a question, with control characters and direction
// marks made visible. A plan without its text has none, and the app says it.
func questionParts(asked adapter.Asked) (parts []hub.QuestionPart) {
	clean := agentwire.AskDisplay
	switch asked.Kind {
	case "plan":
		return []hub.QuestionPart{{Header: "Plan", Question: clean(asked.Plan)}}
	case "":
		return []hub.QuestionPart{{Question: waits}}
	}
	for _, q := range asked.Questions {
		p := hub.QuestionPart{Header: clean(q.Header), Question: clean(q.Question), Multiple: q.MultiSelect}
		for _, o := range q.Options {
			p.Options = append(p.Options, hub.QuestionChoice{Label: clean(o.Label), Description: clean(o.Description)})
		}
		parts = append(parts, p)
	}
	return parts
}

// fitQuestion cuts one that is too big: its answers' descriptions go first,
// then its questions' text, the longest first. Where the headers and labels of
// all don't fit, questions are left out from the end and counted; where not
// even the first one's do, only its text is left.
func fitQuestion(q hub.BoxQuestion) hub.BoxQuestion {
	if encodedLen(q) <= maxQuestionItem {
		return q
	}
	q.Clipped = true
	parts := slices.Clone(q.Parts)
	texts := make([][]rune, len(parts))
	for i, p := range parts {
		texts[i] = []rune(p.Question)
		texts[i] = texts[i][:min(len(texts[i]), maxQuestionItem)]
		parts[i].Options = nil
		for _, o := range p.Options {
			parts[i].Options = append(parts[i].Options, hub.QuestionChoice{Label: o.Label})
		}
	}
	fits := func(most int) bool {
		for i := range q.Parts {
			q.Parts[i].Question = string(texts[i][:min(len(texts[i]), most)])
		}
		return encodedLen(q) <= maxQuestionItem
	}
	for n := len(parts); n > 0; n-- {
		q.Parts, q.MoreParts = parts[:n], len(parts)-n
		if !fits(leastQuestion) {
			continue
		}
		for !fits(maxQuestionItem) {
			long := 0
			for i := range n {
				if len(texts[i]) > len(texts[long]) {
					long = i
				}
			}
			texts[long] = texts[long][:len(texts[long])*9/10]
		}
		return q
	}
	q.MoreParts = len(parts) - 1
	for text := texts[0]; ; text = text[:len(text)*9/10] {
		q.Parts = []hub.QuestionPart{{Question: string(text)}}
		if encodedLen(q) <= maxQuestionItem {
			return q
		}
	}
}

// encodedLen is v's size as the hub sends it.
func encodedLen(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}
