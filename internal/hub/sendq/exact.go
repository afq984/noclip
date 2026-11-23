package sendq

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
)

func validateExact(r Request, maxText int) error {
	hash, err := hex.DecodeString(str(r.Aim, "inputSha"))
	if err != nil || len(hash) != 32 {
		return Error("bad_request")
	}
	if raw, ok := r.Payload["answers"]; ok {
		if len(r.Payload) != 1 {
			return Error("bad_request")
		}
		data, _ := json.Marshal(raw)
		var answers []agentwire.Answer
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&answers) != nil || len(answers) == 0 || len(answers) > 192 {
			return Error("bad_request")
		}
		for _, answer := range answers {
			if answer.Q < 0 || !validExactText(answer.Text) || len(answer.Picks) == 0 && strings.TrimSpace(answer.Text) == "" {
				return Error("bad_request")
			}
			for _, pick := range answer.Picks {
				if pick < 0 {
					return Error("bad_request")
				}
			}
		}
		text, _ := exactParts(r.Payload)
		if len(text) > maxText {
			return Error("too_large")
		}
		return nil
	}
	option := str(r.Payload, "option")
	if option != "allow" && option != "deny" {
		return Error("bad_request")
	}
	for key, value := range r.Payload {
		switch key {
		case "option":
		case "reason":
			text, ok := value.(string)
			if !ok || option != "deny" || !validExactText(text) {
				return Error("bad_request")
			}
			if len(text) > maxText {
				return Error("too_large")
			}
		default:
			return Error("bad_request")
		}
	}
	return nil
}

func validExactText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, char := range text {
		if char == 127 || char < 32 && char != '\t' && char != '\n' {
			return false
		}
	}
	return true
}

func exactParts(payload map[string]any) (string, map[string]any) {
	raw, question := payload["answers"]
	if !question {
		return str(payload, "reason"), map[string]any{"option": payload["option"]}
	}
	data, _ := json.Marshal(raw)
	var answers []agentwire.Answer
	_ = json.Unmarshal(data, &answers)
	texts := make([]string, len(answers))
	for i := range answers {
		texts[i], answers[i].Text = answers[i].Text, ""
	}
	text, _ := json.Marshal(texts)
	return string(text), map[string]any{"answers": answers}
}

func decisionFor(s Send) agentwire.Decision {
	d := agentwire.Decision{InputSHA: str(s.Aim, "inputSha"), Behavior: str(s.Payload, "option"), Message: s.Text}
	if raw, ok := s.Payload["answers"]; ok {
		d.Behavior, d.Message = "allow", ""
		data, _ := json.Marshal(raw)
		_ = json.Unmarshal(data, &d.Answers)
		var texts []string
		if json.Unmarshal([]byte(s.Text), &texts) == nil && len(texts) == len(d.Answers) {
			for i := range d.Answers {
				d.Answers[i].Text = texts[i]
			}
		}
	}
	return d
}
