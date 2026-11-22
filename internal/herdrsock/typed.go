package herdrsock

import (
	"context"
	"encoding/json"

	"github.com/afq984/noclip/internal/proto"
)

// Identity is the herdr surface used to attribute channel peers.
type Identity interface {
	AgentList(context.Context) ([]AgentInfo, error)
	PaneList(context.Context) ([]PaneInfo, error)
	ProcessInfo(context.Context, string) ([]Process, error)
}

type AgentInfo struct {
	Terminal      string `json:"terminal_id"`
	Pane          string `json:"pane_id"`
	Agent         string `json:"agent"`
	Status        string `json:"agent_status"`
	Name          string `json:"name"`
	Title         string `json:"title"`
	StrippedTitle string `json:"terminal_title_stripped"`
	CWD           string `json:"cwd"`
	ForegroundCWD string `json:"foreground_cwd"`
	StateSeq      uint64 `json:"state_change_seq"`
	CompletionSeq uint64 `json:"completion_seq"`
	Ready         bool   `json:"interactive_ready"`
}
type Scroll struct {
	Offset int `json:"offset_from_bottom"`
	Rows   int `json:"viewport_rows"`
}
type PaneInfo struct {
	ID       string `json:"pane_id"`
	Terminal string `json:"terminal_id"`
	Agent    string `json:"agent"`
	Label    string `json:"label"`
	Scroll   Scroll `json:"scroll"`
}
type Process struct {
	PID   int      `json:"pid"`
	Name  string   `json:"name"`
	Argv  []string `json:"argv"`
	Argv0 string   `json:"argv0"`
	CWD   string   `json:"cwd"`
}

func (c Client) decode(ctx context.Context, method string, params, out any) error {
	b, e := c.Call(ctx, method, params)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, out)
}
func (c Client) AgentList(ctx context.Context) ([]AgentInfo, error) {
	var out struct {
		Agents []AgentInfo `json:"agents"`
	}
	e := c.decode(ctx, "agent.list", struct{}{}, &out)
	return out.Agents, e
}
func (c Client) Resolve(ctx context.Context, terminal string) (AgentInfo, error) {
	a, e := c.AgentList(ctx)
	if e != nil {
		return AgentInfo{}, e
	}
	for _, v := range a {
		if v.Terminal == terminal {
			return v, nil
		}
	}
	return AgentInfo{}, &proto.Error{Code: "terminal_not_found", Message: "unknown terminal"}
}
func (c Client) PaneList(ctx context.Context) ([]PaneInfo, error) {
	var out struct {
		Panes []PaneInfo `json:"panes"`
	}
	e := c.decode(ctx, "pane.list", struct{}{}, &out)
	return out.Panes, e
}
func (c Client) PaneGet(ctx context.Context, pane string) (PaneInfo, error) {
	var out struct {
		Pane PaneInfo `json:"pane"`
	}
	e := c.decode(ctx, "pane.get", map[string]any{"pane_id": pane}, &out)
	return out.Pane, e
}
func (c Client) PaneRead(ctx context.Context, pane, source string, lines int) (string, error) {
	p := map[string]any{"pane_id": pane, "source": source, "format": "ansi", "strip_ansi": false}
	if lines > 0 {
		p["lines"] = lines
	}
	var out struct {
		Read struct {
			Text string `json:"text"`
		} `json:"read"`
	}
	e := c.decode(ctx, "pane.read", p, &out)
	return out.Read.Text, e
}
func (c Client) SendText(ctx context.Context, pane, text string) error {
	_, e := c.Call(ctx, "pane.send_text", map[string]any{"pane_id": pane, "text": text})
	return e
}
func (c Client) SendKeys(ctx context.Context, pane string, keys []string) error {
	_, e := c.Call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": keys})
	return e
}
func (c Client) ProcessInfo(ctx context.Context, pane string) ([]Process, error) {
	var out struct {
		Info struct {
			Processes []Process `json:"foreground_processes"`
		} `json:"process_info"`
	}
	e := c.decode(ctx, "pane.process_info", map[string]any{"pane_id": pane}, &out)
	for i := range out.Info.Processes {
		p := &out.Info.Processes[i]
		if len(p.Argv) == 0 && p.Argv0 != "" {
			p.Argv = []string{p.Argv0}
		}
	}
	return out.Info.Processes, e
}
