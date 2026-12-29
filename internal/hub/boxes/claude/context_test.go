package claude

import (
	"encoding/json"
	"fmt"
	"testing"
)

// The figures are what each answer of the main conversation had, and what Claude Code says
// of where it compacts. What isn't known any more is gone.
func TestContext(t *testing.T) {
	usage := func(input, written, read, output int) string {
		return fmt.Sprintf(`{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d}`, input, written, read, output)
	}
	answer := func(model, usage, more string) string {
		return `{"type":"assistant","message":{"model":"` + model + `","usage":` + usage + `}` + more + `}`
	}
	whole := func(usage, more string) string {
		return `{"type":"stream_event","event":{"type":"message_delta","usage":` + usage + `}` + more + `}`
	}
	reply := func(r string) string {
		return `{"type":"control_response","response":{"subtype":"success","request_id":"r","response":` + r + `}}`
	}
	const (
		main, sub = `,"parent_tool_use_id":null`, `,"parent_tool_use_id":"toolu_1"`
		command   = `{"type":"result","subtype":"success","is_error":false,"num_turns":0,"local_command":"model"}`
	)
	limit := func(model string, window, threshold int) string {
		return reply(fmt.Sprintf(`{"model":%q,"maxTokens":%d,"autoCompactThreshold":%d,"isAutoCompactEnabled":true,"totalTokens":5}`, model, window, threshold))
	}
	first := []string{answer("m", usage(10, 20, 30000, 1), main), limit("big", 200000, 167000)} // 30031 of 167000
	for name, x := range map[string]struct {
		frames []string
		want   string // used/limit, "ask" while the hub has to ask, and "news" if the last frame changed what the app gets
	}{
		"no limit yet":     {first[:1], "30031/0 ask"},
		"limit":            {first, "30031/167000 news"},
		"limit first":      {[]string{first[1], first[0]}, "30031/167000 news"},
		"whole answer":     {append(first, whole(`{"output_tokens":500}`, main)), "30530/167000 news"},
		"told twice":       {append(first, whole(`{"output_tokens":400}`, ""), whole(`{"output_tokens":500}`, "")), "30530/167000 news"},
		"same again":       {append(first, first[0]), "30031/167000"},
		"input told later": {append(first, whole(usage(15, 0, 45000, 500), main)), "45535/167000 news"},
		"nulls":            {append(first, whole(`{"input_tokens":null,"output_tokens":500}`, main)), "30530/167000 news"},
		"next step":        {append(first, answer("m", usage(1, 0, 40000, 1), main)), "40002/167000 news"},
		"no compaction":    {[]string{first[0], reply(`{"model":"big","maxTokens":200000,"isAutoCompactEnabled":false,"autoCompactThreshold":167000}`)}, "30031/200000 news"},
		"no threshold":     {[]string{first[0], reply(`{"model":"big","maxTokens":200000,"isAutoCompactEnabled":true}`)}, "30031/200000 news"},
		"useless reply":    {[]string{first[0], reply(`{"model":"big","maxTokens":"many"}`)}, "30031/0 ask"},
		"another's reply":  {append(first, reply(`{"models":[],"applied":{"model":"big"}}`)), "30031/167000"},

		"subagent":           {append(first, answer("m", usage(1, 1, 90000, 1), sub)), "30031/167000"},
		"subagent's whole":   {append(first, whole(`{"output_tokens":9000}`, sub)), "30031/167000"},
		"Claude Code's word": {append(first, answer("<synthetic>", usage(0, 0, 0, 0), main)), "30031/167000"},
		"damaged":            {append(first, answer("m", `{"input_tokens":"many"}`, main), whole(`7`, main)), "30031/167000"},
		"quoted":             {append(first, `{"type":"stream_event","event":{"type":"content_block_delta","text":"\"message_delta\"","usage":{"output_tokens":9}}}`), "30031/167000"},
		"only its text says": {append(first, `{"type":"stream_event","event":{"type":"content_block_delta","kind":"message_delta","usage":{"output_tokens":9}}}`), "30031/167000"},

		"compacted":             {append(first, `{"type":"system","subtype":"compact_boundary"}`), "0/167000 news"},
		"compacted, then whole": {append(first, `{"type":"system","subtype":"compact_boundary"}`, whole(`{"output_tokens":500}`, main)), "0/167000"},
		"after a compaction":    {append(first, `{"type":"system","subtype":"compact_boundary"}`, answer("m", usage(1, 0, 5000, 1), main)), "5002/167000 news"},
		"cleared":               {append(first, `{"type":"conversation_reset","trigger":"clear"}`), "0/0 news"},
		"after a clear":         {append(first, `{"type":"conversation_reset","trigger":"clear"}`, first[0]), "30031/0 ask"},

		"model set":            {append(first, reply(`{"model":"small"}`)), "30031/0 ask news"},
		"another model":        {append(first, reply(`{"model":"small"}`), limit("small", 100000, 67000)), "0/67000"},
		"another model's":      {append(first, reply(`{"model":"small"}`), limit("small", 100000, 67000), answer("s", usage(1, 0, 40000, 1), main)), "40002/0 ask"},
		"the same model":       {append(first, reply(`{"model":"big"}`), first[1]), "30031/167000 news"},
		"a command":            {append(first, command), "30031/0 ask news"},
		"a turn's end":         {append(first, `{"type":"result","subtype":"success","is_error":false,"num_turns":1}`), "30031/167000"},
		"another answers":      {append(first, answer("s", usage(1, 0, 40000, 1), main)), "40002/0 ask news"},
		"another, and its own": {append(first, answer("s", usage(1, 0, 40000, 1), main), limit("small", 100000, 67000)), "40002/67000 news"},
	} {
		var c Checkpoint
		var got string
		for _, frame := range x.frames { // each from the state saved with the one before
			o, err := Decode(Input{Checkpoint: c, Session: session, Stdout: frames(frame)})
			if err != nil || len(o.Faults) > 0 {
				t.Fatal(name, err, o.Faults)
			}
			c = Checkpoint{Stdout: c.Stdout + o.Stdout, Version: o.Version, State: o.State}
			var saved state
			if err := json.Unmarshal(o.State, &saved); err != nil {
				t.Fatal(err)
			}
			got = fmt.Sprintf("%d/%d", saved.Context.Used, saved.Context.Limit)
			if saved.Context.Used > 0 && saved.Context.Limit == 0 {
				got += " ask"
			}
			if o.Recounted {
				got += " news"
			}
		}
		if got != x.want {
			t.Errorf("%s: %s, want %s", name, got, x.want)
		}
	}
}
