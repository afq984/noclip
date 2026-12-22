package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
	"golang.org/x/sys/unix"
)

// Manager owns one runtime root. Only the hub can select a box.
type Manager struct {
	lifecycle sync.Map
	actions   sync.WaitGroup
	grace     context.Context
	abandon   context.CancelFunc
	mu        sync.Mutex
	once      sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	runtime   string
	dir, lock int
	store     *store.Store
	routers   map[string]*router
	output    chan struct{}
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
	ctx, cancel := context.WithCancel(context.Background())
	grace, abandon := context.WithCancel(context.Background())
	return &Manager{grace: grace, abandon: abandon, ctx: ctx, cancel: cancel,
		runtime: root, dir: dir, lock: lock, routers: make(map[string]*router), output: make(chan struct{}, maxVisits)}, nil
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

// Setup comes from the serving hub. Only Prepare may populate the home.
type Setup struct {
	Home, ConfigHome, DataHome, RuntimeDir string
	Settings                               launch.Settings
	Prepare                                func(id string, harnesses []string) ([]string, error)
	Publish                                func(id string, s launch.Settings, first bool) error
}

type Creation struct {
	ID, Label, Phase    string
	Missing             []string
	Incomplete, Pending bool // abandoned preparation, or committed settings awaiting publication
}

// The original device and key identify one box even before it has an ID.
// Stop cancels an in-flight start and waits for its last callback.
func (m *Manager) acquire(ctx context.Context, s Setup, q CreateRequest, id string, start context.CancelFunc) (records, func(), error) {
	m.mu.Lock()
	r := records{m.store}
	if r.db == nil || m.ctx.Err() != nil || s.RuntimeDir != m.runtime {
		m.mu.Unlock()
		return r, nil, errStale
	}
	m.actions.Add(1)
	m.mu.Unlock()
	var held bool
	defer func() {
		if !held {
			m.actions.Done()
		}
	}()
	if id != "" {
		if err := r.db.DB.QueryRowContext(ctx, `SELECT create_device,create_key FROM boxes WHERE id=?`, id).Scan(&q.Device, &q.Key); err != nil {
			return r, nil, err
		}
	}
	type action struct {
		done   chan struct{}
		cancel context.CancelFunc
	}
	key := [2]string{q.Device, q.Key}
	mine := action{make(chan struct{}), start}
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
				close(mine.done)
				m.actions.Done()
			}
			var locked, current unix.Stat_t
			if unix.Fstat(m.dir, &locked) != nil || unix.Lstat(m.runtime+"/noclip", &current) != nil || locked.Dev != current.Dev || locked.Ino != current.Ino {
				release()
				return r, nil, errors.New("box runtime directory changed")
			}
			return r, release, nil
		}
		old := prev.(action)
		if id != "" && start == nil && old.cancel != nil {
			old.cancel()
		}
		select {
		case <-old.done:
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
	if out.Incomplete && !first {
		return out, errors.New("box creation incomplete")
	}
	if err := json.Unmarshal([]byte(b.initialHarnesses), &want.Harnesses); err != nil {
		return out, err
	}
	if first {
		// Once committed, only this caller can finish, even if the client left.
		ctx = m.grace
		out.Missing, err = s.Prepare(b.ID, want.Harnesses)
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
	out.Pending = err != nil
	return out, err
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
	if b.RuntimeDir != m.runtime || b.Launch == 0 {
		return nil, errStale
	}
	fd, err := m.socket(id)
	if err != nil {
		return nil, err
	}
	// Every lazy dial and reconnect uses the inspected socket, even if
	// a later launch replaces its name. Keep fd through the last dial.
	life, stopRouter := context.WithCancel(m.ctx)
	r := &router{
		local: localRecords{m.store, id, m.runtime}, ctx: life, cancel: stopRouter, socket: fd,
		client:     client.New(fmt.Sprintf("/proc/self/fd/%d", fd), b.Instance),
		recovering: make(chan struct{}), startSlot: make(chan struct{}, 1),
		active:  make(map[chan struct{}]struct{}),
		writers: make(map[int]*inputSlot), holds: make(map[int]*inputSlot),
		readers: make(map[int]chan struct{}), pool: m.output, waiting: make(chan struct{}, 1),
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

// Close cancels outstanding calls and joins all routers before unlocking.
func (m *Manager) Close() {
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
		case <-time.After(time.Second):
		}
	})
}

type router struct {
	local      localRecords
	client     *client.Box
	socket     int
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	recovering chan struct{} // wake on start completion, clear on admission
	active     map[chan struct{}]struct{}
	prior      []chan struct{} // registrations in flight when admission closed
	startSlot  chan struct{}
	writers    map[int]*inputSlot
	holds      map[int]*inputSlot
	readers    map[int]chan struct{}
	pool       chan struct{}
	waiting    chan struct{}
	workers    sync.WaitGroup
	joined     sync.Once
}

func (r *router) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancel()
	r.client.Close()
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
