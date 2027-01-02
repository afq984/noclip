package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
)

// After the host program dies, its agents are resumed at once. Each goes on in a
// new run of the same session and folder, with the environment and token of now.
func TestResumeAgent(t *testing.T) {
	f := hostFleet(t)
	f.s.Host.RunKey = []byte("key")
	f.s.Host.Env = []string{"SSH_AUTH_SOCK=/run/old"}
	// Each run of the stand-in leaves its environment in a file.
	said := t.TempDir()
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\n/usr/bin/env >"+said+"/$$.tmp; /bin/mv "+said+"/$$.tmp "+said+"/$$.env\n"+
		"set -- "+said+"\nexport PATH=/usr/bin:/bin\n"+answers+"while read -r line; do :; done\n"), 0700))
	work := filepath.Join(f.s.Home, "work")
	check(t, os.Mkdir(work, 0700))
	var made []StartedAgent
	for n := range 3 {
		got, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: strconv.Itoa(n),
			Box: launch.HostID, Harness: "claude", Folder: "work"})
		check(t, err)
		made = append(made, got)
		until(t, "a start", func() bool { return strings.HasPrefix(f.run(t, launch.HostID, got.Agent), "ready open") })
	}
	ask := func(a StartedAgent, key string) AgentResume {
		return AgentResume{Device: "dev_phone", Key: key, Box: launch.HostID, Agent: a.Agent, Run: a.Run}
	}
	resume := func(q AgentResume) (string, error) { return f.m.ResumeAgent(context.Background(), f.s, q) }
	if _, err := resume(ask(made[0], "early")); !errors.Is(err, AgentState("live")) {
		t.Fatal(err)
	}
	driver := func(agent string) hub.Agent {
		a, err := readAgent(t.Context(), f.db, launch.HostID, agent)
		check(t, err)
		return a
	}

	started := driver(made[0].Agent).Driver.StartedAt
	if now := time.Now().UnixMilli(); started <= 0 || started > now {
		t.Fatal("started at ", started)
	}
	_, err := f.unit(launch.HostID, "stop") // it kills the program
	check(t, err)
	for _, a := range made {
		until(t, "an ended run", func() bool { d := driver(a.Agent).Driver; return d.State == "stopped" && d.Resume })
	}
	envs, err := filepath.Glob(said + "/*.env")
	check(t, err)
	f.s.Host.Env = []string{"SSH_AUTH_SOCK=/run/new"}
	// The folder has to be there still.
	check(t, os.Rename(work, work+".away"))
	if _, err := resume(ask(made[0], "gone")); !errors.Is(err, ErrFolder) {
		t.Fatal(err)
	}
	check(t, os.Symlink(work+".away", work))
	if _, err := resume(ask(made[0], "linked")); !errors.Is(err, ErrFolder) {
		t.Fatal(err)
	}
	check(t, os.Remove(work))
	check(t, os.Rename(work+".away", work))

	runs := make([]string, len(made))
	var calls sync.WaitGroup
	for i, a := range made {
		calls.Go(func() {
			var err error
			if runs[i], err = resume(ask(a, "go"+a.Agent)); err != nil {
				t.Error(a.Agent, err)
			}
		})
	}
	calls.Wait()
	if t.Failed() {
		return
	}
	for i, a := range made {
		until(t, "a resumed run", func() bool { return strings.HasPrefix(f.run(t, launch.HostID, a.Agent), "ready open") })
		now := driver(a.Agent)
		if now.Driver.Run != runs[i] || runs[i] == a.Run || now.Cwd != driver(made[0].Agent).Cwd ||
			now.Driver.StartedAt < started+1 { // the Resume's own, saved for the next hub
			t.Fatalf("%+v", now)
		}
	}
	all, err := filepath.Glob(said + "/*.env")
	check(t, err)
	tokens := map[string]bool{}
	for _, path := range all {
		b, err := os.ReadFile(path)
		check(t, err)
		old := false
		for _, was := range envs {
			old = old || was == path
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			if name, value, _ := strings.Cut(line, "="); name == "NOCLIP_MSG_TOKEN" {
				tokens[value] = true
			}
		}
		if !old && !strings.Contains("\n"+string(b), "\nSSH_AUTH_SOCK=/run/new\n") {
			t.Fatalf("an old environment:\n%s", b)
		}
	}
	if len(all) != 6 || len(tokens) != 6 {
		t.Fatal(len(all), "runs,", len(tokens), "tokens")
	}

	// An old run can't be resumed, though the agent may be.
	if _, err := resume(ask(made[0], "old")); !errors.Is(err, AgentState("run_changed")) {
		t.Fatal(err)
	}
	// A repeat is the same run, and its key asks nothing else.
	if again, err := resume(ask(made[1], "go"+made[1].Agent)); err != nil || again != runs[1] {
		t.Fatal(again, err)
	}
	if _, err := resume(ask(made[2], "go"+made[1].Agent)); !errors.Is(err, ErrKeyReused) {
		t.Fatal(err)
	}
}

