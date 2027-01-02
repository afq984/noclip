package boxes

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
	"golang.org/x/sys/unix"
)

// Manager owns one runtime root. Only the hub can select a box.
type Manager struct {
	uploads   fileSlots
	pruning   sync.Mutex // serialize the last-reference check through removal
	lifecycle sync.Map
	naming    sync.Map // box → the lock StartAgent holds
	asking    sync.Map // box/agent → the lock SaveAgentRequest holds
	lists     sync.Map // harness → *lastList
	bound     loopBound
	failing   sync.Map // agentFailure → when; a reopened box goes on from it
	// invocations is each box's unit run, as handshake last had it.
	invocations sync.Map
	openLimit   time.Duration // of openContext, where a test has another
	files       *Attachments  // TakeFiles
	programs    func() error  // TakePrograms
	requests    map[string][]*unitRequest
	actions     sync.WaitGroup
	grace       context.Context
	abandon     context.CancelFunc
	mu          sync.Mutex
	once        sync.Once
	ctx         context.Context
	cancel      context.CancelFunc
	runtime     string
	dir, lock   int
	store       *store.Store
	routers     map[string]*router
	output      chan struct{}
	joined      bool                     // Close saw every box call return
	wakes       map[string]chan struct{} // under mu, one for each supervisor
	telling     sync.Mutex
	tell        func(hub.Box)
	agents      AgentEvents
	convs       *convs
	busy        atomic.Int32      // boxes whose agents are writing
	found       map[string]*found // under telling
	transfers   fileSlots
	probes      fileSlots
	looks       looks  // for the files that agents' texts name
	latest      string // under telling, the lists of models when modelsChanged last looked
}

// Open the trusted root itself, then stay on its mount. Never open a
// socket for I/O here. Only the lock file needs a writable descriptor.
func privateEntry(parent int, name string, mode uint32) (int, error) {
	how := unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS}
	if parent != unix.AT_FDCWD {
		how.Resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
	}
	if mode&unix.S_IFMT == unix.S_IFREG {
		how.Flags = unix.O_CREAT | unix.O_RDWR | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
		how.Mode = 0600
	}
	fd, err := unix.Openat2(parent, name, &how)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", name, err)
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	if err == nil && (st.Uid != uint32(os.Geteuid()) || st.Mode != mode || mode&unix.S_IFMT != unix.S_IFDIR && st.Nlink != 1) {
		err = fmt.Errorf("unsafe box runtime entry %s", name)
	}
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

const privateDir = unix.S_IFDIR | 0700

