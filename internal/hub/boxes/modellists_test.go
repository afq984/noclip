package boxes

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// What an agent tells only adds to a harness's list, and nothing once the harness's server told it.
// Only what the server told takes a model out.
func TestOfferedModels(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	told := func(payload string) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return addOffered(t.Context(), c, k, []byte(payload)) }))
	}
	asked := func(server bool, models ...adapter.Model) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return saveOffered(t.Context(), c, "claude", models, server) }))
	}
	is := func(what, want string) {
		t.Helper()
		list, err := records{f.db}.offered(t.Context(), "claude")
		check(t, err)
		var all []string
		for _, m := range list {
			all = append(all, m.Value+":"+m.Name)
		}
		if got := strings.Join(all, " "); got != want {
			t.Errorf("%s: offers %q, want %q", what, got, want)
		}
	}
	told(`{"models":[{"value":"big","name":"Big 1"}]}`)
	told(`{"models":[{"value":"big","name":"Another"},{"value":"old","name":"Old"}]}`)
	told(`{"models":[]}`)
	told(`{"models":{}}`)
	is("told by agents", "big:Big 1 old:Old")
	big, small, late := adapter.Model{Value: "big", Name: "Big 2"}, adapter.Model{Value: "small", Name: "Small"}, adapter.Model{Value: "late", Name: "Late"}
	asked(false, small, big)
	is("a built-in answer", "small:Small big:Big 2 old:Old")
	told(`{"models":[{"value":"added","name":"Added"}]}`)
	is("told after it", "small:Small big:Big 2 old:Old added:Added")
	asked(true, big, late)
	is("the server's", "big:Big 2 late:Late")
	told(`{"models":[{"value":"old","name":"Old"}]}`)
	is("told after the server", "big:Big 2 late:Late")
	asked(false, small)
	is("then a built-in one", "small:Small big:Big 2 late:Late")
	f.exec(t, "UPDATE harness_lists SET list='[{',asked=0")
	is("a damaged list", "")
	told(`{"models":[{"value":"big","name":"Big 1"}]}`)
	is("told after that", "big:Big 1")
}

func TestJoinedModels(t *testing.T) {
	many := func(from int) (all []adapter.Model) {
		for i := range 200 {
			all = append(all, adapter.Model{Value: fmt.Sprint("m", from+i), Name: strings.Repeat("x", 64)})
		}
		return all
	}
	all := joined(many(0), many(100))
	if b, err := json.Marshal(all); err != nil || len(b) > maxOffered || len(b) < maxOffered-100 || all[200].Value != "m200" {
		t.Errorf("%d models take %d bytes, and the first one added is %s (%v)", len(all), len(b), all[200].Value, err)
	}
}
