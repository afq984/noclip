package boxes

// What an agent may ask for: whom it may write to, and how often agents may set
// each other off before the user has a say.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/msgwire"
)

var msgKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ask saves a start or a send, and answers in time also if that takes longer.
func (x *msgServer) ask(me asker, q msgwire.Request, late <-chan time.Time) msgwire.Answer {
	r := AgentRequest{Box: x.box, Agent: me.agent, Run: me.run, Key: q.Key, Text: q.Text}
	allow, counted := x.mayStart, ""
	switch {
	case !msgKey.MatchString(q.Key) || len(q.Text) > msgwire.MaxText || strings.TrimSpace(q.Text) == "":
		return sayNo("bad_request", "The key or the message is empty or too long. Nothing was sent.")
	case q.Op == "send":
		allow, r.To = x.mayWrite, q.To
		if r.To == "starter" {
			r.To = me.starter
		}
		if q.To == "starter" && me.starter == "owner" {
			return sayNo("not_allowed", "The user started you, not an agent: what you say in your turn reaches them. Nothing was sent.")
		}
	case q.Op == "start" && q.Name != "":
		r.Name, r.Harness, r.Folder, r.Model, r.Effort = q.Name, q.Harness, q.Folder, q.Model, q.Effort
	default:
		return sayNo("bad_request", unreadable)
	}
	select {
	case x.saves <- struct{}{}:
	default:
		return sayNo(msgwire.Busy, "noclip is still working on earlier requests")
	}
	done := make(chan msgwire.Answer, 1)
	go func() { // a save cut off part way closes the box, so it outlives the connection
		defer func() { <-x.saves }()
		ctx := context.WithoutCancel(x.ctx)
		agent, err := x.m.SaveAgentRequest(ctx, x.s, r, func() (err error) {
			counted, err = allow(ctx, me, r)
			return err
		})
		if err == nil {
			done <- x.saved(ctx, agent, r)
			return
		}
		a := x.fault(me, err)
		if a.Error != msgwire.Unknown {
			x.m.bound.giveBack(counted, me.agent+"/"+r.Key)
		}
		done <- a
	}()
	select {
	case a := <-done:
		return a
	case <-late:
	case <-x.ctx.Done():
	}
	return sayNo(msgwire.Unknown, "noclip is still working on it")
}

// notAllowed is an error with its own answer.
type notAllowed struct{ code, message string }

func (n notAllowed) Error() string { return n.message }

// refusals are the answers for what saves nothing. Any other error is unknown.
var refusals = []struct {
	err           error
	code, message string
}{
	{ErrNotOpen, msgwire.Busy, "noclip can't reach the agents here right now"},
	{ErrStarting, msgwire.Busy, "that agent is still starting"},
	{ErrStopped, "not_running", "That agent isn't running, so nothing was sent. Only a message from the user can start it again."},
	{ErrNotRunning, "not_running", "That agent isn't running, so nothing was sent."},
	{ErrQueueFull, "limit", "8 messages from agents already wait for that agent, so this one wasn't sent. End your turn instead of sending it again."},
	{ErrNotOffered, "bad_request", "That name, harness, model or effort can't be used. Nothing was started."},
	{ErrFolder, "bad_request", "An agent can't start in that folder. Nothing was started."},
	{ErrKeyReused, "bad_request", "This key was used for another request. Nothing was sent."},
	{ErrCallerGone, "not_allowed", "Your run is over or being stopped. Nothing was sent."},
}

// folderSays is what an agent is told of a folder, by why it can't be used. Any other reason is ErrFolder's.
var folderSays = map[string]string{
	"missing":    "There is no folder %s.",
	"not_folder": "%s isn't a folder.",
	"no_access":  "The folder %s can't be opened.",
}

// saved answers for an agent that was started or written to. The app hears of a
// new one here, as one without a process has nothing else to tell of it.
func (x *msgServer) saved(ctx context.Context, agent string, r AgentRequest) msgwire.Answer {
	a, run := msgwire.Answer{OK: true, Agent: agent}, AgentRun{Box: x.box, Agent: agent}
	x.changed()
	x.m.store.DB.QueryRowContext(ctx, "SELECT "+ShownName+",d.job FROM box_drivers d WHERE d.box=? AND d.agent=?", x.box, agent).Scan(&a.Name, &run.Run)
	a.Receipt, _ = r.record()
	// A retry can arrive after a resume. Only the original request names the right run.
	x.m.store.DB.QueryRowContext(ctx, `SELECT r.job FROM box_sends m JOIN box_requests r USING(box,hub_id)
 WHERE m.box=? AND m.device_id=? AND m.rid=?`, x.box, agentSource+r.Agent, a.Receipt).Scan(&a.Run)
	if r.To == "" && x.m.agents.Changed != nil {
		x.m.agents.Changed(run)
	}
	return a
}

