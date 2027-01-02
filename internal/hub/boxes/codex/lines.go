// Package codex speaks the app-server stdio protocol. The hub saves the
// bytes before dispatch and decides which step, if any, to send next.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/pelletier/go-toml/v2"
)

const maxID = 256 // bytes in a turn ID or a server request ID, before JSON quoting

const LineVersion = "noclip-codex-line/1"

type Start struct {
	Thread, Folder, Instructions, Programs string
	Model, Effort                          string // empty for what Codex's settings or the thread have
	Project                                string // what Project says of Folder
	FullAccess                             bool   // runs everything without a sandbox and never asks first
	NoSuggest                              bool   // turns suggest off, which WithoutSuggest must allow
}

type object = map[string]any

var integer = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var ErrInput = errors.New("codex: invalid input")

func directory(s string) bool {
	return len(s) < 4096 && path.IsAbs(s) && path.Clean(s) == s && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func (s Start) valid() bool {
	return directory(s.Folder) && (s.Project == "" || directory(s.Project)) && (s.Thread == "" || uuid.MatchString(s.Thread)) && utf8.ValidString(s.Model+s.Effort) && utf8.ValidString(s.Instructions)
}

// Command leaves the run's messaging credentials to the hub.
func Command(home string, s Start) (client.Command, error) {
	h, ok := harness.Lookup(harness.Codex)
	if !ok || !directory(home) || !s.valid() {
		return client.Command{}, ErrInput
	}
	search := "/usr/local/bin:/usr/bin:/bin"
	if s.Programs != "" {
		if !directory(s.Programs) || strings.Contains(s.Programs, ":") {
			return client.Command{}, ErrInput
		}
		search = s.Programs + ":" + search
	}
	args := []string{path.Join(home, h.Command), "app-server", "--stdio"}
	if s.NoSuggest {
		args = append(args, "--disable", suggest)
	}
	if s.FullAccess {
		if s.Project != "" {
			key, _ := json.Marshal(s.Project)
			// TOML, unlike JSON, forbids a literal DEL in a quoted key.
			quoted := strings.ReplaceAll(string(key), "\x7f", `\u007f`)
			args = append(args, "-c", `projects={`+quoted+`={trust_level="trusted"}}`)
		}
	}
	return client.Command{Args: args, Dir: s.Folder, Env: []string{"HOME=" + home, "PATH=" + search, "LANG=C.UTF-8"}}, nil
}

// Project is the project of a folder that a start with full access has to call
// trusted for this process, or "" to leave it to Codex.
var Project = ops.Func[string, string]{Name: "codex.project", Errors: []error{ErrInput},
	Do: func(_ context.Context, home, folder string) (string, error) {
		if !directory(home) || !directory(folder) {
			return "", ErrInput
		}
		return processProject(home, folder), nil
	}}

// Ops is all that the hub does in a home with a Codex of its own.
var Ops = []ops.Served{Project, Installed, WithoutSuggest, LoggedOut, since, earlier, Took, Filed}

// Installed says whether Codex is where Command starts it. A box that began before it had Codex
// there, or under a hub that started it elsewhere, gets it when it's restarted.
var Installed = ops.Func[struct{}, bool]{Name: "codex.installed",
	Do: func(_ context.Context, home string, _ struct{}) (bool, error) {
		h, ok := harness.Lookup(harness.Codex)
		if !ok || !directory(home) {
			return false, ErrInput
		}
		_, err := os.Stat(filepath.Join(home, h.Command))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}}

// LoggedOut says that Codex has no login in this home and needs one: its login isn't there, and its
// settings name neither another place for that nor another provider. What can't be told isn't said.
var LoggedOut = ops.Func[struct{}, bool]{Name: "codex.loggedOut",
	Do: func(_ context.Context, home string, _ struct{}) (bool, error) {
		if _, err := os.Lstat(filepath.Join(home, ".codex", "auth.json")); !errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		for _, file := range []string{filepath.Join(home, ".codex", "config.toml"), "/etc/codex/config.toml"} {
			var config struct {
				Provider string `toml:"model_provider"`
				Store    string `toml:"cli_auth_credentials_store"`
				Profile  string // which can name them too
			}
			if settings(file, &config) != nil || config.Profile != "" ||
				cmp.Or(config.Provider, "openai") != "openai" || cmp.Or(config.Store, "file") != "file" {
				return false, nil
			}
		}
		return true, nil
	}}

// settings has v say what a file of Codex's settings does. One that isn't there says nothing.
func settings(file string, v any) error {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return cmp.Or(err, ErrInput)
	}
	return toml.NewDecoder(f).Decode(v)
}

