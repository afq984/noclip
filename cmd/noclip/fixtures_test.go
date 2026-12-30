package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var tracedIP = regexp.MustCompile(`(?:inet_addr\(|inet_pton\(AF_INET6, )"([^"]+)"`)

func nonLoopbackTraces(log string) []string {
	var bad []string
	for _, line := range strings.Split(log, "\n") {
		for _, match := range tracedIP.FindAllStringSubmatch(line, -1) {
			if ip := net.ParseIP(match[1]); ip == nil || !ip.IsLoopback() {
				bad = append(bad, line)
				break
			}
		}
	}
	return bad
}

func write(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, b, mode); e != nil {
		t.Fatal(e)
	}
}
func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
