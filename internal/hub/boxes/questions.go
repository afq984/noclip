package boxes

// The open questions of an agent's turn, as the app shows them: the harness's
// words, cut to the contract's budgets (api.md §2.9).

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

const (
	maxQuestionItem = 1024 // one question, as encoded
	maxQuestionList = 3072 // and an agent's list of them
)

// openQuestion picks from box_events q those still waiting for an answer: not
// withdrawn or answered since, nor closed by their turn's result.
const openQuestion = `q.kind='question' AND q.decision='applied' AND NOT EXISTS
	(SELECT 1 FROM box_events w INDEXED BY box_event_turn WHERE w.box=q.box AND w.instance=q.instance
	AND w.process=q.process AND w.turn=q.turn AND w.kind IN ('result','answer','withdrawn') AND w.decision='applied'
	AND (w.kind='result' AND w.end_offset>q.end_offset OR w.question=q.question
	AND (w.kind='answer' OR w.kind='withdrawn' AND w.end_offset>q.end_offset)))`

// readQuestions is run job's open questions, oldest first: those that fit, and
// how many more there are. Each is dated now.
func readQuestions(ctx context.Context, db *store.Store, box, job string) (shown []hub.BoxQuestion, more int, err error) {
	rows, err := db.DB.QueryContext(ctx, `SELECT q.end_offset,q.payload FROM box_drivers d JOIN box_starts s USING(box,job)
		JOIN box_events q INDEXED BY box_event_turn
		ON q.box=s.box AND q.instance=s.instance AND q.process=s.process AND q.turn=d.turn
		WHERE d.box=? AND d.job=? AND `+openQuestion+` ORDER BY q.end_offset`, box, job)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	now := time.Now().UnixMilli()
	for rows.Next() {
		var end int64
		var payload []byte
		if err := rows.Scan(&end, &payload); err != nil {
			return nil, 0, err
		}
		if more > 0 { // the list is full
			more++
			continue
		}
		q := fitQuestion(hub.BoxQuestion{ID: fmt.Sprintf("q-%s-%d", job, end), Since: now, Parts: questionParts(payload)})
		if encodedLen(append(shown, q)) > maxQuestionList {
			more = 1
			continue
		}
		shown = append(shown, q)
	}
	return shown, more, rows.Err()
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

// questionParts reads what Claude Code asked. Anything else it wants the user
// for, or a damaged request, is named and no more.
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
	for _, q := range asked.Input.Questions {
		parts = append(parts, hub.QuestionPart{Header: q.Header, Question: q.Question, Multiple: q.MultiSelect, Options: q.Options})
	}
	switch {
	case len(parts) > 0:
		return parts
	case asked.Input.Plan != "":
		return []hub.QuestionPart{{Header: "Plan", Question: asked.Input.Plan}}
	}
	return []hub.QuestionPart{{Question: "Claude Code is waiting for you: " + asked.Tool}}
}

// fitQuestion keeps of one that is too big only as much of its first part's
// text as fits, and marks it clipped.
func fitQuestion(q hub.BoxQuestion) hub.BoxQuestion {
	if encodedLen(q) <= maxQuestionItem {
		return q
	}
	text := []rune(q.Parts[0].Question)
	text = text[:min(len(text), maxQuestionItem)]
	for {
		q = hub.BoxQuestion{ID: q.ID, Since: q.Since, Parts: []hub.QuestionPart{{Question: string(text)}}, Clipped: true}
		if encodedLen(q) <= maxQuestionItem {
			return q
		}
		text = text[:len(text)*9/10]
	}
}

// encodedLen is v's size as the hub sends it.
func encodedLen(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}
