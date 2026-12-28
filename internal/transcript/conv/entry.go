package conv

import "github.com/afq984/noclip/internal/transcript"

// Entry is one row of a box agent's conversation, or one live message that has
// no row in the harness's file yet.
type Entry struct {
	// ID orders entries as they are shown: above 0, below 2^53, with gaps. It is
	// the first number of each event's ID; the second is the event's place in
	// Events, by which a handle finds it.
	ID int64
	// Events has whole texts, never cut, and at least one event. It is the
	// receiver's to change as far as transcript.Copy copies.
	Events []transcript.Event
	// Writing says that the harness is still writing this entry's text.
	Writing bool
	// Apart says that there may be others between this one and the next, which the receiver isn't
	// told of. It's for who has that part of the conversation.
	Apart bool
}

// State is what the hub has of a conversation.
type State string

const (
	Shown   State = ""        // Entries are the conversation
	Reading State = "reading" // the hub hasn't read the file yet: say nothing, and wait for News
	Empty   State = "empty"   // nothing here yet, as with a new agent
	Limited State = "limited" // too much output to show live: only what the file has, until the turn ends
	Unread  State = "unread"  // the hub can't read the file, and goes on trying
	Away    State = "away"    // the box isn't open, and the hub holds nothing of the conversation
)

// Update is what changed in a conversation since its reader last asked.
type Update struct {
	Gen     string // 16 hex digits. Within one Gen an ID never stands for two things.
	State   State
	Whole   bool    // Entries are all that the hub holds, and replace what the reader had
	Same    int64   // but with a lower ID than this it's what the reader had, if they had it
	Entries []Entry // in order: with Whole all, else those that are new or changed
	// FromStart says that the conversation starts with the first entry the hub
	// holds. Otherwise the file goes further back.
	FromStart bool
	Session   string // whose conversation it is, by the harness's ID
}
