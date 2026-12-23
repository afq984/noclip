package boxes

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

func (p *outputPeer) runAt(t *testing.T, start, end int64, count int, reason string, move bool) {
	t.Helper()
	var a, b int64
	var n int
	var code string
	var moved bool
	check(t, p.db.DB.QueryRow(`SELECT bad_start,bad_end,bad_count,bad_code,bad_move FROM box_processes
		WHERE box=? AND instance=? AND process=?`, p.k.Box, p.k.Instance, p.k.Process).Scan(&a, &b, &n, &code, &moved))
	if a != start || b != end || n != count || code != reason || moved != move {
		t.Fatalf("got %d..%d x%d %s move=%t, want %d..%d x%d %s move=%t", a, b, n, code, moved, start, end, count, reason, move)
	}
}

func (p *outputPeer) storeSize(t *testing.T) int64 {
	t.Helper()
	p.exec(t, "PRAGMA wal_checkpoint(TRUNCATE)")
	f, err := os.Stat(filepath.Join(p.dir, "hub.db"))
	check(t, err)
	var size int64
	check(t, p.db.DB.QueryRow("SELECT page_count*page_size FROM pragma_page_count(),pragma_page_size()").Scan(&size))
	if f.Size() != size {
		t.Fatalf("checkpoint left %d bytes on disk for %d bytes of pages", f.Size(), size)
	}
	return size
}

func TestBadOutputSize(t *testing.T) {
	for _, tc := range []struct{ name, bad, good, code string }{
		{"blank", "\n", "", "malformed"},
		{"plain", strings.Repeat("x", 79) + "\n", "", "malformed"},
		{"reset", resetFrame, "", "reset"},
		{"alternating", "!\n", streamMore, "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := readyPeer(t)
			before := p.storeSize(t)
			unit := tc.bad + tc.good
			n := (64 << 10) / len(unit)
			first := strings.Repeat(unit, n/2)
			second := strings.Repeat(unit, n-n/2)
			var at int64
			for _, data := range []string{first, second} {
				ch := p.visit(t, outputPass{}, wire.Process{Stdout: wire.Stream{End: at + int64(len(data))}, Stderr: wire.Stream{EOF: true}})
				p.reply(t, "stdout", at, at, data, false)
				p.reply(t, "stderr", 0, 0, "", true)
				at += int64(len(data))
				p.reply(t, "stdout", at, at, "", false)
				got := finishPass(t, ch, false)
				if got.seen[p.k].Stdout.Stalled {
					t.Fatalf("unexpected stall %+v", got)
				}
				p.restart(t)
				p.watch = nil
			}
			p.faultAt(t, 0, int64(len(tc.bad)), tc.code)
			p.runAt(t, int64(len(unit)), at-int64(len(tc.good)), n-1, tc.code, tc.name == "reset")
			p.decisions(t, p.k, "refused0")
			if len(p.live) != n && tc.good != "" {
				t.Fatalf("kept %d of %d good frames", len(p.live), n)
			}
			after := p.storeSize(t)
			t.Logf("%d bytes in %d bad lines, hub.db %d -> %d (growth %d)", at, n, before, after, after-before)
			if after-before > 32<<10 {
				t.Fatal("unbounded output growth")
			}
			// A late session move must still block attempts in this box.
			p.feed(t, resetFrame)
			p.runAt(t, int64(len(unit)), at+int64(len(resetFrame)), n, tc.code, true)
			pass := p.confirm(t, drainedProcess())
			p.forgotten(t, p.releaseRequest(t, pass, true), wire.Reply{})
			p.tryResume(t, "", true)
		})
	}
}

func (p *outputPeer) used(t *testing.T) int {
	t.Helper()
	var used int
	check(t, p.db.DB.QueryRow("SELECT suspended_bytes FROM box_processes WHERE box=? AND instance=? AND process=?", p.k.Box, p.k.Instance, p.k.Process).Scan(&used))
	return used
}

