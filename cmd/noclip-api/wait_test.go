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