// LockRuntime precedes startup checks and opening the store. Leave the
// lock file in place so contenders always compete on the same inode.
func LockRuntime(root string) (*Manager, error) {
	if !validPath(root) {
		return nil, errors.New("invalid box runtime root")
	}
	fd, err := privateEntry(unix.AT_FDCWD, root, privateDir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err := unix.Mkdirat(fd, "noclip", 0700); err != nil && err != unix.EEXIST {
		return nil, err
	}
	dir, err := privateEntry(fd, "noclip", privateDir)
	if err != nil {
		return nil, err
	}
	lock, err := privateEntry(dir, "hub.lock", unix.S_IFREG|0600)
	if err != nil {
		unix.Close(dir)
		return nil, err
	}
	if err := unix.Flock(lock, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(lock)
		unix.Close(dir)
		return nil, fmt.Errorf("lock %s/noclip/hub.lock: %w", root, err)
	}
	if err := os.RemoveAll(askHomes(root)); err != nil {
		log.Printf("the copy of a login that an earlier hub left can't be deleted: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	grace, abandon := context.WithCancel(context.Background())
	m := &Manager{grace: grace, abandon: abandon, ctx: ctx, cancel: cancel, requests: make(map[string][]*unitRequest),
		runtime: root, dir: dir, lock: lock, routers: make(map[string]*router), found: make(map[string]*found), wakes: make(map[string]chan struct{}), output: make(chan struct{}, maxVisits)}
	m.convs = newConvs(m.viewRecord, m.readSession)
	m.convs.mark, m.convs.name, m.convs.m, m.convs.place = m.mark, m.nameSubagents, m, m.place
	return m, nil
}

// Attach borrows the hub's store until Close returns.
func (m *Manager) Attach(db *store.Store) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if db == nil || m.store != nil || m.routers == nil || m.ctx.Err() != nil {
		return errStale
	}
	m.store = db
	return nil
}

// Setup comes from the serving hub. Only Prepare and MakeWork may populate the
// home. The host has a setup of its own, without Ready, Prepare, MakeWork and
// Publish.
type Setup struct {
	Host                                   *Setup   // the host's, or nil while it is off
	NoBoxes, Unboxed                       bool     // boxes are off; this is the host's
	Env                                    []string // what host agents get beside a box's environment
	Home, ConfigHome, DataHome, RuntimeDir string
	Settings                               launch.Settings
	Ready                                  func(harnesses []string) error // whether a new box could be made
	CheckHarness                           func(name string) error        // before adding a harness to an existing box
	Prepare                                func(ctx context.Context, id string, harnesses []string, save SaveFolder) ([]string, error)
	MakeWork                               func(id string) error // makes ~/work in the box's home, unless something is there
	Publish                                func(id string, s launch.Settings, first bool) error
	Republish                              func(id string, s launch.Settings, save SaveFolder) error
	Unit                                   func(ctx context.Context, id, op string) (string, error)
	Drain                                  func()                       // wait for a notification tick that could still have seen the box
	RunKey                                 []byte                       // the secret behind each run's message token
	Shown                                  func(box string) []hub.Agent // its agents as the app has them, read again now
}

type Creation struct {
	ID, Label, Phase    string
	Missing             []string // harnesses that the host has no login of
	Incomplete, Pending bool     // abandoned preparation, or committed settings awaiting publication
}

// Failure is the contract's reason for a box that a creation left unfinished.
func (c Creation) Failure() string {
	if c.Incomplete {
		return "incomplete"
	} else if c.Pending {
		return "pending_install"
	}
	return ""
}

type unitRequest struct {
	turn  chan struct{}
	start context.CancelCauseFunc
}

// Under m.mu, order requests before even looking up the creation key.
// Stop cancels every earlier start and opening. Later starts wait for that stop.
// A start cancels only openings, and its supervisor then opens the box again.
func (m *Manager) enqueue(id string, start context.CancelCauseFunc, interrupts bool) (<-chan struct{}, func()) {
	if id == "" {
		return nil, m.actions.Done
	}
	q, why := m.requests[id], errStopped
	if start != nil {
		why = errStarted
	}
	for _, prior := range q {
		if interrupts && prior.start != nil {
			prior.start(why)
		}
	}
	req := &unitRequest{make(chan struct{}), start}
	if len(q) == 0 {
		close(req.turn)
	}
	m.requests[id] = append(q, req)
	return req.turn, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		q := m.requests[id]
		i := slices.Index(q, req)
		q = slices.Delete(q, i, i+1)
		m.requests[id] = q
		if len(q) == 0 {
			delete(m.requests, id)
		} else if i == 0 {
			close(q[0].turn)
		}
		m.actions.Done()
	}
}

// The original device and key identify one box even before it has an ID.
func (m *Manager) acquire(ctx context.Context, s Setup, q CreateRequest, id string, start context.CancelCauseFunc) (records, func(), error) {
	return m.takeTurn(ctx, s, q, id, start, true)
}

// takeTurn is acquire. One that doesn't interrupt is no start or stop: it waits
// behind those that came before, and cancels none.
func (m *Manager) takeTurn(ctx context.Context, s Setup, q CreateRequest, id string, start context.CancelCauseFunc, interrupts bool) (records, func(), error) {
	m.mu.Lock()
	r := records{m.store}
	if r.db == nil || m.ctx.Err() != nil || ctx.Err() != nil || s.RuntimeDir != m.runtime {
		m.mu.Unlock()
		return r, nil, cmp.Or(ctx.Err(), errStale)
	}
	m.actions.Add(1)
	turn, finish := m.enqueue(id, start, interrupts)
	m.mu.Unlock()
	var held bool
	defer func() {
		if !held {
			finish()
		}
	}()
	if id != "" {
		select {
		case <-turn:
		case <-ctx.Done():
			return r, nil, ctx.Err()
		}
		if err := r.db.DB.QueryRowContext(ctx, `SELECT create_device,create_key FROM boxes WHERE id=?`, id).Scan(&q.Device, &q.Key); err != nil {
			return r, nil, err
		}
	}
	key := [2]string{q.Device, q.Key}
	mine := make(chan struct{})
	for {
		if m.ctx.Err() != nil {
			return r, nil, errStale
		}
		if err := ctx.Err(); err != nil {
			return r, nil, err
		}
		prev, busy := m.lifecycle.LoadOrStore(key, mine)
		if !busy {
			held = true
			release := func() {
				m.lifecycle.Delete(key)
				close(mine)
				finish()
			}
			var locked, current unix.Stat_t
			if unix.Fstat(m.dir, &locked) != nil || unix.Lstat(m.runtime+"/noclip", &current) != nil || locked.Dev != current.Dev || locked.Ino != current.Ino {
				release()
				return r, nil, errors.New("box runtime directory changed")
			}
			return r, release, nil
		}
		select {
		case <-prev.(chan struct{}):
		case <-ctx.Done():
			return r, nil, ctx.Err()
		case <-m.ctx.Done():
			return r, nil, errStale
		}
	}
}

// A retry seeing creating after taking the lock has no preparer left.
func (m *Manager) Create(ctx context.Context, q CreateRequest, s Setup) (Creation, error) {
	var out Creation
	if s.NoBoxes || s.Unboxed {
		return out, errStale
	}
	r, done, err := m.acquire(ctx, s, q, "", nil)
	if err != nil {
		return out, err
	}
	defer done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.ctx, cancel)()
	want := s.Settings
	paths := roots{s.Home, s.ConfigHome, s.DataHome, s.RuntimeDir, want.State}
	var known int
	err = r.db.DB.QueryRowContext(ctx, "SELECT count(*) FROM boxes WHERE create_device=? AND create_key=?", q.Device, q.Key).Scan(&known)
	if err == nil && known == 0 && s.Ready != nil { // fail while there is no box to leave behind
		err = s.Ready(q.Harnesses)
	}
	var binds []launch.Bind
	if err == nil && known == 0 {
		binds, err = newBinds(ctx, s, q)
	}
	if err != nil {
		return out, err
	}
	b, first, err := r.create(ctx, q, paths)
	if err != nil {
		return out, err
	}
	out.ID, out.Label, out.Phase = b.ID, b.Label, b.Phase
	if b.Phase == "deleting" {
		return out, errStale
	}
	if b.Phase != "creating" && (b.Phase != "stopped" || b.Desired != 1 || b.retired != 0) {
		return out, nil
	}
	out.Incomplete, out.Pending = b.Phase == "creating", b.Phase == "stopped"
	tried := first // Else the last attempt's reason stands until this one publishes.
	if first {
		m.changed(b.ID, &found{}) // the app shows it while the home is made
	}
	defer func() {
		if tried {
			m.changed(b.ID, &found{Reason: out.Failure()})
		} else {
			m.changed(b.ID, nil)
		}
	}()
	if out.Incomplete && !first {
		return out, errors.New("box creation incomplete")
	}
	if err := json.Unmarshal([]byte(b.initialHarnesses), &want.Harnesses); err != nil {
		return out, err
	}
	if first {
		// Once committed, only this caller can finish, even if the client left.
		ctx = m.grace
		if err := launch.WriteBindMounts(b.ConfigHome, b.ID, binds); err != nil {
			return out, err
		}
		out.Missing, err = s.Prepare(m.ctx, b.ID, want.Harnesses, r.saveFolder(ctx, b.ID))
		if err != nil {
			return out, err
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if err := r.configure(ctx, b, want); err != nil {
			return out, err
		}
		out.Phase, out.Incomplete, out.Pending = "stopped", false, true
	}
	saved, err := r.settings(ctx, b.ID, 1)
	if err != nil {
		return out, err
	}
	if b.roots != paths || first && !reflect.DeepEqual(want, saved) {
		return out, errors.New("box installation settings changed")
	}
	err = s.Publish(b.ID, saved, first)
	out.Pending, tried = err != nil, true
	return out, err
}

// SetRunning handles explicit requests. Admission stays closed for recovery.
// A command can lose its reply. Only show establishes the unit's state.
func (m *Manager) SetRunning(ctx context.Context, id string, s Setup, on bool) (err error) {
	s, ok := s.For(id)
	if !launch.ValidID(id) || !ok {
		return errStale
	}
	// A start opens the box, so the log says if the limit ends it. A stop has as long.
	var cancel context.CancelFunc
	if on {
		ctx, cancel = m.openContext(ctx, id)
	} else {
		ctx, cancel = context.WithTimeout(ctx, openLimit)
	}
	defer cancel()
	// The hub ending isn't the limit.
	ctx, hubGone := context.WithCancel(ctx)
	defer context.AfterFunc(m.ctx, hubGone)()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var start context.CancelCauseFunc
	if on {
		start = func(why error) {
			if why != errStarted {
				stop(why)
			}
		}
	}
	r, done, err := m.acquire(ctx, s, CreateRequest{}, id, start)
	if err != nil {
		return unlocked(ctx, on, err)
	}
	defer m.supervise(id, s) // it takes over from here
	defer done()
	var now *found // nil keeps the last reason
	var b box
	var frozen int64
	why := "" // the box's reason if the call fails from here; "" blames the host
	defer func() {
		switch {
		case err == nil:
		case context.Cause(ctx) == errStopped:
			err, now = &Failure{"box_failed", "cancelled", err}, nil // the Stop has the last word
		case why == "start_failed":
			now, err = boxStartFailed(b), failure(on, why, err)
		case why != "":
			if why != "check_failed" || b.Launch != 0 || installed(b) {
				now = &found{Reason: why}
			}
			err = failure(on, why, err)
		}
		m.changed(id, now)
	}()
	for ctx.Err() == nil {
		b, err = r.load(ctx, id)
		// A closed box's records can't be trusted: only its unit is stopped, and it is never retired.
		if v, _ := r.view(ctx, id, nil); !on && v.Reason == "closed" {
			if err = m.stopUnit(ctx, s, id); err != nil {
				why = "stop_unconfirmed"
				return err
			}
			now = &found{} // and it stays closed
			return nil
		}
		if err != nil {
			return err
		}
		// The host's folders are where the hub is now: it keeps nothing in
		// them that a new start needs, and it can't be made anew.
		// A record can still say running after a reboot. Its host is ended first,
		// once it is proven gone; else it is refused below.
		if now := (roots{s.Home, s.ConfigHome, s.DataHome, s.RuntimeDir, s.Settings.State}); on && s.Unboxed && b.roots != now {
			if b.Phase == "stopped" {
				if err = r.moveHost(ctx, b, now, s.Settings.Program); err != nil {
					return err
				}
				log.Printf("the host's folders changed from %+v to %+v", b.roots, now)
				continue
			}
			if b.Phase == "starting" || b.Phase == "running" || b.Phase == "stopping" {
				if doubt := hostGone(ctx, s, b); doubt != nil {
					log.Printf("the host's folders changed, and it may still run: %v", doubt)
				} else {
					if err = m.finishUnit(ctx, r, b, s, false); err != nil && err != errStale {
						return err
					}
					continue
				}
			}
		}
		if b.Phase == "creating" || b.Phase == "deleting" || frozen != 0 && b.Launch != frozen {
			return errStale
		}
		// A Stop needs only the runtime folder and the box's ID.
		if err := moved(b.roots, roots{s.Home, s.ConfigHome, s.DataHome, s.RuntimeDir, s.Settings.State}, on); err != nil {
			// The host's old folders may be gone for good, as after a new user ID.
			if e, ok := errors.AsType[Moved](err); ok && s.Unboxed {
				gone := hostGone(ctx, s, b)
				e.Host, e.Running, e.Gone = true, errors.Is(gone, errUnitRuns), gone == nil && !on
				return e
			}
			return err
		}
		var unit string
		if on || b.Launch == 0 {
			switch {
			case b.Phase == "stopping":
				why = "stop_unconfirmed"
			case frozen != 0:
				why = "start_unconfirmed"
			default:
				why = "check_failed"
			}
			if unit, err = s.Unit(ctx, id, "show"); err != nil {
				if on || m.stopUnit(ctx, s, id) != nil { // a Stop doesn't need the look
					return err
				}
				unit = ""
			}
			if unit != "" && b.Launch == 0 { // not one the hub knows of
				why = "unit_active"
				if on {
					return errNotStopped
				}
				if err = m.stopUnit(ctx, s, id); err != nil {
					return err
				}
			}
			if unit != "" && b.Phase == "stopping" {
				return errNotStopped
			}
			if !on {
				if err = r.dismiss(ctx, id); err != nil {
					why = "check_failed"
					return err
				}
				if m.last(id, "check_failed", "unit_active", "exited") {
					now = &found{}
				}
				return nil
			}
		}
		if b.Launch == 0 || unit != "" {
			var want launch.Settings
			if want, err = r.settings(ctx, id, cmp.Or(b.Launch, b.Desired)); err != nil {
				if ctx.Err() == nil { // else the time ran out, and the reason above stands
					why = ""
				}
				return err
			}
			moved := !slices.Equal(want.Protect, s.Settings.Protect)
			if want.State != s.Settings.State {
				why = ""
				return errors.New("box protection changed")
			}
			if unit == "" {
				why = ""
				if want.Program != s.Settings.Program || moved {
					want.Program, want.Protect = s.Settings.Program, s.Settings.Protect
					err = r.configure(ctx, b, want)
				} else if err = s.Republish(id, want, r.saveFolder(ctx, id)); err == nil {
					// First: a hub that finds the box "starting" with no process shows the reason that is there.
					if err := launch.ExpectStart(b.RuntimeDir, id); err != nil {
						log.Printf("box %s: should its start fail, the app can't say why: %v", id, err)
					}
					if err = r.starting(ctx, b); err == nil {
						m.changed(id, &found{})
						frozen, why = b.Desired, "start_unconfirmed"
						s.Unit(ctx, id, "start")
					}
				} else if !installed(b) {
					why = "pending_install"
				}
				if err != nil && err != errStale {
					return err
				}
				continue
			}
			if frozen == 0 && b.Phase == "starting" && !m.last(id, "settings_changed", "incompatible", "check_failed") {
				m.changed(id, &found{}) // the app shows it while the box is asked again
			}
			frozen, why = b.Launch, "check_failed"
			if b.Phase == "starting" {
				why = "start_unconfirmed" // if the box never answers
			}
			var exited bool
			exited, err = m.handshake(ctx, r, b, s, want, unit)
			if err == errStale {
				continue
			}
			if !exited {
				if _, old := errors.AsType[*client.VersionError](err); old {
					why = "incompatible"
				} else if err != nil && ctx.Err() == nil {
					why = "check_failed"
				} else if err == nil {
					if reason, unsafe := s.check(id, unit); unsafe != nil {
						why, err = reason, unsafe
					}
				}
				// An answer doesn't show that its agents can be read.
				if err == nil && !m.last(id, "stalled", "recovery_failed") {
					now = &found{}
				}
				return err
			}
		}
		// A stop request or a confirmed exit. Never launch twice in one call.
		why = ""
		err = m.finishUnit(ctx, r, b, s, !on)
		if err == errStale {
			continue
		}
		if errors.Is(err, errNotStopped) {
			why = "stop_unconfirmed"
		} else if !on {
			why = "check_failed" // the unit is gone, and the record doesn't say so
		}
		if err != nil {
			return err
		}
		now = &found{}
		if !on {
			return nil
		}
		if frozen != 0 {
			why = "start_failed"
			return errors.New("box exited during start")
		}
		if b.Phase == "stopping" { // the stop that was cut off is done; a start follows
			m.changed(id, now)
		}
	}
	return ctx.Err()
}

// Bar router recreation before joining, even on a spontaneous exit.
func (m *Manager) finishUnit(ctx context.Context, r records, b box, s Setup, stop bool) error {
	reason := "exited"
	if stop || b.Phase == "stopping" { // a stop that was cut off was the user's too
		reason = "stopped"
	}
	if !stop { // The box has already exited. No stop is saved, which would read as the user's.
		m.drop(b.ID)
		return r.ended(ctx, b, reason, false)
	}
	if b.Phase != "stopping" {
		if err := r.stopping(ctx, b); err == nil {
			b.Phase = "stopping"
		} else if err == errStale {
			return err
		} // A save that fails, as on a full disk, mustn't keep the box running.
	}
	m.changed(b.ID, &found{})
	if err := m.stopUnit(ctx, s, b.ID); err != nil {
		return err
	}
	return r.ended(ctx, b, reason, false)
}

// stopUnit closes the box's router, stops its unit and proves it gone.
func (m *Manager) stopUnit(ctx context.Context, s Setup, id string) error {
	m.drop(id)
	s.Unit(ctx, id, "stop")
	if unit, err := s.Unit(ctx, id, "show"); err != nil {
		return errors.Join(errNotStopped, err)
	} else if unit != "" {
		return errNotStopped
	}
	return nil
}

func (m *Manager) handshake(ctx context.Context, r records, b box, s Setup, want launch.Settings, unit string) (exited bool, err error) {
	m.invocations.Store(b.ID, unit)
	owner, err := m.router(ctx, b.ID)
	var snap client.Snapshot
	if err == nil {
		snap, err = owner.watch(ctx, 0, 0)
	}
	current, showErr := s.Unit(ctx, b.ID, "show")
	if showErr == nil && current == "" {
		return true, nil
	}
	if b.Phase == "running" && (err != nil || showErr != nil) {
		return false, errors.Join(err, showErr)
	}
	if err != nil {
		m.drop(b.ID)
		// Type=exec may return before Listen replaces a stale socket.
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ECONNREFUSED) {
			select {
			case <-time.After(50 * time.Millisecond):
				return false, errStale
			case <-ctx.Done():
			}
		}
		return false, err
	}
	same, readErr := published(b.ConfigHome, b.ID, want)
	moved, walk := m.replaced(owner)
	if showErr != nil || unit != current || readErr != nil || !same || moved || walk != nil || b.Instance == "" && len(snap.Processes) > 0 {
		err = errors.New("box launch changed or unexpected processes")
	} else if b.Instance == "" {
		err = r.running(ctx, b, owner.client.Instance(), wire.Version)
	}
	if err != nil && err != errStale {
		m.detach(owner)
	}
	return false, err
}