func TestBadOutputLimit(t *testing.T) {
	for _, tail := range []string{"", streamMore, "beyond\n"} {
		t.Run("tail="+strings.TrimSpace(tail), func(t *testing.T) {
			p := readyPeer(t)
			admit(p.r)
			ctx := t.Context()
			p.feed(t, startedFrame)
			p.feed(t, "!\n")
			fault := int64(len(startedFrame))
			// Each status adds one mode row. Size the last to fit
			// exactly, with one more grouped line before it.
			for range 8 {
				p.feed(t, modeFrame(15000))
			}
			left := suspendedLimit - p.used(t)
			fixed := 256 + 2*(len(p.k.Box)+len(p.k.Instance)) + len("mode") + len(secondLine) + len(`{"mode":""}`)
			last := "abc\n" + modeFrame(left-fixed)
			from := p.point(t, p.k).Stdout
			text := last + tail
			end := from + int64(len(last))
			proc := wire.Process{Stdout: wire.Stream{End: from + int64(len(text))}, Stderr: wire.Stream{End: 1}}
			in, d := p.decode(t, text, "a")
			ch := p.visit(t, outputPass{}, proc)
			p.reply(t, "stdout", from, from, text, false)
			p.reply(t, "stderr", 0, 0, "a", false)
			p.reply(t, "stderr", 1, 1, "", false)
			wantStall := func(ch <-chan passResult) outputPass {
				t.Helper()
				pass := finishPass(t, ch, false)
				if len(pass.Stalled) != 1 || pass.Stalled[0] != p.k || !pass.seen[p.k].Stdout.Stalled || pass.seen[p.k].Stdout.EOF {
					t.Fatalf("missing stall %+v", pass)
				}
				if got := p.point(t, p.k); got.Stdout != end || p.used(t) != suspendedLimit || len(p.live) != 0 {
					t.Fatalf("passed cap at %d, got %+v, live %d", end, got, len(p.live))
				}
				p.faultAt(t, fault, fault+2, "malformed")
				p.runAt(t, from, from+4, 1, "malformed", false)
				return pass
			}
			pass := wantStall(ch)
			check(t, p.commit(ctx, p.k, in, d))
			changed := in
			changed.Stdout = []byte("xyz" + text[3:])
			refused(t, "changed bytes at cap", p.commit(ctx, p.k, changed, d))
			changed.Checkpoint.Stdout = end + 1
			later, err := claude.DecodeRead(changed)
			check(t, err)
			refused(t, "future position at cap", p.commit(ctx, p.k, changed, later))
			wantStall(p.visit(t, pass, proc))
			p.restart(t)
			p.watch = nil
			proc.Stderr.End = 2
			ch = p.visit(t, outputPass{}, proc)
			p.reply(t, "stderr", 1, 1, "b", false)
			p.reply(t, "stderr", 2, 2, "", true)
			pass = wantStall(ch)
			if p.point(t, p.k).Stderr != 2 {
				t.Fatal("lost diagnostic after stall")
			}
			other, l := p.peer(t, p.m)
			peer := &outputPeer{fixture: p.fixture, m: p.m, r: getRouter(t, p.m, other), b: other, l: l, k: p.claude(t, other, firstLine, 1)}
			read := peer.run(t)
			peer.reply(t, "stdout", 0, 0, streamMore, false)
			peer.reply(t, "stderr", 0, 0, "", true)
			n := int64(len(streamMore))
			peer.reply(t, "stdout", n, n, "", true)
			drained(t, read, n, 0)
			stop := attempt(func() error {
				return pass.cleanup(ctx, p.k, func(ctx context.Context, k child) error {
					_, err := p.r.stopInput(ctx, k, request{Source: "device", Key: "stop", Kind: "stop"})
					return err
				})
			})
			inputFrame(t, p.c, "close", p.k, 0, nil)
			check(t, wire.Write(p.c, wire.Reply{}))
			check(t, receive(t, stop))
			p.status(t, p.k, "ready/closed")
			proc.Exit = new(0)
			proc.Stderr.EOF = true
			pass = wantStall(p.visit(t, pass, proc))
			if !errors.Is(p.r.release(ctx, p.k, pass, false), errReleaseWaiting) {
				t.Fatal("auto-discard at cap")
			}
			p.tryResume(t, secondLine, false)
			forget := p.releaseRequest(t, pass, true)
			p.tryResume(t, secondLine, false)
			p.forgotten(t, forget, wire.Reply{})
			p.state(t, "0/0/01/10/forgotten")
			p.tryResume(t, secondLine, true)
		})
	}
}