// In a box a folder can go between two runs, as a bind mount does that's taken
// away. The box says so, and the agent stays as it is.
func TestResumeWithoutFolder(t *testing.T) {
	ownBindDir(t)
	f := newFleet(t, 1)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nset -- "+t.TempDir()+"\nexport PATH=/usr/bin:/bin\n"+answers+idles), 0700))
	q := creation()
	q.Key, q.Harnesses = "folder", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	f.ids = append(f.ids, made.ID)
	check(t, f.m.SetRunning(t.Context(), made.ID, f.s, true))
	f.opened(t, made.ID)
	code := filepath.Join(f.s.Home, "code")
	check(t, os.Mkdir(code, 0700))
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "new", Box: made.ID, Harness: "claude", Folder: "code"})
	check(t, err)
	f.ready(t, made.ID, a.Agent)
	f.stopAgent(t, made.ID, a.Agent)
	f.ended(t, made.ID, a.Agent)
	check(t, os.Rename(code, code+".away"))
	again := AgentResume{Device: "dev_phone", Key: "resume", Box: made.ID, Agent: a.Agent, Run: a.Run}
	_, err = f.m.ResumeAgent(t.Context(), f.s, again)
	if e, ok := errors.AsType[*FolderError](err); !ok || *e != (FolderError{Why: "missing", Folder: "~/code"}) {
		t.Fatal(err)
	}
	if d := f.driverOf(t, made.ID, a.Agent); d.Run != a.Run || d.State != "stopped" || !d.Resume {
		t.Fatalf("%+v", d)
	}
	check(t, os.Rename(code+".away", code))
	_, err = f.m.ResumeAgent(t.Context(), f.s, again)
	check(t, err)
	f.ready(t, made.ID, a.Agent)

	// The box has a folder of the old bind mount instead of it.
	work := bindDir + "/w/work"
	check(t, os.MkdirAll(work+"/part", 0700))
	run := f.m.invocation(made.ID)
	f.reportBinds(t, made.ID, run, givenBind("/w/work"))
	b, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "bound", Box: made.ID, Harness: "claude", Folder: work})
	check(t, err)
	f.ready(t, made.ID, b.Agent)
	f.stopAgent(t, made.ID, b.Agent)
	f.ended(t, made.ID, b.Agent)
	f.reportBinds(t, made.ID, run, givenBind("/w/work/part"))
	again = AgentResume{Device: "dev_phone", Key: "bound again", Box: made.ID, Agent: b.Agent, Run: b.Run}
	_, err = f.m.ResumeAgent(t.Context(), f.s, again)
	if e, ok := errors.AsType[*FolderError](err); !ok || *e != (FolderError{Why: "missing", Folder: work}) {
		t.Fatal(err)
	}
	f.reportBinds(t, made.ID, run, givenBind("/w/work"))
	_, err = f.m.ResumeAgent(t.Context(), f.s, again)
	check(t, err)
	f.ready(t, made.ID, b.Agent)
}

