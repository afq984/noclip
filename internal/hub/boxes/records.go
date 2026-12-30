// Package boxes owns the hub's records for boxes.
package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
	"golang.org/x/sys/unix"
)

type records struct{ db *store.Store }

type roots struct {
	Home, ConfigHome, DataHome, RuntimeDir, StateDir string
}

// Moved refuses a request for a box that was set up with a folder the hub no
// longer has there. The app is shown it: the paths are the host's own.
type Moved struct {
	Folder, Was, Now string
	Host             bool // of the host, which moves once its unit has ended
	Running          bool // the host's unit is known to run
	Gone             bool // the host is proven not to run
}

func (e Moved) Error() string {
	// The host's end with the command, so that nothing is copied along with it.
	switch {
	case e.Running:
		return fmt.Sprintf("the host still runs with %s at %s, and the hub now uses %s. "+
			"To end it and all its agents: systemctl --user stop noclip-host", e.Folder, e.Was, e.Now)
	case e.Gone:
		return fmt.Sprintf("the host has ended, so there is nothing to stop. It had %s at %s, and the hub now uses %s. "+
			"A new agent, or a message to a stopped one, starts it there.", e.Folder, e.Was, e.Now)
	case e.Host:
		return fmt.Sprintf("noclip can't tell whether the host has ended. It has %s at %s, and the hub now uses %s. "+
			"See: systemctl --user status noclip-host", e.Folder, e.Was, e.Now)
	}
	return fmt.Sprintf("this box was set up with %s at %s, but the hub now uses %s. To use the box, start the hub with %s again.",
		e.Folder, e.Was, e.Now, e.Was)
}

// moved names the first folder a request needs that isn't where the box was set
// up with it. A Stop needs only the runtime folder, which comes first.
func moved(was, now roots, on bool) error {
	for _, f := range []struct{ name, was, now string }{
		{"the runtime folder (XDG_RUNTIME_DIR)", was.RuntimeDir, now.RuntimeDir},
		{"the home folder (HOME)", was.Home, now.Home},
		{"the config folder (XDG_CONFIG_HOME)", was.ConfigHome, now.ConfigHome},
		{"the data folder (XDG_DATA_HOME)", was.DataHome, now.DataHome},
		{"the hub's state folder", was.StateDir, now.StateDir},
	} {
		if f.was != f.now {
			return Moved{Folder: f.name, Was: f.was, Now: f.now}
		}
		if !on {
			break
		}
	}
	return nil
}

// A snapshot of one box and its active instance. Zero revisions and the
// empty instance mean absent. An instance is opaque, never a host path.
// Leave last_request_id out so a prompt cannot invalidate a lifecycle step.
type box struct {
	ID, Label string
	CreatedAt int64
	roots
	Phase           string
	Desired, Launch int64
	Instance        string
	Protocol        int
	FirstSeenAt     int64
	// Distinguish two starts with identical settings across a retirement.
	retired int64

	initialLabel, initialHarnesses string // original label and sorted JSON set, even after edits
}

var errStale = errors.New("box state changed or operation out of order")

// ErrKeyReused refuses a creation key that already made another box.
var ErrKeyReused = errors.New("box creation request changed")

const selectBox = `SELECT b.id,b.label,b.created_at,b.home,b.config_home,b.data_home,b.runtime_dir,b.state_dir,
	b.phase,coalesce(b.desired_revision,0),coalesce(b.launch_revision,0),
	coalesce(i.instance,''),coalesce(i.protocol,0),coalesce(i.first_seen_at,0),coalesce(i.revision,0),
	(SELECT count(*) FROM box_instances WHERE box=b.id AND retired_at IS NOT NULL),b.create_label,b.create_harnesses
	FROM boxes b LEFT JOIN box_instances i ON i.box=b.id AND i.retired_at IS NULL`

func scanBox(row interface{ Scan(...any) error }) (box, error) {
	var b box
	var revision int64
	err := row.Scan(&b.ID, &b.Label, &b.CreatedAt, &b.Home, &b.ConfigHome, &b.DataHome, &b.RuntimeDir, &b.StateDir,
		&b.Phase, &b.Desired, &b.Launch, &b.Instance, &b.Protocol, &b.FirstSeenAt, &revision, &b.retired,
		&b.initialLabel, &b.initialHarnesses)
	if err != nil {
		return box{}, err
	}
	active := b.Instance != ""
	if active && (revision != b.Launch || b.Phase != "running" && b.Phase != "stopping" && b.Phase != "deleting") ||
		!active && b.Phase == "running" {
		return box{}, errors.New("inconsistent box instance")
	}
	return b, nil
}