func TestBadOutputRows(t *testing.T) {
	p := readyPeer(t)
	p.feed(t, "bad\n")
	before := p.storeSize(t)
	data := strings.Repeat("!\n"+resultFrame, 1000) + strings.Repeat("x", claude.MaxLine+1)
	in, d := p.decode(t, data, "diagnostic")
	if len(d.Faults) != 1 || d.Faults[0].Code != "oversized" {
		t.Fatal("missing oversized tail")
	}
	save := func() error { return p.commit(t.Context(), p.k, in, d) }
	check(t, save())
	p.restart(t)
	check(t, save())
	point := p.point(t, p.k)
	if p.used(t) != suspendedLimit || point.Stdout >= 4+int64(len(data)) || point.Stderr != 10 {
		t.Fatalf("rows bypassed cap %+v", point)
	}
	var rows, charge int
	check(t, p.db.DB.QueryRow(`SELECT count(*),sum(256+2*(length(box)+length(instance))+length(kind)+length(coalesce(turn,''))+length(payload)) FROM box_events`).Scan(&rows, &charge))
	if rows < 2 || charge > suspendedLimit || charge < suspendedLimit-512 {
		t.Fatalf("charged %d bytes for %d retained rows", charge, rows)
	}
	n := int(point.Stdout-4) / (len(resultFrame) + 2)
	p.runAt(t, 4, point.Stdout, n+1, "malformed", false)
	after := p.storeSize(t)
	t.Logf("%d rows, charged %d, hub.db %d -> %d (growth %d)", rows, charge, before, after, after-before)
	p.driverTurn(t, "")
	p.tryResume(t, "", false)
}

