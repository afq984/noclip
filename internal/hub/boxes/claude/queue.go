package claude

// Queue is one dispatch snapshot. Turn is the live driver's open turn,
// empty when idle. CandidateBytes counts the entire oldest held line.
type Queue struct {
	Checkpoint
	Session, Turn  string
	CandidateBytes int
	Written        []WrittenPrompt // but for lines that were Released before the last one
	Clears         bool            // the candidate is a /clear
	Cleared        bool            // the last of Written is one
}

// WrittenPrompt counts one written line even if it has no matched events.
type WrittenPrompt struct {
	LineID    string
	LineBytes int
	Events    []PromptEvent
}

// PromptEvent is an applied receipt or listed observation for this line.
// Result means a later applied result closed the listed turn.
type PromptEvent struct {
	Kind, Turn string
	Version    int
	Payload    []byte
	Result     bool
}