func (r records) load(ctx context.Context, id string) (box, error) {
	return scanBox(r.db.DB.QueryRowContext(ctx, selectBox+" WHERE b.id=?", id))
}

func validPath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && utf8.ValidString(p) && !strings.ContainsRune(p, 0)
}

// SaveFolder records only a new, exclusively created directory after its
// parent has been synced. Preserve all 64 inode bits in SQLite's signed integer.
type SaveFolder func(role string, inode uint64, birth unix.StatxTimestamp) error

func (r records) saveFolder(ctx context.Context, id string) SaveFolder {
	// Once mkdir succeeds, a retry can only find an existing folder.
	// Finish its proof even if Stop has cancelled this start.
	ctx = context.WithoutCancel(ctx)
	return func(role string, inode uint64, birth unix.StatxTimestamp) error {
		return r.db.Tx(ctx, func(c *sql.Conn) error {
			return c.QueryRowContext(ctx, `INSERT INTO box_folders(box,role,inode,birth_sec,birth_nsec)
				VALUES(?,?,?,?,?) ON CONFLICT(box,role) DO UPDATE SET
				inode=excluded.inode,birth_sec=excluded.birth_sec,birth_nsec=excluded.birth_nsec
				RETURNING role`, id, role, int64(inode), birth.Sec, birth.Nsec).Scan(&role)
		})
	}
}

type CreateRequest struct {
	Device, Key, Label string // Device comes from authentication.
	Harnesses          []string
	// BindMounts are folders to give the new box, as the user named them, and
	// Folders is what checks them.
	BindMounts []launch.Bind
	Folders    *FolderBrowser
}

func unknownHarness(h string) bool { return h != "claude" && h != "codex" && h != "agy" }

// Only a committed insert returns true and may prepare a fresh home.
// A retry returns the current box, even if creation is still incomplete.
func (r records) create(ctx context.Context, q CreateRequest, paths roots) (box, bool, error) {
	return r.reserveBox(ctx, q, paths, func() string { return hub.ID("b-", 16) })
}

func (r records) reserveBox(ctx context.Context, q CreateRequest, paths roots, newID func() string) (box, bool, error) {
	if q.Device == "" || q.Device == hostDevice || len(q.Key) > 64 || !localName.MatchString(q.Key) ||
		!utf8.ValidString(q.Label) || slices.ContainsFunc(q.Harnesses, unknownHarness) {
		return box{}, false, errors.New("invalid box creation request")
	}
	names := append([]string{}, q.Harnesses...)
	slices.Sort(names)
	data, _ := json.Marshal(slices.Compact(names))
	asked := askedBinds(q.BindMounts)
next:
	for attempt := 0; ; attempt++ {
		b, err := scanBox(r.db.DB.QueryRowContext(ctx, selectBox+" WHERE b.create_device=? AND b.create_key=?", q.Device, q.Key))
		if err == nil && (b.initialLabel != q.Label || b.initialHarnesses != string(data)) {
			return box{}, false, ErrKeyReused
		}
		if err == nil {
			// As first asked, whatever the list has been edited to since.
			var had string
			err = r.db.DB.QueryRowContext(ctx, "SELECT coalesce((SELECT asked FROM bind_asks WHERE box=?),'')", b.ID).Scan(&had)
			if err == nil && had != asked {
				return box{}, false, ErrKeyReused
			}
			return b, false, err
		}
		if err != sql.ErrNoRows {
			return b, false, err
		}
		if attempt == 4 {
			return box{}, false, errors.New("box ID collision")
		}
		b = box{ID: newID(), Label: q.Label, CreatedAt: time.Now().UnixMilli(), roots: paths, Phase: "creating",
			initialLabel: q.Label, initialHarnesses: string(data)}
		socket := launch.SocketPath(b.RuntimeDir, b.ID)
		if !validPath(b.Home) || !validPath(b.ConfigHome) || !validPath(b.DataHome) || !validPath(b.StateDir) ||
			!validPath(b.RuntimeDir) || !launch.ValidID(b.ID) || b.ID == launch.HostID || len(socket) >= len(unix.RawSockaddrUnix{}.Path) {
			return box{}, false, errors.New("invalid box root, ID or socket path")
		}
		// Probe outside the write transaction. The installer must still
		// create the directory exclusively after reservation.
		for _, path := range []string{filepath.Join(b.ConfigHome, "noclip", "boxes", b.ID+".json"),
			filepath.Join(b.DataHome, "noclip", "boxes", b.ID), filepath.Join(b.StateDir, "boxes", b.ID),
			filepath.Dir(socket)} {
			if _, err := os.Lstat(path); err == nil {
				continue next
			} else if !errors.Is(err, os.ErrNotExist) {
				return box{}, false, err
			}
		}
		err = r.db.Tx(ctx, func(c *sql.Conn) error {
			if err := insertBox(ctx, c, b, q); err != nil || asked == "" {
				return err
			}
			_, err := c.ExecContext(ctx, "INSERT INTO bind_asks(box,asked) VALUES(?,?)", b.ID, asked)
			return err
		})
		if err == nil {
			return b, true, nil
		}
		if err != sql.ErrNoRows { // Otherwise another caller won the key or took this ID.
			return box{}, false, err
		}
	}
}