func TestAutomaticResume(t *testing.T) {
	f := hostFleet(t)
	f.s.Host.RunKey = []byte("key")
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	script := "#!/bin/sh\nset -- " + t.TempDir() + "\nexport PATH=/usr/bin:/bin\n" + answers
	check(t, os.WriteFile(cli, []byte(script+"echo broken\n"+idles), 0700))
	ctx := t.Context()
	a, err := f.m.StartAgent(ctx, f.s, AgentStart{Device: "dev_phone", Key: "new", Box: launch.HostID, Harness: "claude"})
	check(t, err)
	if d := f.ended(t, launch.HostID, a.Agent); d.CutOff != "protocol" || !d.Resume {
		t.Fatal(d)
	}
	q := AgentResume{Device: "dev_phone", Key: "resume", Box: launch.HostID, Agent: a.Agent, Run: a.Run}
	if _, err = f.m.ResumeAgent(ctx, f.s, q); !errors.Is(err, Refusal("record_missing")) {
		t.Fatalf("missing record: %v", err)
	}
	v, err := f.m.viewRecord(ctx, viewKey{box: launch.HostID, agent: a.Agent})
	check(t, err)
	path := filepath.Join(f.s.Home, ".claude/projects/-tmp", v.session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	check(t, os.WriteFile(path, []byte("{}\n"), 0600))
	check(t, os.WriteFile(cli, []byte(script+idles), 0700))
	next, err := f.m.ResumeAgent(ctx, f.s, q)
	check(t, err)
	f.ready(t, launch.HostID, a.Agent)
	if d := f.driverOf(t, launch.HostID, a.Agent); d.Run != next || d.CutOff != "" || d.BadLine != nil {
		t.Fatal(d)
	}
	f.stopAgent(t, launch.HostID, a.Agent)
}

// An agent of Host can go on when its conversation can be shown, so also when its file is a
// link out of Claude Code's folder. Where it isn't clear which file it is, nobody says there's none.
func TestHasRecordOnHost(t *testing.T) {
	f := hostFleet(t)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nset -- "+t.TempDir()+"\nexport PATH=/usr/bin:/bin\n"+answers+idles), 0700))
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "new", Box: launch.HostID, Harness: "claude"})
	check(t, err)
	f.ready(t, launch.HostID, a.Agent)
	f.stopAgent(t, launch.HostID, a.Agent)
	f.ended(t, launch.HostID, a.Agent)
	is := func(when string, want bool) {
		t.Helper()
		if found, err := f.m.HasRecord(t.Context(), launch.HostID, a.Agent, a.Run); found != want || err != nil {
			t.Errorf("%s: %v, %v", when, found, err)
		}
	}
	v, err := f.m.viewRecord(t.Context(), viewKey{box: launch.HostID, agent: a.Agent})
	check(t, err)
	projects := filepath.Join(f.s.Home, ".claude/projects")
	check(t, os.RemoveAll(projects))
	is("no projects", false)
	path := filepath.Join(projects, "-tmp", v.session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	is("no file", false)
	away := filepath.Join(t.TempDir(), "away.jsonl")
	check(t, os.WriteFile(away, nil, 0600))
	check(t, os.Symlink(away, path))
	is("an empty file", false)
	check(t, os.WriteFile(away, []byte("{}\n"), 0600))
	is("a link out of projects", true)
	other := filepath.Join(projects, "-other", v.session+".jsonl")
	check(t, os.Mkdir(filepath.Dir(other), 0700))
	check(t, os.Link(away, other))
	is("the same file twice", true)
	check(t, os.Remove(other))
	check(t, os.WriteFile(other, []byte("{}\n"), 0600))
	if found, err := f.m.HasRecord(t.Context(), launch.HostID, a.Agent, a.Run); found || err == nil {
		t.Errorf("two files: %v, %v", found, err)
	}
}