// First refusal, the same read's suffix, two later reads, then a read
// cut by the cap. Include a session move behind the first fault.
func TestBadOutputCrash(t *testing.T) {
	const key = "NOCLIP_BAD_EXIT"
	const rest = "!\n" + streamMore + resetFrame + "?\n"
	steps := []string{startedFrame + "first\n" + rest, rest, streamMore + "bad\n", sessionFrame(secondLine) + resultFrame, strings.Repeat("text\n"+resultFrame, 550)}
	if raw := os.Getenv(key); raw != "" {
		n, err := strconv.Atoi(raw)
		check(t, err)
		db, err := store.Open(os.Getenv(key + "_DIR"))
		check(t, err)
		ctx := t.Context()
		f := &fixture{records: records{db}}
		b, err := f.load(ctx, os.Getenv(key+"_BOX"))
		check(t, err)
		d, err := f.loadDriver(ctx, b.ID, firstLine)
		check(t, err)
		p := &outputPeer{fixture: f, b: b, k: child{d.startKey, d.Process}, r: &router{local: localRecords{db, b.ID, b.RuntimeDir, new(loopBound)}}}
		for _, s := range steps[:n] {
			p.feed(t, s)
		}
		_, err = os.NewFile(3, "commit").Write([]byte{1})
		check(t, err)
		time.Sleep(time.Minute)
		t.Fatal("worker survived crash")
	}
	type saved struct {
		checkpoint
		Count, Used int
		First, End  int64
		Code        string
		Move        bool
		Digest      []byte
		Rows        int
	}
	read := func(t *testing.T, p *releasePeer) saved {
		t.Helper()
		s := saved{checkpoint: p.point(t, p.k)}
		check(t, p.db.DB.QueryRow(`SELECT bad_count,suspended_bytes,coalesce(bad_start,-1),coalesce(bad_end,-1),
			coalesce(bad_code,''),bad_move,suspended_digest,(SELECT count(*) FROM box_events) FROM box_processes`).
			Scan(&s.Count, &s.Used, &s.First, &s.End, &s.Code, &s.Move, &s.Digest, &s.Rows))
		return s
	}
	baseline := readyPeer(t)
	var inputs []claude.Input
	var outputs []claude.Output
	var expected []saved
	for _, s := range steps {
		in, d := baseline.decode(t, s, "")
		check(t, baseline.commit(t.Context(), baseline.k, in, d))
		inputs = append(inputs, in)
		outputs = append(outputs, d)
		expected = append(expected, read(t, baseline))
	}
	if expected[1].Count != 3 || expected[2].Count != 4 || expected[3].Count != 5 || !expected[3].Move || !expected[4].Move || expected[4].Used != suspendedLimit {
		t.Fatalf("bad reference run %+v", expected)
	}
	for i := range steps {
		t.Run(strconv.Itoa(i+1), func(t *testing.T) {
			p := readyPeer(t)
			p.m.Close()
			check(t, p.db.Close())
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			self, err := os.Executable()
			check(t, err)
			r, w, err := os.Pipe()
			check(t, err)
			defer r.Close()
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestBadOutputCrash$")
			cmd.Env = append(os.Environ(), key+"="+strconv.Itoa(i+1), key+"_DIR="+p.dir, key+"_BOX="+p.b.ID)
			cmd.ExtraFiles = []*os.File{w}
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			check(t, cmd.Start())
			check(t, w.Close())
			check(t, r.SetReadDeadline(time.Now().Add(10*time.Second)))
			_, err = io.ReadFull(r, make([]byte, 1))
			check(t, err)
			check(t, cmd.Process.Kill())
			if cmd.Wait() == nil || cmd.ProcessState.ExitCode() != -1 {
				t.Fatal("worker still running")
			}
			p.restart(t)
			for j := i; j < len(steps); j++ {
				for range 2 {
					check(t, p.commit(ctx, p.k, inputs[j], outputs[j]))
					if got := read(t, p); !reflect.DeepEqual(got, expected[j]) {
						t.Fatalf("after replay of step %d got %+v want %+v", j+1, got, expected[j])
					}
				}
			}
			p.faultAt(t, int64(len(startedFrame)), int64(len(startedFrame+"first\n")), "malformed")
			p.driverTurn(t, secondLine)
			p.tryResume(t, secondLine, false)
		})
	}
}

// A refused init can list many IDs. Keep its exact range even when
// none of the frame's rows fit. A later visit can still drain stderr.
func TestBadOutputLarge(t *testing.T) {
	p := readyPeer(t)
	data := strings.Replace(sessionFrame(secondLine), "[", "["+strings.Repeat(`"`+firstLine+`",`, 600), 1)
	proc := wire.Process{Stdout: wire.Stream{End: int64(len(data)), EOF: true}, Stderr: wire.Stream{EOF: true}}
	ch := p.visit(t, outputPass{}, proc)
	p.reply(t, "stdout", 0, 0, data, false)
	p.reply(t, "stderr", 0, 0, "", true)
	pass := finishPass(t, ch, false)
	if len(pass.Stalled) != 1 || p.used(t) != suspendedLimit {
		t.Fatal("first frame bypassed quota")
	}
	p.progress(t, p.k, checkpoint{}, 0)
	p.faultAt(t, 0, int64(len(data)), "session_change")
	p.restart(t)
	p.watch = nil
	proc.Exit = new(-15)
	proc.Stderr.End = 1
	ch = p.visit(t, outputPass{}, proc)
	p.reply(t, "stderr", 0, 0, "x", false)
	p.reply(t, "stderr", 1, 1, "", true)
	pass = finishPass(t, ch, false)
	p.forgotten(t, p.releaseRequest(t, pass, true), wire.Reply{})
	p.tryResume(t, "", true)
}