// askedBinds is the bind mounts that a creation names, in no order, or "".
func askedBinds(mounts []launch.Bind) string {
	if len(mounts) == 0 {
		return ""
	}
	asked := make([]string, len(mounts))
	for i, m := range mounts {
		one, _ := json.Marshal(launch.Bind{Path: m.Path, Write: m.Write})
		asked[i] = string(one)
	}
	slices.Sort(asked)
	return "[" + strings.Join(asked, ",") + "]"
}

func insertBox(ctx context.Context, c *sql.Conn, b box, q CreateRequest) error {
	return c.QueryRowContext(ctx, `INSERT INTO boxes(id,label,created_at,home,config_home,data_home,runtime_dir,state_dir,phase,
		create_device,create_key,create_label,create_harnesses) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT DO NOTHING RETURNING id`, b.ID, b.Label, b.CreatedAt, b.Home, b.ConfigHome, b.DataHome, b.RuntimeDir, b.StateDir, b.Phase,
		q.Device, q.Key, q.Label, b.initialHarnesses).Scan(&b.ID)
}

// Compare under BEGIN IMMEDIATE. The lifecycle owner still serialises
// external operations and joins old calls before reusing a launch attempt.
func (r records) change(ctx context.Context, expected box, f func(*sql.Conn, *box) error) error {
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		b, err := scanBox(c.QueryRowContext(ctx, selectBox+" WHERE b.id=?", expected.ID))
		if err != nil {
			return err
		}
		if b != expected {
			return errStale
		}
		if err := f(c, &b); err != nil {
			return err
		}
		return c.QueryRowContext(ctx, `UPDATE boxes SET label=?,phase=?,desired_revision=nullif(?,0),
			launch_revision=nullif(?,0) WHERE id=? RETURNING id`, b.Label, b.Phase, b.Desired, b.Launch, b.ID).Scan(&b.ID)
	})
}

func (r records) rename(ctx context.Context, b box, label string) error {
	if b.Phase == "deleting" {
		return errStale
	}
	return r.change(ctx, b, func(_ *sql.Conn, next *box) error {
		next.Label = label
		return nil
	})
}

// The first revision completes creation after the home is ready. Later
// edits only select the desired revision, even while a launch is in flight.
func (r records) configure(ctx context.Context, b box, s launch.Settings) error {
	if b.Phase == "deleting" || b.Desired == math.MaxInt64 {
		return errStale
	}
	if s.Program == "" || s.Program == "." || s.Program == ".." || strings.ContainsAny(s.Program, "/\x00") ||
		!utf8.ValidString(s.Program) || len(s.Picks) != 0 || !validPath(s.State) {
		return errors.New("invalid box settings")
	}
	for i, h := range s.Harnesses {
		if unknownHarness(h) || slices.Contains(s.Harnesses[:i], h) {
			return errors.New("invalid box harness selection")
		}
	}
	for _, p := range s.Protect {
		if !validPath(p) {
			return errors.New("invalid protected path")
		}
	}
	array := func(list []string) string {
		if list == nil {
			return "[]"
		}
		data, _ := json.Marshal(list)
		return string(data)
	}
	return r.change(ctx, b, func(c *sql.Conn, next *box) error {
		next.Desired++
		if next.Phase == "creating" {
			next.Phase = "stopped"
		}
		_, err := c.ExecContext(ctx, `INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect)
			VALUES(?,?,?,?,'[]',?,?)`, b.ID, next.Desired, s.Program, array(s.Harnesses), s.State, array(s.Protect))
		return err
	})
}

