package claude

import (
	"context"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// View is one session's conversation: the window of its file, and the live
// messages that have no row there yet. A prompt's live message goes only when
// a row holds the same content, or a live message that repeats it. Its ID alone
// is never enough, so in doubt it shows twice. A View doesn't say who sent a prompt, whether it was delivered
// or how a turn ended: the observations do.
type View struct {
	reading sync.Mutex // held through a Refresh, and taken before mu
	mu      sync.Mutex
	window  Window                    // changed by Refresh only
	live    []*liveMessage            // in the order first seen, those with a row too
	known   map[string][]*liveMessage // by ID and by block, up to sameID of them
	ends    map[any]int64             // each child's last item
	writing map[any]writing           // by child
	dirty   bool                      // rows may hold live messages that still show
	numbering
}

// sameID is how many live messages one ID finds. Claude Code prints a prompt
// once or twice. In a crafted output, any more just stay.
const sameID = 8

// writing is the agent's message that a child is writing.
type writing struct {
	message string         // MESSAGE/
	open    []*liveMessage // the notice for what was missed, or an empty one, and its unfinished blocks
}

type liveMessage struct {
	Row
	gone  bool  // a row or a later message holds it, or its child gave it up
	place int64 // the offset of a row that names it, even above the window, or math.MaxInt64
	heir  int64 // the offset of the row that holds this very message, or -1
	size  int   // about how many bytes it takes, without text

	frame *transcript.Value // while it's an unfinished block, as it began
	text  []byte            // what that has grown to
	grew  bool              // since it was last parsed
	grown bool              // since the readers were last told
}

func NewView() *View {
	return &View{known: map[string][]*liveMessage{}, ends: map[any]int64{}, writing: map[any]writing{}}
}

// Live takes one published item, and reports whether it added a message. End
// orders the items of one child, so each process needs a child of its own: with
// an old one, all that a resumed session prints would count as seen.
func (v *View) Live(child any, l Live) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if l.Unrecognized || l.End <= v.ends[child] {
		return false
	}
	v.ends[child] = l.End
	parsing.Lock()
	defer parsing.Unlock()
	if values(l.Frame) > valueBound {
		return (l.Type == "user" || l.Type == "assistant") && v.add(notice(v.next(), "row-too-large"), nil)
	}
	f, err := transcript.Decode(l.Frame)
	if err != nil || f.Get("parent_tool_use_id").String() != "" || f.Get("isSynthetic").Bool() {
		return false // a subagent's message, or the CLI's own text, which isn't a prompt
	}
	r, w := Row{Off: v.next()}, v.writing[child]
	r.link(f)
	switch same := w.message == f.Get("message", "id").String()+"/"; {
	case l.Type == "stream_event":
		return f.Has("api_message_id") && v.stream(child, f, l.Frame)
	case l.Type == "result" || l.Type == "assistant" && !same:
		v.giveUp(child)
	case l.Type == "assistant":
		if m := w.open[len(w.open)-1]; m.frame != nil { // This is all of it.
			v.writing[child] = writing{w.message, w.open[:len(w.open)-1]}
			m.frame, m.text, m.grown, m.id, m.size = nil, nil, true, r.id, size(l.Frame)
			m.Events = rows.Parse(f, transcript.Context{Off: m.Off})
			v.index(m, m.id)
			return false
		}
	}
	if slices.ContainsFunc(v.known[r.id], func(m *liveMessage) bool { return slices.Equal(m.blocks, r.blocks) }) {
		return false
	}
	r.Events = rows.Parse(f, transcript.Context{Off: r.Off})
	if len(r.Events) == 0 {
		return false
	}
	v.join(r)
	return v.add(r, l.Frame)
}