func TestBadOutputFacts(t *testing.T) {
	p := readyPeer(t)
	ctx := t.Context()
	w, _, err := p.dispatchHeld(ctx, p.hold(t, p.k, "assigned", secondLine))
	check(t, err)
	check(t, p.settleInput(ctx, w, client.Written))
	p.feed(t, "first\n")
	in, d := p.decode(t, resetFrame+startedFrame+"second\n"+resultFrame, "")
	check(t, p.commit(ctx, p.k, in, d))
	p.restart(t)
	check(t, p.commit(ctx, p.k, in, d))
	p.feed(t, streamMore)
	p.runAt(t, 6, 6+int64(len(resetFrame+startedFrame+"second\n")), 2, "reset", true)
	p.decisions(t, p.k, "refused0,refused0,refused1,refused0")
	p.driverTurn(t, "")
	var state string
	check(t, p.db.DB.QueryRow(`SELECT json_extract(payload,'$.state') FROM box_events WHERE kind='receipt'
	AND correlation=? AND matched_hub_id=?`, secondLine, w.HubID).Scan(&state))
	if state != "started" {
		t.Fatalf("lost receipt %s", state)
	}
	p.tryResume(t, "", false)
	pass := p.confirm(t, drainedProcess())
	p.forgotten(t, p.releaseRequest(t, pass, true), wire.Reply{})
	p.tryResume(t, "", true)
}

// A payload near one KiB can take a whole SQLite overflow page even
// though its contribution to the record budget is much smaller.
func TestBadOutputPages(t *testing.T) {
	for _, size := range []int{820, 1000} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			p := readyPeer(t)
			p.feed(t, sessionFrame(firstLine))
			p.feed(t, "oops\n")
			before := p.storeSize(t)
			for range 4 {
				p.feed(t, strings.Repeat(modeFrame(size), 40))
				if p.used(t) == suspendedLimit {
					break
				}
			}
			p.restart(t)
			var count int
			check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE kind='mode'").Scan(&count))
			after := p.storeSize(t)
			t.Logf("%d mode records, hub.db %d -> %d (growth %d)", count, before, after, after-before)
			if p.used(t) != suspendedLimit || count < 40 || count >= 160 {
				t.Fatal("lost the record budget")
			}
			p.tryResume(t, secondLine, false)
		})
	}
}

func modeFrame(n int) string {
	return `{"type":"system","subtype":"status","permissionMode":"` + strings.Repeat("m", n) + "\"}\n"
}

// A cap can leave only stderr to commit. The changed position makes
// replay a retry even though the proposed stdout starts at the same byte.
func TestBadOutputReplayStderr(t *testing.T) {
	p := readyPeer(t)
	p.feed(t, "!\n")
	at := p.point(t, p.k).Stdout
	data := strings.Replace(sessionFrame(firstLine), "[", "["+strings.Repeat(`"`+firstLine+`",`, 600), 1)
	in, d := p.decode(t, data, "z")
	check(t, p.commit(t.Context(), p.k, in, d))
	p.restart(t)
	check(t, p.commit(t.Context(), p.k, in, d))
	if c := p.point(t, p.k); c.Stdout != at || c.Stderr != 1 || p.used(t) != suspendedLimit {
		t.Fatalf("bad replay %+v", c)
	}
	p.tryResume(t, "", false)
}

