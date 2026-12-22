package claude

import (
	"context"
	"math"
	"slices"
	"sync"

	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// View is one session's conversation: the window of its file, and the live
// messages that have no row there yet. A prompt's live message goes only when
// a row holds the same content. Its ID alone is never enough, so in doubt it
// shows twice. A View doesn't say who sent a prompt, whether it was delivered
// or how a turn ended: the observations do.
type View struct {
	reading sync.Mutex // held through a Refresh, and taken before mu
	mu      sync.Mutex
	window  Window                    // changed by Refresh only
	live    []*liveMessage            // in the order first seen, those with a row too
	known   map[string][]*liveMessage // by ID, up to sameID of them
	ends    map[any]int64             // each child's last item
	dirty   bool                      // rows may hold live messages that still show
}

// sameID is how many live messages one ID finds. Claude Code prints a prompt
// once or twice. In a crafted output, any more just stay.
const sameID = 8

type liveMessage struct {
	Row
	gone  bool  // a row holds it
	place int64 // the offset of a row that names it, even above the window, or math.MaxInt64
	size  int   // about how many bytes it takes
}

func NewView() *View {
	return &View{known: map[string][]*liveMessage{}, ends: map[any]int64{}}
}

// Live takes one published item, and reports whether it added a message. End
// orders the items of one child, so each process needs a child of its own: with
// an old one, all that a resumed session prints would count as seen.
func (v *View) Live(child any, l Live) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if l.Unrecognized || l.Type == "stream_event" || l.End <= v.ends[child] {
		return false
	}
	v.ends[child] = l.End
	if values(l.Frame) > valueBound {
		return (l.Type == "user" || l.Type == "assistant") && v.add(notice(v.next(), "row-too-large"), nil)
	}
	f, err := transcript.Decode(l.Frame)
	if err != nil || f.Get("parent_tool_use_id").String() != "" || f.Get("isSynthetic").Bool() {
		return false // a subagent's message, or the CLI's own text, which isn't a prompt
	}
	r := Row{Off: v.next()}
	r.link(f)
	if slices.ContainsFunc(v.known[r.id], func(m *liveMessage) bool { return slices.Equal(m.blocks, r.blocks) }) {
		return false
	}
	r.Events = rows.Parse(f, transcript.Context{Off: r.Off})
	return len(r.Events) > 0 && v.add(r, l.Frame)
}

// next is the Off of the next live message, which no other ever has.
func (v *View) next() int64 { return -1 - int64(len(v.live)) }

func (v *View) add(r Row, frame []byte) bool {
	m := &liveMessage{Row: r, place: math.MaxInt64, size: len(frame) + 400*values(frame)}
	v.live = append(v.live, m)
	if v.dirty = true; m.id != "" && len(v.known[m.id]) < sameID {
		v.known[m.id] = append(v.known[m.id], m)
	}
	return true
}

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
	return slices.ContainsFunc(v.live, func(m *liveMessage) bool { return !m.gone }), w.Unfinished, err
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
		for _, m := range v.known[r.id] {
			m.place = r.Off
			m.gone = m.gone || len(m.blocks) == 0 || slices.Equal(m.blocks, r.blocks) || slices.Equal(m.blocks, left)
		}
	}
	for _, m := range v.live {
		if m.gone {
			m.Events, m.size = nil, 512+len(m.blocks)*len(digest{})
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
func (v *View) Items() (out []Row) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.settle()
	before, next := make([]int64, len(v.live)), int64(math.MaxInt64)
	for i, m := range slices.Backward(v.live) {
		next = min(next, m.place)
		before[i] = next
	}
	i := 0
	for _, r := range append(slices.Clip(v.window.Rows), Row{Off: math.MaxInt64}) {
		for ; i < len(before) && before[i] <= r.Off; i++ {
			if !v.live[i].gone {
				out = append(out, v.live[i].Row)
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
		n += m.size
	}
	return n
}