// join lets r stand for the waiting prompts that it repeats before its own. When
// Claude Code starts several together, it prints each alone, and the last with
// all the others, as their row will be. noclip's prompts have one block each, as
// long as boxes take no images. With images this must tell a joined message from
// one that begins with the text of the message before it.
func (v *View) join(r Row) {
	n := len(r.blocks) - 1
	if n < 1 || n > len(v.live) {
		return
	}
	others, sends := v.live[len(v.live)-n:], []string{}
	for i, m := range others {
		if m.id == r.id || !slices.Equal(m.blocks, r.blocks[i:i+1]) {
			return
		}
		sends = append(sends, m.id)
	}
	for _, m := range others {
		m.gone = true
	}
	if u := r.Events[0].User; u != nil {
		u.Sends = append(sends, u.Sends...)
	}
}

// stream takes a piece of the agent's message. The CLI writes no row before
// the message ends, so a notice stands for what a View missed of it.
func (v *View) stream(child any, f *transcript.Value, frame []byte) (added bool) {
	id, event, w := f.Get("api_message_id"), f.Get("event"), v.writing[child]
	if len(id.String()) > idBound {
		return false
	}
	typ, block := event.Get("type").String(), blockID(id, event.Get("index"))
	if message := id.String() + "/"; w.message != message {
		v.giveUp(child)
		w = writing{message, []*liveMessage{{}}}
		if typ != "message_start" {
			r := notice(v.next(), "joined-late")
			r.Events[0].Notice.Text = "Reconnected partway through this message. The rest shows when it's finished."
			r.block = message
			added = v.add(r, nil)
			w.open = slices.Clone(v.live[len(v.live)-1:])
		}
	}
	if typ == "content_block_start" {
		added = v.add(Row{Off: v.next(), block: block}, frame)
		w.open = append(w.open, v.live[len(v.live)-1])
		m, _ := transcript.Decode([]byte(`{"type":"assistant","message":{"content":[]}}`))
		m.Get("message", "content").Array = []*transcript.Value{event.Get("content_block")}
		v.live[len(v.live)-1].frame = m
	}
	if m := w.open[len(w.open)-1]; m.frame != nil && m.block == block {
		had := len(m.text)
		for _, x := range []*transcript.Value{event.Get("content_block"), event.Get("delta")} {
			m.text = append(append(m.text, x.Get("text").String()...), x.Get("thinking").String()...)
		}
		m.grew = m.grew || len(m.text) > had || typ == "content_block_start"
	}
	v.writing[child] = w
	return added
}

// Ended says that child has exited and all its output was given to Live. What
// it left unfinished goes, as no other child will finish it.
func (v *View) Ended(child any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.giveUp(child)
}

// giveUp removes what a child left unfinished.
func (v *View) giveUp(child any) {
	for _, m := range v.writing[child].open {
		m.gone, v.dirty = true, true
	}
	delete(v.writing, child)
}

// next is the Off of the next live message, which no other ever has.
func (v *View) next() int64 { return -1 - int64(len(v.live)) }

func (v *View) add(r Row, frame []byte) bool {
	m := &liveMessage{Row: r, place: math.MaxInt64, heir: -1, size: size(frame)}
	v.live = append(v.live, m)
	v.index(m, m.id)
	v.index(m, m.block)
	return true
}

func (v *View) index(m *liveMessage, id string) {
	if v.dirty = true; id != "" && len(v.known[id]) < sameID {
		v.known[id] = append(v.known[id], m)
	}
}

// size is about the most bytes kept for what a frame says.
func size(frame []byte) int { return len(frame) + 400*values(frame) }

// Refresh reads the file again, as Window.Next does. That can take long, but
// only another Refresh waits for it. After an error the old window stands. It
// reports whether to look again though nothing new happens: live messages wait
// for a row, or the file ends inside one. Some wait for as long as the View
// lives, such as a photo that Claude Code shrank, so don't look for ever.
func (v *View) Refresh(ctx context.Context, read func(off, n int64) (Range, error)) (waiting, unfinished bool, err error) {
	v.reading.Lock()
	defer v.reading.Unlock()
	w, err := v.window.Next(ctx, read)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.window, v.dirty = w, true
	v.settle()
	return slices.ContainsFunc(v.live, func(m *liveMessage) bool { return m.frame == nil && len(m.Events) > 0 }), w.Unfinished, err
}