func TestBadOutputNeighbors(t *testing.T) {
	for _, kind := range []string{"answer", "rows"} {
		t.Run(kind, func(t *testing.T) {
			p := readyPeer(t)
			healthy := p.claude(t, p.b, secondLine, 2)
			p.exec(t, "UPDATE box_processes SET startup='ready'")
			admit(p.r)
			p.feed(t, "a hook printed this\n")
			start := p.point(t, p.k).Stdout
			before, charge := p.storeSize(t), p.used(t)
			line := `{"type":"stream_event","text":"` + strings.Repeat("a", 214) + "\"}\n"
			// The answer takes five reads. All 1,200 result frames
			// fit in one read but only the allowed prefix can commit.
			chunks, data := 5, strings.Repeat(line, 240)
			if kind == "rows" {
				chunks, data = 1, strings.Repeat(resultFrame, 1200)
			}
			proc := wire.Process{Stdout: wire.Stream{End: start + int64(chunks*len(data))}, Stderr: wire.Stream{EOF: true}}
			ch := p.visit(t, outputPass{}, proc)
			at := start
			for range chunks {
				p.reply(t, "stdout", at, at, data, false)
				if at == start {
					p.reply(t, "stderr", 0, 0, "", true)
				}
				at += int64(len(data))
			}
			if kind == "answer" {
				p.reply(t, "stdout", at, at, "", false)
			}
			pass := finishPass(t, ch, false)
			point := p.point(t, p.k)
			after := p.storeSize(t)
			t.Logf("read %d/%d bytes, %d live pieces, charge %d -> %d, hub.db %d -> %d (growth %d)", point.Stdout-start, proc.Stdout.End-start, len(p.live), charge, p.used(t), before, after, after-before)
			if kind == "answer" {
				if point.Stdout != proc.Stdout.End || len(p.live) != 1200 || p.used(t) != charge || len(pass.Stalled) != 0 {
					t.Fatal("live text spent the row allowance")
				}
				for _, piece := range p.live {
					if piece != line {
						t.Fatal("damaged live text")
					}
				}
			} else {
				if p.used(t) != suspendedLimit || len(pass.Stalled) != 1 || pass.Stalled[0] != p.k || point.Stdout >= proc.Stdout.End {
					t.Fatal("missing cap stall")
				}
				again := finishPass(t, p.visit(t, pass, proc), false)
				if len(again.Stalled) != 1 || again.Stalled[0] != p.k {
					t.Fatal("lost idle stall")
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if _, err := p.r.holdPrompt(ctx, p.k, message("blocked"), blocks()); err == nil || ctx.Err() != nil {
				t.Fatalf("prompt to suspended agent: %v", err)
			}
			w, err := p.r.holdPrompt(ctx, healthy, message("next"), blocks())
			check(t, err)
			done := dispatchAsync(ctx, p.r, w, allowPrompt)
			c := startPeer(t, p.l, p.b.Instance)
			inputFrame(t, c, "write", healthy, 1, w.Body)
			check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
			wantWrite(t, done, 1, client.Written)
		})
	}
}

func TestBadOutputFreeRun(t *testing.T) {
	p := readyPeer(t)
	ctx := t.Context()
	old := p.point(t, p.k)
	check(t, p.observe(ctx, p.k, old, prefix{}, prefix{}, old.decoder, streamRange{Stream: "stderr", Code: "gap"}))
	// Every frame joins the run. No event row has spent any allowance.
	data := strings.Repeat("bad\n", 40000)
	in, d := p.decode(t, data, "")
	check(t, p.commit(ctx, p.k, in, d))
	p.restart(t)
	check(t, p.commit(ctx, p.k, in, d))
	if p.used(t) != 0 {
		t.Fatal("charged grouped frames")
	}
	p.runAt(t, 0, int64(len(data)), 40000, "malformed", false)
	in.Stdout[0] = 'x'
	refused(t, "changed free replay", p.commit(ctx, p.k, in, d))
	p.feed(t, resultFrame)
	if p.used(t) == 0 {
		t.Fatal("did not charge a retained observation")
	}
}
