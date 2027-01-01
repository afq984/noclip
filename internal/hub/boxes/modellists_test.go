package boxes

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// What an agent tells only adds to a harness's list, and nothing once the harness's server told it.
func TestOfferedModels(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	told := func(payload string) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return addOffered(t.Context(), c, k, []byte(payload)) }))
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
	f.exec(t, "UPDATE harness_lists SET asked=1")
	told(`{"models":[{"value":"late","name":"Late"}]}`)
	is("told after the server", "big:Big 1 old:Old")
	f.exec(t, "UPDATE harness_lists SET list='[{',asked=0")
	is("a damaged list", "")
	told(`{"models":[{"value":"big","name":"Big 1"}]}`)
	is("told after that", "big:Big 1")
}

func TestJoinedModels(t *testing.T) {
	many := func(from int) (all []claude.Model) {
		for i := range 300 {
			all = append(all, claude.Model{Value: fmt.Sprint("m", from+i), Name: strings.Repeat("x", 64)})
		}
		return all
	}
	all := joined(many(0), many(200))
	if b, err := json.Marshal(all); err != nil || len(b) > maxOffered || len(b) < maxOffered-100 || all[300].Value != "m300" {
		t.Errorf("%d models take %d bytes, and the first one added is %s (%v)", len(all), len(b), all[300].Value, err)
	}
}