// History stays in the store. Only a desired or frozen revision can be
// selected for publication or recovery.
func (r records) settings(ctx context.Context, id string, revision int64) (launch.Settings, error) {
	s := launch.Settings{Picks: []string{}}
	var harnesses, protect string
	err := r.db.DB.QueryRowContext(ctx, `SELECT s.program,s.harnesses,s.state_dir,s.protect
		FROM box_settings s JOIN boxes b ON b.id=s.box
		WHERE s.box=? AND s.revision=? AND s.revision IN (b.desired_revision,b.launch_revision)
		AND b.phase<>'deleting'`, id, revision).Scan(&s.Program, &harnesses, &s.State, &protect)
	if err == nil {
		err = json.Unmarshal([]byte(harnesses), &s.Harnesses)
	}
	if err == nil {
		err = json.Unmarshal([]byte(protect), &s.Protect)
	}
	if id == launch.HostID && err == nil {
		s.Harnesses = hostHarnesses()
	}
	return s, err
}

func (r records) starting(ctx context.Context, b box) error {
	if b.Phase != "stopped" {
		return errStale
	}
	return r.change(ctx, b, func(_ *sql.Conn, next *box) error {
		next.Phase, next.Launch = "starting", b.Desired
		return nil
	})
}

// Bind only after a verified handshake. The primary key rules out reuse
// of an instance even after retirement.
func (r records) running(ctx context.Context, b box, instance string, protocol int) error {
	if b.Phase != "starting" {
		return errStale
	}
	return r.change(ctx, b, func(c *sql.Conn, next *box) error {
		next.Phase = "running"
		return c.QueryRowContext(ctx, `INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at)
			VALUES(?,?,?,?,?) RETURNING instance`, b.ID, instance, b.Launch, protocol, time.Now().UnixMilli()).Scan(&next.Instance)
	})
}

func (r records) stopping(ctx context.Context, b box) error {
	if b.Phase != "running" && b.Phase != "starting" {
		return errStale
	}
	return r.change(ctx, b, func(_ *sql.Conn, next *box) error {
		next.Phase = "stopping"
		return nil
	})
}

