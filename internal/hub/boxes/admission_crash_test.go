package boxes

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/store"
)

const admissionCut = "NOCLIP_TEST_ADMISSION"

func admissionWorker(t *testing.T, cut string) {
	ctx := t.Context()
	db, err := store.Open(os.Getenv(admissionCut + "_DIR"))
	check(t, err)
	m := lockRoot(t, os.Getenv(admissionCut+"_ROOT"))
	check(t, m.Attach(db))
	f := fixture{records: records{db}}
	b, err := f.load(ctx, os.Getenv(admissionCut+"_ID"))
	check(t, err)
	if cut == "reply" {
		f.exec(t, "CREATE TEMP TRIGGER cut BEFORE UPDATE OF outcome ON box_inputs BEGIN SELECT RAISE(ABORT,'cut'); END")
	}
	b, pass, err := f.reconnect(ctx, m, b)
	check(t, err)
	if cut != "caught" {
		_, pass, err = f.records.reopen(ctx, m, b, pass, err)
		if cut == "reply" {
			refused(t, "uncommitted Initialize", err)
			barred(t, pass.owner)
		} else {
			check(t, err)
			if cut != "open" {
				t.Fatalf("missed cut %s", cut)
			}
			_, done, err := pass.owner.begin(ctx, true)
			check(t, err)
			done()
		}
	}
	_, err = os.NewFile(3, "cut").Write([]byte{1})
	check(t, err)
	time.Sleep(time.Minute)
	t.Fatal("survived cut")
}