// A message the app sends right after its agent.resume, while the new run has no
// process yet, is held for that run: it goes in once, or ends with the run.
func TestSendToResumingAgent(t *testing.T) {
	f := newPlayers(t)
	for i, box := range []string{launch.HostID, f.made} {
		t.Run(box, func(t *testing.T) {
			a := f.owner(t, box, "again"+strconv.Itoa(i))
			// f.stopAgent has one key for an agent: a second stop would repeat the first.
			stop := func() {
				t.Helper()
				run := f.driverOf(t, box, a.Agent).Run
				check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + run, Box: box, Agent: a.Agent, Run: run}))
				f.ended(t, box, a.Agent)
			}
			post := func(q Send) SendState {
				t.Helper()
				s, err := f.m.Send(t.Context(), q, 1<<10, 8)
				check(t, err)
				if s.Reason != "" {
					t.Fatal(s)
				}
				return s
			}
			// The resume is held where the run is saved and has no process.
			stop()
			saved, going := make(chan struct{}), make(chan struct{})
			atStartSaved = func(i startIntent) {
				if i.Operation == "resume" {
					close(saved)
					<-going
				}
			}
			type answer struct {
				run string
				err error
			}
			resuming := make(chan answer, 1)
			aim := AgentResume{Device: "dev_phone", Key: "first" + box, Box: box, Agent: a.Agent, Run: a.Run}
			go func() {
				run, err := f.m.ResumeAgent(context.Background(), f.s, aim)
				resuming <- answer{run, err}
			}()
			<-saved
			var run string
			check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent=? AND disposition='starting'", box, a.Agent).Scan(&run))
			first := Send{Device: "dev_phone", RID: randomRID(), Box: box, Agent: a.Agent, Run: run, Kind: "text", Text: "first"}
			second := first
			second.RID, second.Text = randomRID(), "second"
			post(first)
			post(second)
			post(first) // the same again is the same message
			close(going)
			got := <-resuming
			atStartSaved = func(startIntent) {}
			check(t, got.err)
			next := StartedAgent{a.Agent, got.run}
			f.heard(t, a, "second")
			a = next
			said := f.heard(t, a, "first")
			if strings.Count(said, "first") != 1 {
				t.Fatal(said)
			}
			// A resume that gets nowhere ends what waits for it.
			cli := filepath.Join(f.s.Home, ".local/bin/claude")
			script, err := os.ReadFile(cli)
			check(t, err)
			defer func() { check(t, os.WriteFile(cli, script, 0700)) }()
			stop()
			check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0700))
			failing, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "fails" + box, Box: box, Agent: a.Agent, Run: a.Run})
			check(t, err)
			q := Send{Device: "dev_phone", RID: randomRID(), Box: box, Agent: a.Agent, Run: failing, Kind: "text", Text: "lost?"}
			s, err := f.m.Send(t.Context(), q, 1<<10, 8)
			check(t, err)
			until(t, "the message to be given up", func() bool {
				var ok bool
				s, ok, err = ReadSend(t.Context(), f.db, q.Device, q.RID)
				check(t, err)
				return ok && s.State == "done"
			})
			if s.Outcome == "delivered" || s.Reason == "" {
				t.Fatal(s)
			}
		})
	}
}