// Codex takes trust from the repository root, or the working folder
// outside a repository. A command-line setting wins over config.toml,
// so defer to Codex if the user declined trust or we cannot tell.
func processProject(home, folder string) string {
	var config struct {
		Projects map[string]struct {
			Trust string `toml:"trust_level"`
		}
	}
	if settings(filepath.Join(home, ".codex", "config.toml"), &config) != nil {
		return ""
	}
	// A nested repository or submodule still belongs to its enclosing folder.
	untrusted := func(dir string) bool { return config.Projects[dir].Trust == "untrusted" }
	for dir := folder; ; dir = filepath.Dir(dir) {
		if untrusted(dir) {
			return ""
		}
		if dir == "/" {
			break
		}
	}
	for dir := folder; ; dir = filepath.Dir(dir) {
		marker := filepath.Join(dir, ".git")
		info, err := os.Lstat(marker)
		if errors.Is(err, os.ErrNotExist) {
			if dir == "/" {
				return folder
			}
			continue
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			info, err = os.Stat(marker)
		}
		if err != nil {
			return ""
		}
		if info.IsDir() {
			return dir
		}
		// Codex also consults the main repository for a linked worktree.
		if !info.Mode().IsRegular() {
			return ""
		}
		admin := gitDirectory(marker, "gitdir: ")
		if admin == "" {
			return ""
		}
		file := filepath.Join(admin, "commondir")
		if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
			return dir // submodule or separate Git directory
		}
		common := gitDirectory(file, "")
		if common == "" || untrusted(common) || untrusted(filepath.Dir(common)) {
			return ""
		}
		return dir
	}
}

// Git stores absolute paths or paths relative to the file naming them.
// Never run Git or wait on a pipe supplied by the working folder.
func gitDirectory(file, prefix string) string {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 8192))
	name, ok := strings.CutPrefix(strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), prefix)
	if err != nil || !ok || name == "" || len(name) >= 4096 || strings.ContainsAny(name, "\r\n") || !utf8.ValidString(name) {
		return ""
	}
	if !filepath.IsAbs(name) {
		name = filepath.Dir(file) + "/" + name
	}
	dir, err := filepath.EvalSymlinks(name)
	if err != nil {
		return ""
	}
	info, err = os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

func request(id, method string, params object) (adapter.Line, error) {
	if !uuid.MatchString(id) {
		return adapter.Line{}, ErrInput
	}
	b, err := json.Marshal(object{"id": method + ":" + id, "method": method, "params": params})
	return adapter.Line{ID: id, Bytes: append(b, '\n')}, err
}

func InitializeLine(id string) (adapter.Line, error) {
	return request(id, "initialize", object{"clientInfo": object{"name": "noclip", "version": "1"}})
}

// ThreadLine is one journaled write after initialize succeeds. A new thread is in the app-server's
// own folder, which Command names, and the line doesn't: Codex saves a folder that it's asked to
// start a thread in, with leave to write there, as one that the user trusts, and then runs what the
// settings in that folder name. It doesn't for a thread/resume.
func ThreadLine(id string, s Start) (adapter.Line, error) {
	if !s.valid() {
		return adapter.Line{}, ErrInput
	}
	method, p := "thread/start", object{"developerInstructions": s.Instructions}
	if s.Model != "" {
		p["model"] = s.Model
	}
	if s.Effort != "" {
		p["config"] = object{"model_reasoning_effort": s.Effort}
	}
	if s.FullAccess {
		p["approvalPolicy"], p["sandbox"] = "never", "danger-full-access"
	}
	if s.Thread != "" {
		method, p["threadId"], p["cwd"], p["excludeTurns"] = "thread/resume", s.Thread, s.Folder, true
	}
	line, err := request(id, method, p)
	if err == nil {
		line.Bytes = append([]byte("{\"method\":\"initialized\"}\n"), line.Bytes...)
	}
	return line, err
}