func (m *Manager) drop(id string) {
	m.mu.Lock()
	r := m.routers[id]
	m.mu.Unlock()
	if r != nil {
		m.detach(r)
	}
}

func (m *Manager) socket(id string) (int, error) {
	path := launch.SocketPath(m.runtime, id)
	if len(path) >= len(unix.RawSockaddrUnix{}.Path) {
		return -1, unix.ENAMETOOLONG
	}
	boxes, err := privateEntry(m.dir, "boxes", privateDir)
	if err != nil {
		return -1, err
	}
	defer unix.Close(boxes)
	dir, err := privateEntry(boxes, id, privateDir)
	if err != nil {
		return -1, err
	}
	defer unix.Close(dir)
	return privateEntry(dir, filepath.Base(path), unix.S_IFSOCK|0600)
}

// Load one box at a time. A missing socket or a damaged record shouldn't
// prevent the manager from opening a different box.
func (m *Manager) router(ctx context.Context, id string) (*router, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routers == nil || m.store == nil || m.ctx.Err() != nil || !launch.ValidID(id) {
		return nil, errStale
	}
	if r := m.routers[id]; r != nil {
		if r.ctx.Err() != nil {
			return nil, errStale
		}
		return r, nil
	}
	// Close can interrupt a load waiting for the store's single connection.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	b, err := (records{m.store}).load(ctx, id)
	if err != nil {
		return nil, err
	}
	if b.RuntimeDir != m.runtime || b.Launch == 0 || b.Phase != "starting" && b.Phase != "running" {
		return nil, errStale
	}
	// A first attempt without a recorded success may have been interrupted.
	// Restore the warning before accepting new copies. Never retry automatically.
	var uncertain string
	if id != launch.HostID {
		if err := m.store.DB.QueryRowContext(ctx, "SELECT coalesce(group_concat(harness,' '),'') FROM login_copies WHERE box=? AND copied_at=0", id).Scan(&uncertain); err != nil {
			return nil, err
		}
	}
	fd, err := m.socket(id)
	if err != nil {
		return nil, err
	}
	// Every lazy dial and reconnect uses the inspected socket, even if
	// a later launch replaces its name. Keep fd through the last dial.
	life, stopRouter := context.WithCancel(m.ctx)
	r := &router{
		home: b.Home, uploads: &m.uploads, ops: make(chan struct{}, opsAtOnce), programs: m.programs, local: localRecords{m.store, id, m.runtime, &m.bound}, ctx: life, cancel: stopRouter, socket: fd,
		client:     client.New(fmt.Sprintf("/proc/self/fd/%d", fd), b.Instance),
		recovering: make(chan struct{}), startSlot: make(chan struct{}, 1),
		active:  make(map[chan struct{}]struct{}),
		writers: make(map[int]*inputSlot), holds: make(map[int]*inputSlot),
		readers: make(map[int]chan struct{}), gates: make(map[int]*gate), pool: m.output, waiting: make(chan struct{}, 1), failing: &m.failing, invocations: &m.invocations,
	}
	for _, name := range strings.Fields(uncertain) {
		r.missed(name, LoginUnknown)
	}
	m.routers[id] = r
	return r, nil
}

