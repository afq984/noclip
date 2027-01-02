package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/msgwire"
)

func TestJSONReceipts(t *testing.T) {
	for _, args := range [][]string{{"start", "--json", "--name", "x", "--key", "k"}, {"send", "starter", "--key=k", "--json"}} {
		h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
			switch i {
			case 0:
				return ""
			case 1:
				return `{"ok":true,"agent":"x","receipt":"abc","run":"job"}` + "\n"
			default:
				return `{"ok":false,"error":"limit","message":"Retry later","retry_after":5,"retryAt":1234}` + "\n"
			}
		})
		code, out, errs := command(h.path, "hello", quick, args...)
		if code != done || !strings.Contains(out, `"receipt":"abc"`) || errs != "" {
			t.Fatal(code, out, errs)
		}
		for _, q := range h.got() {
			if q.Key != "k" || q.V != msgwire.ReceiptVersion {
				t.Fatal(q)
			}
		}
		code, out, errs = command(h.path, "hello", quick, args...)
		if code != refused || !strings.Contains(out, `"retry_after":5,"retryAt":1234`) || !strings.Contains(errs, "Retry later") {
			t.Fatal(code, out, errs)
		}
	}
}

func TestPolling(t *testing.T) {
	const some = `{"ok":true,"turns":[{"receipt":"a","state":"question","settled":true},{"receipt":"b","state":"running","settled":false}]}` + "\n"
	all := strings.Replace(some, `"running","settled":false`, `"error","settled":true`, 1)
	h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
		switch i {
		case 2:
			return ""
		case 3:
			return `{"ok":false,"error":"busy"}` + "\n"
		case 5:
			return all
		case 6:
			return `{"ok":false,"error":"bad_request","message":"old hub"}` + "\n"
		}
		return some
	})
	code, out, errs := command(h.path, "", quick, "wait", "a", "b")
	if code != done || !strings.Contains(out, "running") || errs != "" {
		t.Fatal(code, out, errs)
	}
	code, out, errs = command(h.path, "", quick, "wait", "--all", "--timeout", "0", "a", "b", "--json")
	if code != timedOut || !json.Valid([]byte(out)) || !strings.Contains(out, `"timedOut":true`) || !strings.Contains(out, "question") || !strings.Contains(out, "running") {
		t.Fatal(code, out, errs)
	}
	code, out, errs = command(h.path, "", quick, "wait", "a", "b", "--timeout", "3", "--all")
	if code != done || !strings.Contains(out, "error") {
		t.Fatal(code, out, errs)
	}
	code, out, errs = command(h.path, "", quick, "wait", "a", "b")
	if code != refused || !strings.Contains(errs, "old hub") {
		t.Fatal(code, out, errs)
	}
	for _, q := range h.got() {
		if q.Op != "wait" || q.Key != "" || strings.Join(q.Receipts, ",") != "a,b" {
			t.Fatal(q)
		}
	}
	for _, args := range [][]string{{"wait"}, {"wait", "a", "a"}, {"wait", ""}, {"wait", "a", "--timeout", "-1"}, {"send", "--key=", "starter"}} {
		if code, _, _ := command(h.path, "", quick, args...); code != misused {
			t.Fatal(args, code)
		}
	}
}

func TestPollDeadline(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), always("hold"))
	start := time.Now()
	code, out, errs := command(h.path, "", normal, "wait", "a", "--timeout", "1")
	if code != timedOut || !strings.Contains(out, "unknown") || time.Since(start) > 3*time.Second {
		t.Fatal(code, out, errs)
	}
}

func TestExplicitKeyUncertainty(t *testing.T) {
	for name, answer := range map[string]string{
		"absent": "", "lost": "", "busy": `{"error":"busy"}`, "token": `{"error":"token","message":"expired"}`,
		"rollback": `{"error":"bad_request","message":"` + msgwire.Unreadable + `"}`,
		"size":     `{"error":"bad_request","message":"` + msgwire.InvalidMessage + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s")
			if name != "absent" {
				if answer != "" {
					answer += "\n"
				}
				listen(t, path, always(answer))
			}
			args := []string{"send", "starter", "--key", "again"}
			text := "x"
			if name == "size" {
				text = strings.Repeat("x", 16385)
			} else {
				args = append(args, "--json")
			}
			code, _, errs := command(path, text, timing{50 * time.Millisecond, 100 * time.Millisecond, 10 * time.Millisecond}, args...)
			if code != unsure || !strings.Contains(errs, "earlier") || !strings.Contains(errs, "same --key") {
				t.Fatal(code, errs)
			}
		})
	}
	h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
		if i == 0 {
			return ""
		}
		return `{"error":"bad_request","message":"` + msgwire.KeyConflict + `"}` + "\n"
	})
	if code, _, errs := command(h.path, "x", quick, "send", "starter", "--key=k", "--json"); code != refused || !strings.Contains(errs, msgwire.KeyConflict) {
		t.Fatal(code, errs)
	}
}

func TestLastPoll(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
		if i == 0 {
			return `{"ok":true,"turns":[{"receipt":"a","state":"running"}]}` + "\n"
		}
		return `{"ok":true,"turns":[{"receipt":"a","state":"completed","settled":true}]}` + "\n"
	})
	code, out, _ := command(h.path, "", timing{time.Minute, time.Second, 2 * time.Second}, "wait", "a", "--timeout", "1")
	if code != done || !strings.Contains(out, "completed") || len(h.got()) != 2 {
		t.Fatal(code, out)
	}
}

func TestKeyedStartRefusal(t *testing.T) {
	const answer = `{"ok":false,"error":"bad_request","message":"That name, harness, model or effort can't be used. Nothing was started."}` + "\n"
	for _, lost := range []bool{false, true} {
		h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
			if lost && i == 0 {
				return ""
			}
			return answer
		})
		code, out, errs := command(h.path, "task", quick, "start", "--name", "helper", "--key", "k", "--json", "--model", "typo")
		if code != refused || out != answer || strings.Contains(errs, "Retry") {
			t.Fatal(code, out, errs)
		}
	}
}