// A box.send that asks for a resume resumes its stopped agent once and is held
// for the new run, as is every other that names the run that had ended.
func TestSendResumes(t *testing.T) {
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	for i, box := range []string{launch.HostID, f.made} {
		t.Run(box, func(t *testing.T) {
			a := f.owner(t, box, "resumes"+strconv.Itoa(i))
			var resumes atomic.Int32
			var refuse error
			resume := func(ctx context.Context, q AgentResume) (string, error) {
				if refuse != nil {
					return "", refuse
				}
				resumes.Add(1)
				return f.m.ResumeAgent(ctx, f.s, q)
			}
			send := func(run, text string) Send {
				return Send{Device: "dev_phone", RID: randomRID(), Box: box, Agent: a.Agent, Run: run, Kind: "text", Text: text, Resume: resume}
			}
			post := func(q Send) SendState {
				t.Helper()
				s, err := f.m.Send(t.Context(), q, 1<<10, 8)
				check(t, err)
				return s
			}
			stop := func() (run string) {
				t.Helper()
				run = f.driverOf(t, box, a.Agent).Run
				check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + run, Box: box, Agent: a.Agent, Run: run}))
				f.ended(t, box, a.Agent)
				return run
			}
			// Of a running agent it says nothing.
			if s := post(send(a.Run, "running")); s.Reason != "" || s.Run != a.Run || resumes.Load() != 0 {
				t.Fatal(s, resumes.Load())
			}
			f.heard(t, a, "running")
			ended := stop()

			// A refusal saves nothing, and neither does a message too old to go.
			refuse = Refusal("session_held")
			q := send(ended, "first")
			_, err := f.m.Send(t.Context(), q, 1<<10, 8)
			if got, ok := errors.AsType[ResumeRefused](err); !ok || !errors.Is(got, Refusal("session_held")) {
				t.Fatal(err)
			}
			if _, saved, err := ReadSend(t.Context(), f.db, q.Device, q.RID); saved || err != nil {
				t.Fatal("saved a refused one", err)
			}
			refuse = nil
			old := send(ended, "old")
			old.HeldMS = sendMaxHeld + 1
			if s := post(old); s.Reason != "held_too_long" || s.Run != "" || resumes.Load() != 0 {
				t.Fatal(s, resumes.Load())
			}

			// Nor does one whose file is gone, or the change that it comments on.
			gone := send(ended, "with a file")
			gone.Blocks = json.RawMessage(`[{"blob":"blb_aaaaaaaaaaaaaaaa"}]`)
			if s := post(gone); s.Reason != "file_gone" || s.Run != "" || resumes.Load() != 0 {
				t.Fatal(s, resumes.Load())
			}
			about := send(ended, "about a change")
			about.Comments = asJSON([]transcript.Comment{{Path: "x", Line: 1, Lines: []string{"new"}, Text: "Why?",
				Change: &transcript.CommentOnChange{ID: "c9", Revision: 1, Marks: "+"}}})
			if _, err := f.m.Send(t.Context(), about, 1<<10, 8); err == nil || err.Error() != "not_found" || resumes.Load() != 0 {
				t.Fatal(err, resumes.Load())
			}

			first := post(q)
			if first.Reason != "" || first.Run == "" || first.Run == ended || resumes.Load() != 1 {
				t.Fatal(first, resumes.Load())
			}
			// The same again, another from the ended run, and another device's.
			if again := post(q); again.Run != first.Run || again.Reason != "" || resumes.Load() != 1 {
				t.Fatal(again, resumes.Load())
			}
			second := send(ended, "second")
			if s := post(second); s.Run != first.Run || s.Reason != "" || resumes.Load() != 1 {
				t.Fatal(s, resumes.Load())
			}
			said := f.heard(t, a, "first")
			f.heard(t, a, "second")
			if strings.Count(said, "first") != 1 {
				t.Fatal(said)
			}
			// Under the rid, another message is still a conflict.
			other := q
			other.Text = "other"
			if _, err := f.m.Send(t.Context(), other, 1<<10, 8); err == nil || err.Error() != "rid_conflict" {
				t.Fatal(err)
			}
			// Two at once, as from two devices: one resume gives both their run.
			stop()
			asked := make(chan struct{})
			var both sync.WaitGroup
			together := make([]SendState, 2)
			for i := range together {
				q := send(first.Run, "third"+strconv.Itoa(i))
				q.Resume = func(ctx context.Context, r AgentResume) (string, error) {
					<-asked // both have seen the run ended
					return f.m.ResumeAgent(ctx, f.s, r)
				}
				both.Go(func() { together[i] = post(q) })
			}
			close(asked)
			both.Wait()
			if x, y := together[0], together[1]; x.Run != y.Run || x.Run == first.Run || x.Reason+y.Reason != "" {
				t.Fatal(together)
			}
			// Two runs later it isn't the successor's.
			if s := post(send(ended, "late")); s.Reason != "run_changed" || resumes.Load() != 1 {
				t.Fatal(s, resumes.Load())
			}
		})
	}
}