// Join before allowing another client, without delaying other boxes.
func (m *Manager) detach(r *router) {
	m.mu.Lock()
	owned := m.routers[r.local.id] == r
	m.mu.Unlock()
	if !owned {
		return
	}
	r.stop()
	r.join()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routers[r.local.id] == r {
		delete(m.routers, r.local.id)
	}
}

// Bar refuses box calls from now on, and cancels those under way. Only a creation
// may still finish its save. Close waits for them all.
func (m *Manager) Bar() { m.cancel() }

// Close cancels outstanding calls and joins all routers before unlocking. It
// reports whether every box call returned in time.
func (m *Manager) Close() (joined bool) {
	m.once.Do(func() {
		if m.cancel == nil {
			return
		}
		m.cancel()
		defer m.abandon()
		m.mu.Lock()
		all := m.routers
		m.routers = nil
		m.mu.Unlock()
		for _, r := range all {
			r.stop()
		}
		// A filesystem call may never return. Keep the runtime locked
		// until it does, but bound the grace period for finishing creation.
		done := make(chan struct{})
		go func() {
			for _, r := range all {
				r.join()
			}
			m.actions.Wait()
			unix.Close(m.dir)
			unix.Close(m.lock)
			close(done)
		}()
		select {
		case <-done:
			m.joined = true
		case <-time.After(time.Second):
		}
	})
	return m.joined
}

