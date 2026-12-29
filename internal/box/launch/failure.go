package launch

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Why a start failed, for the hub to tell the user. The hub leaves an empty file
// before each start, and a launcher that can't go on writes its error there.
// Nothing that runs in the box, or that another program prints, gets there: no
// box mounts anything of the runtime folder.

// maxFailure is the most bytes of an error that the hub takes.
const maxFailure = 512

func failurePath(runtime, id string) string {
	return filepath.Join(runtime, "noclip", "box-start-errors", id)
}

// ExpectStart makes the file for box id's next start, which says nothing yet.
// Where it can't, an earlier start's is gone all the same.
func ExpectStart(runtime, id string) error {
	ForgetStart(runtime, id)
	path := failurePath(runtime, id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0600)
}

// ForgetStart removes box id's file.
func ForgetStart(runtime, id string) { os.Remove(failurePath(runtime, id)) }

// StartFailed says why the launcher couldn't start box id. A start that the hub
// didn't make has no file, and leaves none.
func StartFailed(runtime, id string, why error) {
	if runtime == "" || !ValidID(id) {
		return
	}
	f, err := os.OpenFile(failurePath(runtime, id), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return
	}
	f.WriteString(why.Error())
	f.Close()
}

// WhyFailed is what the launcher said of box id's last start, as one plain line,
// or "".
func WhyFailed(runtime, id string) string {
	b, _ := os.ReadFile(failurePath(runtime, id))
	line := strings.Join(strings.Fields(strings.ToValidUTF8(string(b), "\uFFFD")), " ")
	line = strings.Map(func(r rune) rune {
		if !unicode.IsGraphic(r) {
			return -1
		}
		return r
	}, line)
	if len(line) <= maxFailure {
		return line
	}
	n := maxFailure - len("…")
	for !utf8.RuneStart(line[n]) {
		n--
	}
	return line[:n] + "…"
}
