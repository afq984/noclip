package boxes

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/creds"
)

// What came of copying a harness's login into a box, as the app is told.
const (
	LoginCopied  = "copied"
	LoginNone    = "none"    // the host has none to copy
	LoginFailed  = "failed"  // the box still has what it had
	LoginUnknown = "unknown" // the login was sent, and no end of it heard
	LoginRestart = "restart" // the box's program is too old: it needs one restart
)

// copyTimeout bounds the copy of one login file.
var copyTimeout = 30 * time.Second

// ErrNoLogin refuses a harness that the box wasn't made with.
var ErrNoLogin = errors.New("the box has no login of that harness")

// LoggedOut refuses a start in a box where the harness has no login, so that it could do nothing.
// The app is shown it.
type LoggedOut struct{ Box, Harness string }

func (e LoggedOut) Error() string {
	return fmt.Sprintf("box %s has no %s login. Copy it in the box's ⋯.", e.Box, report(e.Harness).Name)
}

// CopyLogins copies the host's login files of the named harnesses into a
// running box again, and says what came of each. Login bytes go to the box's
// command as its input, and nowhere else: not into records, logs or replies.
// Nothing is tried again by itself.
func (m *Manager) CopyLogins(ctx context.Context, s Setup, box string, names []string) (map[string]string, error) {
	r := m.opened(box)
	if r == nil {
		return nil, ErrNotOpen
	}
	b, err := records{m.store}.load(ctx, box)
	if err != nil {
		return nil, err
	}
	settings, err := records{m.store}.settings(ctx, box, b.Launch)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if s.Unboxed || !slices.Contains(settings.Harnesses, name) {
			return nil, ErrNoLogin
		}
	}
	// One copy at a time into a box: each removes what an earlier one left.
	r.copying.Lock()
	defer r.copying.Unlock()
	got := make(map[string]string, len(names))
	for _, name := range names {
		if got[name] = r.copyLogin(ctx, s.Home, name); got[name] == LoginCopied {
			if _, err := m.store.DB.ExecContext(context.WithoutCancel(ctx), `INSERT OR REPLACE INTO login_copies(box,harness,copied_at)
				VALUES(?,?,?)`, box, name, time.Now().UnixMilli()); err != nil {
				log.Printf("box %s: the copy of the %s login can't be noted: %v", box, name, err)
			}
		}
	}
	m.changed(box, nil)
	return got, nil
}

func (r *router) copyLogin(ctx context.Context, home, harness string) string {
	logins, err := creds.Logins(home, creds.Harness(harness))
	switch {
	case err != nil:
		log.Printf("box %s: the host's %s login can't be read: %v", r.local.id, harness, err)
		return LoginFailed
	case len(logins) == 0:
		return LoginNone
	}
	for _, login := range logins {
		if got := r.putLogin(ctx, login); got != LoginCopied {
			log.Printf("box %s: copy of the %s login: %s", r.local.id, harness, got)
			return got
		}
	}
	return LoginCopied
}

// putLogin runs the box's copy command for one login file. What the box says
// could hold anything, the login too: only its two words are looked for.
func (r *router) putLogin(ctx context.Context, login creds.Login) string {
	ctx, cancel := context.WithTimeout(ctx, copyTimeout)
	defer cancel()
	ctx, done, err := r.begin(ctx, true)
	if err != nil {
		return LoginFailed
	}
	defer done()
	said, err := r.client.Attach(ctx, client.Command{Args: login.Command()}, login.Data, 64)
	_, refused := errors.AsType[*client.ReplyError](err)
	switch {
	case errors.Is(err, client.ErrNoAttach):
		return LoginRestart
	case refused:
		return LoginFailed // nothing was sent
	case err != nil:
		return LoginUnknown
	case string(said) == creds.Copied+"\n":
		return LoginCopied
	case string(said) == "failed\n":
		return LoginFailed
	}
	return LoginUnknown
}