// settle finds the live messages that the window's rows hold.
func (v *View) settle() {
	if !v.dirty {
		return
	}
	v.dirty = false
	for _, m := range v.live {
		if len(v.window.Rows) > 0 && m.place >= v.window.Rows[0].Off {
			m.place = math.MaxInt64 // unless a row still names it
		}
	}
	steps := 1 << 24
	for _, r := range v.window.Rows {
		took, left := v.take(r.blocks, r.merged, &steps)
		for i, id := range r.merged {
			for _, m := range v.known[id] {
				m.place = r.Off
				m.gone = m.gone || took[i] && slices.Equal(m.blocks, v.known[id][0].blocks)
			}
		}
		message := r.block[:strings.LastIndexByte(r.block, '/')+1]
		for _, m := range slices.Concat(v.known[r.id], v.known[r.block], v.known[message]) {
			m.place = r.Off
			if m.gone || len(m.blocks) > 0 && !slices.Equal(m.blocks, r.blocks) && !slices.Equal(m.blocks, left) {
				continue
			}
			if m.gone = true; message == "" || m.block != message { // not a notice
				m.heir = r.Off
			}
		}
	}
	for _, m := range v.live {
		if m.gone {
			m.Events, m.merged, m.frame, m.text, m.size = nil, nil, nil, nil, 512+len(m.blocks)*len(digest{})
		}
	}
}

// take finds the prompts that were joined into one message: for each in turn,
// the first run of blocks equal to its own, after the run before. One block
// always stays for the last prompt. It returns who was found, and the blocks
// left. A crafted list can't take forever: at 0 steps nothing more is found, so
// it shows twice.
func (v *View) take(blocks []digest, ids []string, steps *int) (took []bool, left []digest) {
	for _, id := range ids {
		found := false
		if known := v.known[id]; len(known) > 0 && len(known[0].blocks) > 0 {
			own := known[0].blocks
			for i := 0; !found && i+len(own) <= len(blocks) && *steps > 0; i++ {
				if *steps -= len(own); slices.Equal(own, blocks[i:i+len(own)]) && len(left)+len(blocks) > len(own) {
					found, left, blocks = true, append(left, blocks[:i]...), blocks[i+len(own):]
				}
			}
		}
		took = append(took, found)
	}
	return took, append(left, blocks...)
}

// Items is the conversation in order: the window's rows, and the live
// messages without one, whose Off is negative. Those keep their order. Each
// goes before a row that names it, and before those of all messages first seen
// after it. It isn't the whole conversation: rows leave at the top as the file
// grows. The View keeps the events, so change only copies of them. A negative
// Off means nothing to another View, or in the file.
func (v *View) Items() []Row {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.items()
}

func (v *View) items() (out []Row) {
	v.settle()
	before, next := make([]int64, len(v.live)), int64(math.MaxInt64)
	for i, m := range slices.Backward(v.live) {
		next = min(next, m.place)
		before[i] = next
	}
	i := 0
	for _, r := range append(slices.Clip(v.window.Rows), Row{Off: math.MaxInt64}) {
		for ; i < len(before) && before[i] <= r.Off; i++ {
			m := v.live[i]
			if m.frame != nil && m.grew { // Parsing it for every piece could take forever.
				b := m.frame.Get("message", "content").Array[0]
				if s := b.Get(b.Get("type").String()); s != nil { // the "text" of a text, or the "thinking" of a thinking
					s.Scalar = string(m.text)
				}
				parsing.Lock()
				m.Events, m.grew, m.grown = rows.Parse(m.frame, transcript.Context{Off: m.Off}), false, true
				parsing.Unlock()
			}
			if len(m.Events) > 0 {
				out = append(out, m.Row)
			}
		}
		out = append(out, r)
	}
	return out[:len(out)-1]
}

// Held is about how many bytes v's live messages take, and rather too many than
// too few. Nothing here limits them, and a box can print any number. The window
// comes on top, with a limit of its own.
func (v *View) Held() (n int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, m := range v.live {
		n += m.size + 10*len(m.text)
	}
	return n
}
