// Package codex maps Codex rollouts and locates their files.
package codex

import (
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const uuid = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var rollout = regexp.MustCompile(`^rollout-.+-(` + uuid + `(?:_` + uuid + `)?)\.jsonl$`)

func RolloutID(name string) string {
	m := rollout.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return m[1]
}
func rolloutFDs(codexHome, proc string, pid int) []string {
	if pid <= 0 {
		return nil
	}
	root := filepath.Join(codexHome, "sessions")
	entries, _ := os.ReadDir(filepath.Join(proc, strconv.Itoa(pid), "fd"))
	var paths []string
	for _, d := range entries {
		target, e := os.Readlink(filepath.Join(proc, strconv.Itoa(pid), "fd", d.Name()))
		if e != nil || !filepath.IsAbs(target) {
			continue
		}
		p, e := jsonl.Contained(root, target)
		if e != nil || RolloutID(filepath.Base(p)) == "" {
			continue
		}
		info, e := os.Stat(p)
		if e == nil && info.Mode().IsRegular() {
			paths = append(paths, p)
		}
	}

	return paths
}

func FD(home, proc string, pid int) (path, key string) {
	codexHome, err := processCodexHome(home, proc, pid)
	if err != nil {
		codexHome = filepath.Join(home, ".codex")
	}
	paths := rolloutFDs(codexHome, proc, pid)
	sort.Slice(paths, func(i, j int) bool { return filepath.Base(paths[i]) > filepath.Base(paths[j]) })
	if len(paths) == 0 {
		return "", ""
	}
	return paths[0], "codex/" + RolloutID(filepath.Base(paths[0]))
}

// Find visits date directories in descending order, choosing the greatest name
// in the first day that contains the requested session or segment.
func Find(home, id string) (string, error)        { return find(home, id, false) }
func FindSession(home, id string) (string, error) { return find(home, id, true) }
func find(home, id string, segments bool) (string, error) {
	if _, e := transcript.ParseKey("codex/" + id); e != nil {
		return "", os.ErrNotExist
	}
	root := filepath.Join(home, ".codex/sessions")
	var visit func(string, int) (string, error)
	visit = func(dir string, depth int) (string, error) {
		entries, e := os.ReadDir(dir)
		if e != nil {
			return "", os.ErrNotExist
		}
		for i := len(entries) - 1; i >= 0; i-- {
			name := entries[i].Name()
			// The name first: following links costs a call for each part of
			// the path, and a home has thousands of rollouts.
			if depth < 3 {
				n := 2
				if depth == 0 {
					n = 4
				}
				if len(name) != n {
					continue
				}
				if _, e = strconv.Atoi(name); e != nil {
					continue
				}
			} else if !strings.Contains(strings.ToLower(name), strings.ToLower(id)) {
				continue
			} else if got := RolloutID(name); got != id && !(segments && strings.HasPrefix(strings.ToLower(got), strings.ToLower(id)+"_")) {
				continue
			}
			p, e := jsonl.Contained(root, filepath.Join(dir, name))
			if e != nil {
				continue
			}
			if depth < 3 {
				if path, e := visit(p, depth+1); e == nil {
					return path, nil
				}
			} else if info, e := os.Stat(p); e == nil && info.Mode().IsRegular() {
				return p, nil
			}
		}
		return "", os.ErrNotExist
	}
	return visit(root, 0)
}
