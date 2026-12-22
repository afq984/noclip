package boxes

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const liveCut = "NOCLIP_TEST_LIVE"

// Kill the hub at random moments while it starts and reads agents. Nothing that
// they wrote is lost or counted twice, each gets one Initialize, and each one
// that ended is released.
func TestLiveKilledHub(t *testing.T) {
	const script = "say 1; say 2; sleep .1; say 3; say 4; sleep .1; say 5; say 6"
	if os.Getenv(superviseCut) != "" {
		superviseWorker(t, func(m *Manager, id string, s Setup) {
			m.mu.Lock()
			r := m.routers[id]
			m.mu.Unlock()
			if r == nil || !m.open(id) {
				return
			}
			dir, err := os.MkdirTemp(os.Getenv(liveCut), "")
			check(t, err)
			startAgent(t.Context(), r, rand.Text(), script, dir)
		})
		return
	}
	dirs := t.TempDir()
	t.Setenv(liveCut, dirs)
	f := newFleet(t, 4)
	for _, id := range f.ids {
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	}
	waiting, life := 0, 200*time.Millisecond
	f.killed(t, func(hubs int) time.Duration {
		var all, n, failed int
		check(t, f.db.DB.QueryRow(`SELECT count(*),count(*) FILTER (WHERE startup='waiting' AND forget_state='kept'),
			count(*) FILTER (WHERE startup='failed' AND i.outcome='written' AND exit_code IS NULL)
			FROM box_processes p LEFT JOIN box_inputs i USING(box,instance,process)`).Scan(&all, &n, &failed))
		waiting += min(n, 1)
		if failed != 0 {
			t.Errorf("%d agents that run failed to start", failed)
		}
		if all >= 30 && hubs >= 30 || hubs == 200 {
			return 0
		} else if all < hubs {
			life += 100 * time.Millisecond // they're too slow to start agents
		}
		return life
	})
	f.hub(t)
	left := func() (n int) {
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_processes WHERE forget_state<>'forgotten'").Scan(&n))
		return n
	}
	until(t, "the agents to be released", func() bool { return left() == 0 })

	var all, bare int
	var read, wrote int64
	check(t, f.db.DB.QueryRow("SELECT count(*),sum(last_input_id<>1),sum(stdout_consumed) FROM box_processes").Scan(&all, &bare, &read))
	files, err := filepath.Glob(filepath.Join(dirs, "*", "*"))
	check(t, err)
	for _, name := range files {
		data, err := os.ReadFile(name)
		check(t, err)
		if filepath.Base(name) == "out" {
			wrote += int64(len(data))
		} else if strings.Count(string(data), "\n") != 1 {
			t.Errorf("%s was sent %q", name, data)
		}
	}
	t.Logf("%d agents, %d openings with one not ready", all, waiting)
	if bare != 0 || read != wrote || waiting == 0 || all < 30 {
		t.Errorf("%d agents had no Initialize; read %d of %d bytes", bare, read, wrote)
	}
}