type router struct {
	home        string
	uploads     *fileSlots
	copying     sync.Mutex        // held for a copy of logins into the box
	noLogin     map[string]string // under mu, the first copies that didn't work, by harness
	ops         chan struct{}     // the runs of noclip-ops
	programs    func() error      // the manager's
	probed      sync.Map          // by op, what it last said of a program where the box is
	local       localRecords
	client      *client.Box
	socket      int
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	recovering  chan struct{} // wake on start completion, clear on admission
	epoch       uint64        // every pause invalidates unfinished admission
	sending     int           // Initializes between their save and their write
	active      map[chan struct{}]struct{}
	prior       []chan struct{} // registrations in flight when admission closed
	startSlot   chan struct{}
	writers     map[int]*inputSlot
	holds       map[int]*inputSlot
	readers     map[int]chan struct{}
	failing     *sync.Map     // the manager's
	invocations *sync.Map     // the manager's
	dropped     sync.Map      // a stream → how far it was dropped unsaved
	gates       map[int]*gate // kept until the router goes
	pool        chan struct{}
	waiting     chan struct{}
	workers     sync.WaitGroup
	joined      sync.Once
	shut        context.CancelFunc // under mu, ends the live loop
}

func (r *router) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancel()
	if r.sending == 0 { // else the last one closes it
		r.client.Close()
	}
}

