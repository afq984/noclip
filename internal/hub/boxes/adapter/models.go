package adapter

import (
	"strings"
	"unicode"
)

// Model is an entry of a harness's list, in the hub's words.
type Model struct {
	Value       string   `json:"value"` // what to ask for it with
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
	Usual       string   `json:"usual,omitempty"` // the effort that goes with it if none is picked
}

const MaxModels = 50 // of the most room that an entry can take, some 32 KiB

// Word says whether s can name a model or an effort in a request.
func Word(s string) bool {
	return s != "" && len(s) <= 128 && !strings.ContainsFunc(s, unicode.IsControl)
}