// Stop on a frame from the worker or an explicit signal at a local boundary.
// Only the worker has the store and runtime locks during each cut.
func (p *outputPeer) killOpen(t *testing.T, cut string) {
	t.Helper()
	p.m.Close()
	check(t, p.db.Close())
	self, err := os.Executable()
	check(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	signal, notify, err := os.Pipe()
	check(t, err)
	defer signal.Close()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestAdmissionCrash$")
	cmd.Env = append(os.Environ(), admissionCut+"="+cut, admissionCut+"_DIR="+p.dir, admissionCut+"_ROOT="+p.m.runtime, admissionCut+"_ID="+p.b.ID)
	cmd.ExtraFiles = []*os.File{notify}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	check(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			cmd.Wait()
		}
	}()
	check(t, notify.Close())
	p.driveCut(t, cut)
	if cut == "caught" || cut == "reply" || cut == "open" {
		check(t, signal.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, err = io.ReadFull(signal, make([]byte, 1))
		check(t, err)
	}
	check(t, cmd.Process.Kill())
	if cmd.Wait() == nil || cmd.ProcessState.ExitCode() != -1 {
		t.Fatal("wrong kill point")
	}
	p.restart(t)
}

func (p *outputPeer) driveCut(t *testing.T, cut string) {
	t.Helper()
	watch := startPeer(t, p.l, p.b.Instance)
	if cut == "watch" {
		inputFrame(t, watch, "list", child{}, 0, nil)
		return
	}
	proc := wire.Process{Number: 1}
	listed(t, watch, proc)
	listed(t, watch, proc)
	ctl := startPeer(t, p.l, p.b.Instance)
	if cut == "query" {
		for {
			var q wire.Request
			check(t, wire.Read(ctl, &q))
			if q.Op == "query" && q.Process == 1 && q.ID == 1 {
				return
			}
			if q.Op != "read" {
				t.Fatalf("unexpected action %+v", q)
			}
			check(t, wire.Write(ctl, wire.Reply{}))
		}
	}
	read := func(stream string, n int64, data string) {
		var q wire.Request
		check(t, wire.Read(ctl, &q))
		if q.Op != "read" || q.Process != 1 || q.Stream != stream || q.Offset != n || q.Consumed != n {
			t.Fatalf("unexpected read %+v", q)
		}
		if cut == "receipt" && n != 0 {
			return
		}
		check(t, wire.Write(ctl, wire.Reply{First: n, Data: []byte(data)}))
	}
	read("stdout", 0, "")
	read("stderr", 0, "")
	if cut == "caught" {
		return
	}
	if cut == "checked" {
		inputFrame(t, watch, "list", child{}, 0, nil)
		return
	}
	listed(t, watch, proc)
	if cut == "saved" {
		// The first dial on the writer follows reservation. Withhold Hello.
		check(t, p.l.SetDeadline(time.Now().Add(5*time.Second)))
		c, err := p.l.Accept()
		check(t, err)
		t.Cleanup(func() { c.Close() })
		return
	}
	c, _ := initFrame(t, p.l, p.k)
	if cut == "sent" {
		return
	}
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	if cut == "reply" {
		return
	}
	if cut == "settled" {
		inputFrame(t, watch, "list", child{}, 0, nil)
		return
	}
	reply, _ := initBytes(t, p.k)
	n := int64(len(reply))
	proc.LastID, proc.Stdout.End = 1, n
	listed(t, watch, proc)
	listed(t, watch, proc)
	read("stdout", 0, reply)
	read("stderr", 0, "")
	read("stdout", n, "")
	if cut == "receipt" {
		return
	}
	read("stderr", 0, "")
	if cut == "confirmed" {
		inputFrame(t, watch, "list", child{}, 0, nil)
		return
	}
	listed(t, watch, proc)
}

func TestAdmissionCrash(t *testing.T) {
	if cut := os.Getenv(admissionCut); cut != "" {
		admissionWorker(t, cut)
		return
	}
	for _, cut := range []string{"watch", "caught", "checked", "saved", "sent", "reply", "settled", "receipt", "confirmed", "open"} {
		t.Run(cut, func(t *testing.T) {
			p := newOutputPeer(t)
			reply, line := initBytes(t, p.k)
			p.killOpen(t, cut)
			pending := cut == "saved" || cut == "sent" || cut == "reply"
			if pending {
				p.killOpen(t, "query")
			} else {
				p.killOpen(t, "watch")
			}
			missing := cut == "watch" || cut == "caught" || cut == "checked"
			proc := wire.Process{Number: 1}
			if !missing && cut != "saved" {
				proc.LastID = 1
				proc.Stdout.End = int64(len(reply))
			}
			frames := recoveryFrames(t, p.l, p.b)
			var queried, written bool
			result := serveOpen(t, frames, openOne(t.Context(), p.m, p.records), func(q recoveryFrame) wire.Reply {
				switch q.Op {
				case "list":
					return wire.Reply{Processes: []wire.Process{proc}}
				case "read":
					if q.Stream == "stdout" {
						return wire.Reply{First: q.Consumed, Data: []byte(reply[q.Offset:proc.Stdout.End])}
					}
					return wire.Reply{}
				case "write":
					if !missing || written || q.Process != 1 || q.ID != 1 || !bytes.Equal(q.Data, line) {
						t.Fatalf("unexpected Initialize %+v", q.Request)
					}
					written = true
					proc.LastID = 1
					proc.Stdout.End = int64(len(reply))
					return wire.Reply{Outcome: "written"}
				case "query":
					if !pending || queried || q.Process != 1 || q.ID != 1 {
						t.Fatalf("unexpected query %+v", q.Request)
					}
					queried = true
					if cut == "saved" {
						return wire.Reply{Outcome: "notWritten"}
					}
					return wire.Reply{Outcome: "written"}
				case "close":
					if cut == "saved" {
						return wire.Reply{}
					}
				}
				t.Fatalf("unexpected action %+v", q.Request)
				return wire.Reply{}
			})
			check(t, result.err)
			if queried != pending || written != missing {
				t.Fatalf("queried=%t written=%t", queried, written)
			}
			if cut == "saved" {
				p.status(t, p.k, "failed/closed")
				refusedPrompt(t, p.r, p.k)
			} else {
				p.status(t, p.k, "ready/open")
				sendAfterOpen(t, p.r, p.k, frames, "after", 2)
			}
		})
	}
}