func (r *router) join() {
	r.joined.Do(func() {
		r.workers.Wait()
		unix.Close(r.socket)
	})
}

// begin registers a call before shutdown can start waiting. Never hold
// the admission lock across database or socket operations.
func (r *router) begin(ctx context.Context, requireReady bool) (context.Context, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil || requireReady && r.recovering != nil {
		return nil, nil, errStale
	}
	finished := make(chan struct{})
	r.active[finished] = struct{}{}
	r.workers.Add(1)
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.ctx, cancel)
	return call, func() {
		stop()
		cancel()
		r.mu.Lock()
		delete(r.active, finished)
		close(finished)
		r.mu.Unlock()
		r.workers.Done()
	}, nil
}

// Recovery itself needs the watch connection before admission opens.
func (r *router) watch(ctx context.Context, since uint64, timeout time.Duration) (client.Snapshot, error) {
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return client.Snapshot{}, err
	}
	defer done()
	return r.client.Watch(ctx, since, timeout)
}

type localRecords struct {
	db          *store.Store
	id, runtime string
	bound       *loopBound
}

type agent struct {
	child
	name string
}

// A delayed reference belongs to one router and two specific jobs. No
// permission to send follows from resolving an address.
type route struct {
	owner    *router
	from, to agent
}

var localName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func addressable(name string) bool {
	return name != "owner" && localName.MatchString(name)
}