// ended requires confirmed unit exit or replacement. A replacement still
// runs under the frozen settings and needs its own handshake.
func (r records) ended(ctx context.Context, b box, reason string, replaced bool) error {
	if b.Launch == 0 || reason == "" || replaced && b.Phase != "running" {
		return errStale
	}
	if err := r.steersLeft(ctx, b.ID, b.Instance, "", nil); err != nil {
		return err
	}
	return r.change(ctx, b, func(c *sql.Conn, next *box) error {
		if replaced {
			next.Phase = "starting"
		} else {
			next.Launch = 0
			if b.Phase != "deleting" {
				next.Phase = "stopped"
			}
		}
		// The last run alone says whether it was cut off, and a Stop ends that too.
		if b.Instance != "" || reason == "stopped" {
			if _, err := c.ExecContext(ctx, forgetExit, b.ID); err != nil {
				return err
			}
		}
		if b.Instance == "" {
			return nil
		}
		var retired string
		if err := c.QueryRowContext(ctx, `UPDATE box_instances SET retired_at=?,retired_reason=?
			WHERE box=? AND instance=? AND retired_at IS NULL RETURNING instance`,
			time.Now().UnixMilli(), reason, b.ID, b.Instance).Scan(&retired); err != nil {
			return err
		}
		if err := endSends(ctx, c, b.ID, b.Instance, ""); err != nil {
			return err
		}
		for _, q := range []string{
			`UPDATE box_starts SET outcome='unknown' WHERE box=?1 AND instance=?2 AND outcome='pending'`,
			`UPDATE box_inputs SET outcome='unknown' WHERE box=?1 AND instance=?2 AND outcome='pending'`,
			`UPDATE box_requests SET body=NULL WHERE box=?1 AND state='dispatched' AND body IS NOT NULL
				AND job IN (SELECT job FROM box_starts WHERE box=?1 AND instance=?2)`,
			`UPDATE box_processes SET exit_unknown=1 WHERE box=?1 AND instance=?2 AND exit_code IS NULL AND exit_unknown=0`,
			finishDriver + ` AND i.retired_at IS NOT NULL AND s.harness ` + inRuns + ` AND s.outcome='started'`,
		} {
			if _, err := c.ExecContext(ctx, q, b.ID, b.Instance); err != nil {
				return err
			}
		}
		// What there is to resume is lost if the next update ends a run in its place.
		var left bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_drivers d JOIN box_starts s USING(box,job)
			WHERE s.box=? AND s.instance=? AND s.outcome='started' AND s.harness `+inRuns+` AND d.disposition<>'ended')`,
			b.ID, b.Instance).Scan(&left); err != nil {
			return err
		} else if left {
			return errStale
		}
		for _, q := range []string{
			// Even an unknown start can no longer be running. Preserve its
			// outcome and any earlier Resume target, but release the claim.
			`UPDATE box_drivers SET disposition='ended'
				WHERE box=?1 AND disposition<>'ended' AND job IN
				(SELECT job FROM box_starts WHERE box=?1 AND instance=?2)`,
		} {
			if _, err := c.ExecContext(ctx, q, b.ID, b.Instance); err != nil {
				return err
			}
		}
		return nil
	})
}

// An instance retired as "exited", or replaced, went without a Stop. Its box
// reads exited until it starts again or the user stops it.
const (
	exitRecorded = `SELECT EXISTS (SELECT 1 FROM box_instances WHERE box=? AND retired_reason IN ('exited','replacement'))`
	forgetExit   = `UPDATE box_instances SET retired_reason='past' WHERE box=? AND retired_reason IN ('exited','replacement')`
)

// dismiss records the user's Stop of a box that had already gone.
func (r records) dismiss(ctx context.Context, id string) error {
	_, err := r.db.DB.ExecContext(ctx, forgetExit, id)
	return err
}

// Record confirmation before host cleanup. A live launch must still end.
func (r records) deleting(ctx context.Context, b box) error {
	if b.Phase == "deleting" {
		return errStale
	}
	return r.change(ctx, b, func(_ *sql.Conn, next *box) error {
		next.Phase = "deleting"
		return nil
	})
}

// Remove the whole tree of records only after host cleanup.
// A launch still on record needs the caller's fresh unit stop proof.
func (r records) remove(ctx context.Context, b box, stopped bool) error {
	if !disposable.MatchString(b.ID) || b.Phase != "deleting" || !stopped && (b.Launch != 0 || b.Instance != "") {
		return errStale
	}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		// Without statistics SQLite scans the box for each deleted parent.
		// Limit sampling across boxes and restore the connection setting even on rollback.
		var limit string
		if err := c.QueryRowContext(ctx, "PRAGMA analysis_limit").Scan(&limit); err != nil {
			return err
		}
		defer c.ExecContext(context.Background(), "PRAGMA analysis_limit="+limit)
		if _, err := c.ExecContext(ctx, `PRAGMA analysis_limit=1000;
			ANALYZE box_expected_job; ANALYZE box_origin_job; ANALYZE box_resume_job;
			ANALYZE box_request_job; ANALYZE box_event_match;
			ANALYZE agent_expected_job; ANALYZE agent_origin_job`); err != nil {
			return err
		}
		for _, table := range []string{"box_sends", "run_starts", "agent_models", "agent_choices", "agent_moves", "agent_clears",
			"agent_names", "agent_commands", "send_comments", "send_files", "elsewhere_said", "harness_models", "turn_models", "login_rejections", "login_copies", "codex_commands", "codex_lists", "bind_asks", "agent_removals"} {
			if _, err := c.ExecContext(ctx, "DELETE FROM "+table+" WHERE box=?", b.ID); err != nil {
				return err
			}
		}
		for _, table := range []string{"notify_questions", "notify_turns", "notifications"} {
			if _, err := c.ExecContext(ctx, "DELETE FROM "+table+" WHERE machine=?", "box:"+b.ID); err != nil {
				return err
			}
		}
		return c.QueryRowContext(ctx, `DELETE FROM boxes WHERE id=? AND phase='deleting' AND launch_revision IS nullif(?,0)
			AND coalesce((SELECT instance FROM box_instances WHERE box=? AND retired_at IS NULL),'')=? RETURNING id`,
			b.ID, b.Launch, b.ID, b.Instance).Scan(&b.ID)
	})
}