// A box that stops takes its agents' senders with it, so what agents and noclip
// have held for an agent stays for its next run. The user's own message is shown
// as not sent, as ever.
func TestBoxStopKeepsAgentMessages(t *testing.T) {
	f := newPlayers(t)
	for i, box := range []string{launch.HostID, f.made} {
		t.Run(box, func(t *testing.T) {
			boss := f.owner(t, box, "keeps"+strconv.Itoa(i))
			f.keys++
			made := f.request(t, box, boss, msgwire.Request{Op: "start", Key: "kid" + box, Name: "kid", Text: "Look."})
			if !made.OK {
				t.Fatal(made)
			}
			f.heard(t, boss, "An agent you started ended its turn")
			kid := f.up(t, box, made.Agent)
			// The kid's next run never gets ready: what's sent to it waits.
			cli := filepath.Join(f.s.Home, ".local/bin/claude")
			script, err := os.ReadFile(cli)
			check(t, err)
			defer func() { check(t, os.WriteFile(cli, script, 0700)) }()
			resume := func(a StartedAgent, key string) StartedAgent {
				t.Helper()
				run, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: key + box, Box: box, Agent: a.Agent, Run: a.Run})
				check(t, err)
				return StartedAgent{a.Agent, run}
			}
			stop := func(a StartedAgent) {
				t.Helper()
				check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + a.Run, Box: box, Agent: a.Agent, Run: a.Run}))
				f.ended(t, box, a.Agent)
			}
			stop(kid)
			quiet := []byte("#!/bin/sh\nexec /bin/cat >/dev/null\n")
			check(t, os.WriteFile(cli, quiet, 0700))
			kid = resume(kid, "quiet")
			sent := f.request(t, box, boss, msgwire.Request{Op: "send", Key: "waits" + box, To: kid.Agent, Text: "waits for you"})
			if !sent.OK {
				t.Fatal(sent)
			}
			q := Send{Device: "dev_phone", RID: randomRID(), Box: box, Agent: kid.Agent, Run: kid.Run, Kind: "text", Text: "the user's"}
			s, err := f.m.Send(t.Context(), q, 1<<10, 8)
			check(t, err)
			held := func() (n int) {
				t.Helper()
				check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_requests r JOIN box_starts s USING(box,job)
					WHERE r.box=? AND s.agent=? AND r.state='held'`, box, kid.Agent).Scan(&n))
				return n
			}
			if s.Reason != "" || held() != 2 {
				t.Fatal(s, held())
			}
			check(t, f.m.SetRunning(t.Context(), box, f.s, false))
			s, _, err = ReadSend(t.Context(), f.db, q.Device, q.RID)
			check(t, err)
			if s.Reason == "" || held() != 1 {
				t.Fatal(s, held())
			}
			check(t, f.m.SetRunning(t.Context(), box, f.s, true))
			f.opened(t, box)
			check(t, os.WriteFile(cli, script, 0700))
			boss = resume(f.current(t, box, boss.Agent), "receiver")
			f.ready(t, box, boss.Agent)
			status := func(want, run string) {
				t.Helper()
				a := f.request(t, box, boss, msgwire.Request{Op: "wait", Receipts: []string{sent.Receipt}})
				if !a.OK || len(a.Turns) != 1 {
					t.Fatal(a)
				}
				row := a.Turns[0]
				if row.State != want || row.Run != run || row.Settled != (want == "completed") || want == "kept" && !strings.Contains(row.Detail, "Do not resend") {
					t.Fatalf("want %s %s, got %+v", want, run, row)
				}
			}
			status("kept", sent.Run)
			// Neither a run that ends by itself nor one the user stops, both before
			// it's ready, loses the message.
			check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0700))
			kid = resume(f.current(t, box, kid.Agent), "exits")
			f.ended(t, box, kid.Agent)
			if held() != 1 {
				t.Fatal("after a run that exited:", held())
			}
			check(t, os.WriteFile(cli, quiet, 0700))
			status("kept", sent.Run)
			next := resume(f.current(t, box, kid.Agent), "stopped")
			status("queued", sent.Run)
			stop(next)
			status("kept", sent.Run)
			if held() != 1 {
				t.Fatal("after a run that was stopped:", held())
			}
			check(t, os.WriteFile(cli, script, 0700))
			kid = resume(f.current(t, box, kid.Agent), "again")
			said := f.heard(t, kid, "waits for you")
			f.turns(t, kid, 2)
			status("completed", kid.Run)
			if strings.Contains(said, "the user's") || held() != 0 {
				t.Fatal(said, held())
			}
		})
	}
}

// current is an agent with the run it has now.
func (f *players) current(t *testing.T, box, agent string) StartedAgent {
	t.Helper()
	until(t, agent+" to read ended", func() bool { d := f.driverOf(t, box, agent); return d.Ended() })
	return StartedAgent{agent, f.driverOf(t, box, agent).Run}
}