// PromptLine begins a turn. A model and an effort are for this turn and those after it, and Codex
// keeps the one that isn't named, also with another model that doesn't have that effort. The skill
// is the one that the text names, or nil.
func PromptLine(id, thread, text string, skill *Skill, model, effort string) (adapter.Line, error) {
	if !uuid.MatchString(thread) || text == "" || !utf8.ValidString(text) || !skill.good() {
		return adapter.Line{}, ErrInput
	}
	p := object{"threadId": thread, "clientUserMessageId": id, "input": textInput(text, skill)}
	for name, v := range map[string]string{"model": model, "effort": effort} {
		if v != "" {
			p[name] = v
		}
	}
	return request(id, "turn/start", p)
}

// SteerLine puts a message into this turn, if it's still the open one.
func SteerLine(id, thread, turn, text string, skill *Skill) (adapter.Line, error) {
	if !uuid.MatchString(thread) || turn == "" || len(turn) > maxID || !utf8.ValidString(turn) || text == "" || !utf8.ValidString(text) || !skill.good() {
		return adapter.Line{}, ErrInput
	}
	return request(id, steer, object{"threadId": thread, "expectedTurnId": turn, "clientUserMessageId": id, "input": textInput(text, skill)})
}

const steer = "turn/steer"

// Steers says whether this is a SteerLine.
func Steers(line []byte) bool {
	var l struct{ Method string }
	return json.Unmarshal(line, &l) == nil && l.Method == steer
}

func textInput(text string, skill *Skill) []object {
	in := []object{{"type": "text", "text": text, "text_elements": []any{}}}
	if skill != nil {
		in = append(in, object{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	return in
}

// PromptText is the text of a PromptLine or a SteerLine, the command that a CompactLine or a
// ReviewLine is, or "" for any other line.
func PromptText(line []byte) string {
	text, _ := prompted(line)
	return text
}

// LineRuns is the command of a CompactLine or a ReviewLine, or "" for any other line.
func LineRuns(line []byte) string {
	var said struct{ Method string }
	json.Unmarshal(line, &said)
	return map[string]string{compactStart: Compact, reviewStart: Review}[said.Method]
}

// PromptSkill is the skill that goes with that text, or nil.
func PromptSkill(line []byte) *Skill {
	_, skill := prompted(line)
	return skill
}

func prompted(line []byte) (text string, skill *Skill) {
	var said struct {
		Method string
		Params struct {
			Input  []struct{ Type, Text, Name, Path string }
			Target struct{ Instructions string }
		}
	}
	switch {
	case json.Unmarshal(line, &said) != nil:
		return "", nil
	case said.Method == compactStart:
		return "/" + Compact, nil
	case said.Method == reviewStart:
		return strings.TrimSpace("/" + Review + " " + said.Params.Target.Instructions), nil
	case len(said.Params.Input) == 0:
		return "", nil
	}
	in := said.Params.Input
	switch {
	case len(in) == 2 && in[1].Type == "skill":
		skill = &Skill{Name: in[1].Name, Path: in[1].Path}
	case len(in) != 1:
		return "", nil
	}
	return in[0].Text, skill
}

func InterruptLine(id, thread, turn string) (adapter.Line, error) {
	if !uuid.MatchString(thread) || turn == "" || len(turn) > maxID || !utf8.ValidString(turn) {
		return adapter.Line{}, ErrInput
	}
	return request(id, "turn/interrupt", object{"threadId": thread, "turnId": turn})
}

// Preserve the direction and type of server IDs, even beyond float64 precision.
func serverID(id json.RawMessage) string {
	if len(id) <= maxID && integer.Match(id) {
		return string(id)
	}
	var s *string
	if !utf8.Valid(id) || json.Unmarshal(id, &s) != nil || s == nil || len(*s) > maxID {
		return ""
	}
	b, _ := json.Marshal(*s)
	return string(b)
}

// RefuseLine answers even unfamiliar methods. Only the server ID goes on
// the wire. The hub supplies the journal UUID in Line.ID before saving.
func RefuseLine(id, request, method string) (adapter.Line, error) {
	server := serverID(json.RawMessage(request))
	if !uuid.MatchString(id) || server == "" || method == "" {
		return adapter.Line{}, ErrInput
	}
	b, err := json.Marshal(object{"id": json.RawMessage(server), "error": object{"code": -32601, "message": "Unsupported request"}})
	return adapter.Line{ID: id, Bytes: append(b, '\n')}, err
}
