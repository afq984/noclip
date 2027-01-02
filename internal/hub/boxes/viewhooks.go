package boxes

import "github.com/afq984/noclip/internal/hub/boxes/adapter"

// A view may need the session ID before it can take even its first live frame.
// Until then the unbound view holds frames for harnesses that can move sessions.
type viewHooks struct {
	newView             func(c *convs, k viewKey, user, session, run string) view
	find                func(home, session string) (string, error)
	frame               func(adapter.Live) frameAction
	bind, nameSubagents bool
	// fileFirst says that the file has a text as soon as it comes live, and can change without
	// a frame or a new size. So the view is of one run, and is read often: as its NextRead says,
	// and every two seconds while someone looks. Frames can go, as nothing is lost with them.
	fileFirst bool
}

type frameAction struct {
	added, read, prompt, over, moved bool
}