// fault is the answer for an error, which the agent gets to see only in noclip's words.
func (x *msgServer) fault(me asker, err error) msgwire.Answer {
	if l, ok := errors.AsType[hourlyLimit](err); ok {
		return l.answer(time.Now())
	}
	if n, ok := errors.AsType[notAllowed](err); ok {
		return sayNo(n.code, n.message)
	}
	if f, ok := errors.AsType[*FolderError](err); ok && folderSays[f.Why] != "" {
		return sayNo("bad_request", fmt.Sprintf(folderSays[f.Why], f.Folder)+" Nothing was started.")
	}
	if old, ok := errors.AsType[NeedsRestart](err); ok { // before refusals: it comes as ErrNotOpen, which is asked again
		return sayNo("bad_request", old.Error()+" Nothing was started.")
	}
	for _, r := range refusals {
		if errors.Is(err, r.err) {
			return sayNo(r.code, r.message)
		}
	}
	log.Printf("box %s: a request of agent %s: %.300q", x.box, cmp.Or(me.agent, "?"), err.Error())
	return sayNo(msgwire.Unknown, "noclip can't tell whether it was saved")
}

// mayWrite lets an agent write to its starter and to those it started, both ways
// within the pair's bound. It returns what it counted under.
func (x *msgServer) mayWrite(ctx context.Context, me asker, r AgentRequest) (string, error) {
	var name, starter string
	err := x.m.store.DB.QueryRowContext(ctx, `SELECT `+ShownName+`,s.starter FROM box_drivers d JOIN `+starts+` s USING(box,job)
		WHERE d.box=? AND d.agent=?`, x.box, r.To).Scan(&name, &starter)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err != nil || r.To != me.starter && starter != me.agent {
		return "", notAllowed{"not_allowed", "You can write to agents you started (`noclip-api list` shows them) and to your starter. " +
			"Ask your starter to pass it on. Nothing was sent."}
	}
	pair := []string{x.box + "/" + me.agent, x.box + "/" + r.To}
	slices.Sort(pair)
	return x.count(me, strings.Join(pair, " "), r.Key, fmt.Sprintf("%d messages between you and %s in the last hour, so this one wasn't sent. "+
		"End your turn and tell the user.", hourly, cmp.Or(name, r.To)), pair...)
}

// mayStart counts all starts that one agent of the user's set off, directly or
// through others.
func (x *msgServer) mayStart(ctx context.Context, me asker, r AgentRequest) (string, error) {
	var first string
	if err := x.m.store.DB.QueryRowContext(ctx, `WITH RECURSIVE up(agent,starter,n) AS (
		SELECT d.agent,s.starter,0 FROM box_drivers d JOIN `+starts+` s USING(box,job) WHERE d.box=?1 AND d.agent=?2
		UNION SELECT d.agent,s.starter,n+1 FROM up JOIN box_drivers d ON d.box=?1 AND d.agent=up.starter JOIN `+starts+` s USING(box,job))
		SELECT agent FROM up ORDER BY n DESC LIMIT 1`, x.box, me.agent).Scan(&first); err != nil {
		return "", err
	}
	first = x.box + "/" + first
	return x.count(me, "starts "+first, r.Key, fmt.Sprintf("You and the agents that belong with you started %d others in the last hour, "+
		"so this one wasn't started. End your turn and tell the user.", hourly), first, x.box+"/"+me.agent)
}

func (x *msgServer) count(me asker, what, key, message string, agents ...string) (string, error) {
	ok, first, retryAt := x.m.bound.take(what, me.agent+"/"+key, agents...)
	if ok {
		return what, nil
	}
	if first {
		log.Printf("box %s: agent %s reached the bound of %d an hour: %s", x.box, me.agent, hourly, what)
	}
	return "", hourlyLimit{message, retryAt}
}

type hourlyLimit struct {
	message string
	at      time.Time
}

func (l hourlyLimit) Error() string { return l.message }

func (l hourlyLimit) answer(now time.Time) msgwire.Answer {
	seconds := max(1, int64((l.at.Sub(now)+time.Second-1)/time.Second))
	a := sayNo("limit", fmt.Sprintf("%s Retry in %d seconds.", l.message, seconds))
	a.RetryAfter, a.RetryAt = seconds, l.at.UnixMilli()
	return a
}
