// Package agentwire defines names, uploads and answers shared by agents and the hub.
package agentwire

import "strings"

type Refusal struct {
	Code    string `json:"code"`
	Message string `json:"msg"`
}

func (e *Refusal) Error() string { return e.Code + ": " + e.Message }
func Refuse(code string) *Refusal {
	message := strings.ReplaceAll(code, "_", " ")
	return &Refusal{code, message}
}