// The socket selects the directory. The caller supplies only its process
// number and the target's exact local ID, never a sender name or box.
func (r *router) lookup(ctx context.Context, process int, target string) (route, error) {
	if process <= 0 || !addressable(target) {
		return route{}, errStale
	}
	ctx, done, err := r.begin(ctx, true)
	if err != nil {
		return route{}, err
	}
	defer done()
	from, to, err := r.local.resolve(ctx, r.client.Instance(), process, target)
	if err != nil {
		return route{}, err
	}
	return route{r, from, to}, nil
}

func (r *router) recheck(ctx context.Context, ref route) error {
	if ref.owner != r {
		return errStale
	}
	current, err := r.lookup(ctx, ref.from.Process, ref.to.name)
	if err != nil {
		return err
	}
	if ref.from != current.from || ref.to != current.to {
		return errStale
	}
	return nil
}

// Read both bindings in one SQLite snapshot. Each live driver is unique
// by agent and by job. Each started process has one job in its instance.
func (l localRecords) resolve(ctx context.Context, instance string, process int, target string) (agent, agent, error) {
	rows, err := l.db.DB.QueryContext(ctx, `SELECT s.agent,s.job,s.start_id,s.process
		FROM box_starts s JOIN box_drivers d USING(box,job,agent,harness)
		JOIN box_processes p USING(box,instance,process)
		JOIN box_instances i USING(box,instance) JOIN boxes b ON b.id=i.box
		WHERE s.box=? AND s.instance=? AND b.runtime_dir=? AND b.phase='running'
		AND i.retired_at IS NULL AND i.revision=b.launch_revision AND s.revision=i.revision
		AND s.kind='agent' AND s.outcome='started' AND d.disposition='live'
		AND p.exit_code IS NULL AND p.exit_unknown=0 AND p.forget_state='kept'
		AND (s.process=? OR s.agent=?)`, l.id, instance, l.runtime, process, target)
	if err != nil {
		return agent{}, agent{}, err
	}
	defer rows.Close()
	var from, to agent
	for rows.Next() {
		var a agent
		a.Box, a.Instance = l.id, instance
		if err := rows.Scan(&a.name, &a.Job, &a.ID, &a.Process); err != nil {
			return agent{}, agent{}, err
		}
		if a.Job == "" || !addressable(a.name) {
			return agent{}, agent{}, errStale
		}
		if a.Process == process {
			from = a
		}
		if a.name == target {
			to = a
		}
	}
	if err := rows.Err(); err != nil {
		return agent{}, agent{}, err
	}
	if from.Process == 0 || to.Process == 0 {
		return agent{}, agent{}, errStale
	}
	return from, to, nil
}
