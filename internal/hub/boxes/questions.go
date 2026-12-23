package boxes

// The open questions of an agent's turn, as the app shows them: the harness's
// words, made safe to show and cut to the contract's budgets (api.md §2.9).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

const (
	maxQuestionItem = 1024 // one question, as encoded
	maxQuestionList = 3072 // and an agent's list of them
	// leastQuestion is as far as a question's text is cut while its header and
	// its answers' labels stay.
	leastQuestion = 64
)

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
		q := fitQuestion(hub.BoxQuestion{ID: fmt.Sprintf("q-%s-%d", job, at.end), Since: now, Parts: questionParts(payload)})
		if encodedLen(append(shown, q)) > maxQuestionList {
			return shown, len(open) - i, nil
		}
		shown = append(shown, q)
	}
	return shown, 0, nil
}

// eventAt is where one event is kept.
type eventAt struct {
	instance, stream      string
	process, end, ordinal int64
}

// openAt is where run job's open questions are, oldest first, their text unread.
func openAt(ctx context.Context, db *store.Store, box, job string) (open []eventAt, err error) {
	rows, err := db.DB.QueryContext(ctx, `SELECT q.instance,q.process,q.stream,q.end_offset,q.ordinal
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
		if err := rows.Scan(&at.instance, &at.process, &at.stream, &at.end, &at.ordinal); err != nil {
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

// questionParts reads what Claude Code asked, with control characters and
// direction marks made visible. Anything else it wants the user for, or a
// damaged request, is named and no more.
func questionParts(payload []byte) (parts []hub.QuestionPart) {
	var asked struct {
		Tool  string `json:"tool_name"`
		Input struct {
			Plan      string `json:"plan"`
			Questions []struct {
				Header, Question string
				MultiSelect      bool
				Options          []hub.QuestionChoice
			} `json:"questions"`
		} `json:"input"`
	}
	json.Unmarshal(payload, &asked)
	clean := agentwire.AskDisplay
	waiting := clean("Claude Code is waiting for you: " + asked.Tool)
	for _, q := range asked.Input.Questions {
		for i := range q.Options {
			q.Options[i] = hub.QuestionChoice{Label: clean(q.Options[i].Label), Description: clean(q.Options[i].Description)}
		}
		parts = append(parts, hub.QuestionPart{Header: clean(q.Header), Question: cmp.Or(clean(q.Question), waiting),
			Multiple: q.MultiSelect, Options: q.Options})
	}
	switch {
	case len(parts) > 0:
		return parts
	case asked.Input.Plan != "":
		return []hub.QuestionPart{{Header: "Plan", Question: clean(asked.Input.Plan)}}
	}
	return []hub.QuestionPart{{Question: waiting}}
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
