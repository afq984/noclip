package boxes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
)

// interruptRounds is how many rounds each way takes, for a measurement.
const interruptRounds = "NOCLIP_TEST_INTERRUPT_ROUNDS"

// What the pinned Claude Code makes of an Interrupt that comes around the end of
// its turn, while another message already waits in it. That message always gets a
// turn and stays in the conversation, and an Interrupt that hit it doesn't say
// that it ended the turn it names.
func TestRealClaudeInterrupt(t *testing.T) { interruptReal(t, "checked") }

// The same with Interrupts written later than the hub would, to hit the gap that
// it can't close.
func TestRealClaudeInterruptLate(t *testing.T) { interruptReal(t, "unchecked") }

func interruptReal(t *testing.T, way string) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	rounds := 8
	if n, err := strconv.Atoi(os.Getenv(interruptRounds)); err == nil {
		rounds = n
	}
	name := regexp.MustCompile(`(?:long|short)-\w+;`)
	last := func(said string) string {
		all := name.FindAllString(said, -1)
		if len(all) == 0 {
			return ""
		}
		return all[len(all)-1]
	}
	asked, answer := make(chan string, 100), make(chan bool)
	model := &scriptedModel{hold: func(ctx context.Context, said string) {
		message := last(said)
		if strings.HasPrefix(message, "long") {
			asked <- message
			select {
			case <-answer:
			case <-ctx.Done():
			}
			return
		}
		select {
		case <-time.After(30 * time.Millisecond):
		case <-ctx.Done():
		}
	}}
	f, id := realFleet(t, model)
	f.paired(t, "device")
	started, _ := realAgent(t, f, id, model)
	agent := started.Agent
	d, err := f.loadDriver(t.Context(), id, agent)
	check(t, err)
	k := child{d.startKey, d.Process}
	// ended is how a message's turn ended.
	ended := func(message uint64) (how string) {
		check(t, f.db.DB.QueryRow(`SELECT coalesce((SELECT CAST(e.payload AS TEXT)->>'subtype' FROM box_events e JOIN box_requests r USING(box)
			WHERE r.box=? AND r.hub_id=? AND e.kind='result' AND e.decision='applied' AND e.turn=r.line_id),'')`, id, message).Scan(&how))
		return how
	}
	waited := map[string]string{} // how each waiting message ended
	shown := false
	found, begun := map[string]int{}, time.Now()
	for i := range rounds {
		tag, delay := fmt.Sprintf("%s%d;", way, i), time.Duration(i*40/rounds)*time.Millisecond
		first := f.message(t, "device", id, agent, "long-"+tag)
		for got := range asked {
			if got == "long-"+tag {
				break
			}
		}
		second := f.message(t, "device", id, agent, "short-"+tag)
		until(t, "the second message to wait", func() bool { return f.appSays(t, "device")[f.rid(t, id, second)].Outcome == "delivered" })
		turn, over, end := f.turnOf(t, id, agent), make(chan bool), make(chan bool)
		rid := randomRID()
		finish := func() {
			select {
			case answer <- true:
			case <-over: // it was interrupted
			}
			close(end)
		}
		var said string
		if way == "checked" {
			time.AfterFunc(delay, finish)
			s, err := f.m.Send(t.Context(), Send{Device: "device", RID: rid, Box: id, Agent: agent, Kind: "interrupt", Run: d.Job, Turn: turn}, 1<<10, 8)
			check(t, err)
			said = s.State + " " + s.Reason
		} else {
			go finish()
			time.Sleep(delay)
			for late := time.Now().Add(time.Second); ; {
				var open string
				check(t, f.db.DB.QueryRow("SELECT coalesce(turn,'') FROM box_drivers WHERE box=? AND agent=?", id, agent).Scan(&open))
				said = "nothing open"
				if open != "" {
					w, err := f.opened(t, id).issueInterrupt(t.Context(), k, request{Source: "device", Key: randomRID(), Kind: "interrupt", Turn: open})
					if err != nil && !errors.Is(err, errStale) {
						t.Fatal(err)
					}
					if said = "written"; err == nil && w.Outcome != client.NotWritten {
						break
					}
				}
				if time.Now().After(late) || ended(second) != "" {
					break
				}
			}
		}
		for late := time.Now().Add(5 * time.Second); time.Now().Before(late) && (ended(second) == "" || ended(first) == ""); {
			time.Sleep(5 * time.Millisecond)
		}
		close(over)
		<-end
		how := map[string]string{"": "LOST", "success": "ran", "error_during_execution": "interrupted"}
		line := fmt.Sprintf("answered %q; first %s, waiting one %s", said, how[ended(first)], how[ended(second)])
		if waited["short-"+tag] = how[ended(second)]; ended(second) == "" {
			t.Errorf("%s: %s, says %+v", tag, line, f.appSays(t, "device")[f.rid(t, id, second)])
		}
		if way == "checked" {
			s := f.appSays(t, "device")[rid]
			line += fmt.Sprintf("; reads %s %s %s", s.State, s.Outcome, s.Reason)
			if how[ended(first)] == "interrupted" && s.Outcome != "delivered" || how[ended(second)] == "interrupted" && s.Reason != "turn_changed" {
				t.Errorf("%s: %s", tag, line)
			}
			var hit []string
			if how[ended(second)] == "interrupted" {
				hit = []string{f.appSays(t, "device")[f.rid(t, id, second)].PromptUID}
			}
			if !slices.Equal(s.Hit, hit) {
				t.Errorf("%s: %s, and names %v, want %v", tag, line, s.Hit, hit)
			}
		}
		if how[ended(second)] == "interrupted" {
			f.message(t, "device", id, agent, "short-next;"+tag)
			next := ""
			until(t, "the next request", func() bool {
				for _, said := range model.requests() {
					if strings.Contains(said, "short-next;"+tag) {
						next = said
						break
					}
				}
				return next != ""
			})
			at := strings.Index(next, "short-"+tag)
			line += fmt.Sprintf("; in the next request %v", at >= 0)
			if at >= 0 && !shown {
				shown = true
				t.Logf("the next request: …%s", next[max(0, at-200):])
			}
			until(t, "its end", func() bool { return f.turnOf(t, id, agent) == "" })
		}
		found[line]++
	}
	for _, line := range slices.Sorted(maps.Keys(found)) {
		t.Logf("%s: %d × %s", way, found[line], line)
	}
	t.Logf("%s: %s a round", way, (time.Since(begun) / time.Duration(rounds)).Round(time.Millisecond))
	// What the model is told afterwards still has each of them.
	f.message(t, "device", id, agent, "short-end;")
	var all string
	until(t, "the last message", func() bool {
		for _, said := range model.requests() {
			if last(said) == "short-end;" {
				all = said
			}
		}
		return all != ""
	})
	kept := map[string]int{}
	for message, how := range waited {
		if kept[fmt.Sprintf("%s, in the conversation %v", how, strings.Contains(all, message))]++; !strings.Contains(all, message) {
			t.Errorf("%s was %s and isn't in the conversation", message, how)
		}
	}
	t.Log("waiting messages:", kept)
}
