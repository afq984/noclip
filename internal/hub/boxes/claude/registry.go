package claude

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/box/client"
)

// Bounds on the registry helper's report.
const (
	RegistryBound = 64 << 10 // the whole report, in bytes
	maxEntry      = 4 << 10  // one entry file
)

// registryScript prints the live-session registry, HOME/.claude/sessions, in
// the form ParseRegistry reads:
//
//	noclip-registry 1
//	domain linux:MACHINE_ID:PID_NAMESPACE   formed as the CLI forms pidDomain
//	dir missing | dir unreadable | dir ok   missing only if a readable parent's listing lacks it
//	entry NAME FILE STAT   a candidate whose /proc/PID exists: its file and /proc/PID/stat
//	                       (at most 1 KiB, or nothing if it can't be read) in base64; these come first
//	gone NAME              a candidate without /proc/PID
//	unreadable NAME        a candidate whose read failed
//	big NAME               a candidate over maxEntry bytes
//	odd                    a *.json that isn't a regular file named by a PID
//	more                   a line didn't fit the bound; later ones that fit still follow
//	end
//
// A candidate is a regular file named as ParseRegistry's entryName. The script
// counts every byte it prints, so the report never passes RegistryBound. It
// fails if head or base64 doesn't work in the forms it uses, or base64 ever
// fails; a failed read of one file leaves just that entry unjudged.
const registryScript = `exec 2>/dev/null
enc() { # at most $1 bytes of $2 in base64; 1 if the read failed, 2 if base64 did
	head -c "$1" -- "$2" | base64 -w0
	local s=("${PIPESTATUS[@]}")
	((s[1] == 0)) || exit 2
	return $((s[0] != 0))
}
t=$(printf abcd | enc 3 /dev/stdin) && [ "$t" = YWJj ] || exit 1
m=$(cat /etc/machine-id); ns=$(readlink /proc/self/ns/pid) || exit 1
d=unreadable p=$1 s=$1/.claude/sessions nl=$'\n'
if [ -L "$s" ]; then :
elif cd -- "$s" && ls -A . >/dev/null; then d=ok
elif ! [ -e "$s" ]; then
	for c in .claude sessions; do
		cd -- "$p" && names=$(ls -A .) || break
		case "$nl$names$nl" in *"$nl$c$nl"*) p=$p/$c ;; *) d=missing; break ;; esac
	done
fi
out="noclip-registry 1${nl}domain linux:$m:$ns${nl}dir"
[ $d = ok ] || { printf '%s %s\nend\n' "$out" $d; exit; }
fits() { ((${#out} + ${#1} + 10 <= 65536)); }
out+=" ok" rest= full=
for f in *.json; do
	[ "$f" = '*.json' ] && ! [ -e "$f" ] && ! [ -L "$f" ] && continue
	pid=${f%.json}
	case $pid in 0*|*[!0-9]*|????????*) rest+="${nl}odd"; continue ;; esac
	if ! [ -f "$f" ] || [ -L "$f" ]; then rest+="${nl}odd"
	elif ! [ -e /proc/$pid ]; then rest+="${nl}gone $f"
	else
		b=$(enc 4097 "$f"); r=$?
		((r < 2)) || exit 1
		case $b in *==) n=2 ;; *=) n=1 ;; *) n=0 ;; esac
		if ((r)); then rest+="${nl}unreadable $f"
		elif ((${#b} / 4 * 3 - n > 4096)); then rest+="${nl}big $f"
		else
			st=$(enc 1024 /proc/$pid/stat); r=$?
			((r < 2)) || exit 1
			((r == 0)) || st=
			e="${nl}entry $f $b $st"
			fits "$e" && out+=$e || full=1
		fi
	fi
done
IFS=$nl
for l in $rest; do fits "$nl$l" && out+="$nl$l" || full=1; done
[ -z "$full" ] || out+="${nl}more"
printf '%s\nend\n' "$out"`

// RegistryCommand runs the registry helper in a box whose home is home.
func RegistryCommand(home string) (client.Command, error) {
	if !path.IsAbs(home) || path.Clean(home) != home {
		return client.Command{}, ErrStart
	}
	return client.Command{Args: []string{"/bin/bash", "-c", registryScript, "noclip-registry", home},
		Env: []string{"PATH=" + boxPath, "LC_ALL=C"}, Dir: "/"}, nil
}

// Registry is what a report says: the sessions live processes in the
// helper's PID domain hold, each once, and whether every entry was judged.
// Skipped says why it is incomplete.
type Registry struct {
	Holders  []string
	Complete bool
	Skipped  []string
}

// ErrRegistry reports a helper's report that can't be read: the helper
// failed, or its output is cut, oversized or not in its form.
var ErrRegistry = errors.New("claude: unusable registry report")

var (
	// The CLI's pidDomain: /etc/machine-id, empty if it can't be read, and
	// the PID namespace's link.
	pidDomain = regexp.MustCompile(`^linux:([0-9a-f]{32})?:pid:\[[0-9]+\]$`)
	entryName = regexp.MustCompile(`^([1-9][0-9]{0,6})\.json$`)
)

// canonical reports whether s is an unsigned 64-bit decimal in its one
// spelling, so two start times are the same number only if equal.
func canonical(s string) bool {
	v, err := strconv.ParseUint(s, 10, 64)
	return err == nil && strconv.FormatUint(v, 10) == s
}

// ParseRegistry reads a registry helper's whole report. An entry counts as a
// holder only in the helper's PID domain, with its process alive and its
// start time matching procStart, which the CLI writes as a string.
func ParseRegistry(out []byte) (Registry, error) {
	lines := strings.Split(string(out), "\n")
	n, r := len(lines), Registry{Complete: true}
	domain, ok := strings.CutPrefix(lines[1%n], "domain ")
	if len(out) > RegistryBound || n < 5 || lines[0] != "noclip-registry 1" || !ok || !pidDomain.MatchString(domain) ||
		lines[n-2] != "end" || lines[n-1] != "" || !slices.Contains([]string{"dir ok", "dir missing", "dir unreadable"}, lines[2]) {
		return Registry{}, ErrRegistry
	}
	skip := func(why string) { r.Complete, r.Skipped = false, append(r.Skipped, why) }
	if body := lines[3 : n-2]; lines[2] != "dir ok" && len(body) > 0 {
		return Registry{}, ErrRegistry
	} else if lines[2] == "dir unreadable" {
		skip("the sessions folder is unreadable")
	}
	for i, line := range lines[3 : n-2] {
		f := strings.Split(line, " ")
		m := entryName.FindStringSubmatch(f[min(1, len(f)-1)])
		entry, err := base64.StdEncoding.DecodeString(f[min(2, len(f)-1)])
		stat, err2 := base64.StdEncoding.DecodeString(f[len(f)-1])
		switch named := len(f) == 2 && m != nil; {
		case line == "odd":
			skip("an entry that isn't a regular file named by a PID")
		case line == "more" && i == n-6:
			skip("more entries than the bound")
		case named && f[0] == "unreadable", named && f[0] == "big":
			skip(f[1] + ": " + f[0])
		case named && f[0] == "gone":
		case len(f) != 4 || f[0] != "entry" || m == nil || err != nil || err2 != nil:
			return Registry{}, ErrRegistry
		default:
			if holder, why := judge(domain, m[1], entry, stat); why != "" {
				skip(f[1] + ": " + why)
			} else if holder != "" && !slices.Contains(r.Holders, holder) {
				r.Holders = append(r.Holders, holder)
			}
		}
	}
	return r, nil
}

// judge reads one entry whose /proc/PID existed: its session if a live
// process in domain holds it, or why it can't be judged. Another domain, a
// dead or zombie process or a PID reused by a process with another start time
// holds nothing.
func judge(domain, pid string, entry, stat []byte) (holder, why string) {
	var f fields
	text := func(key string) string { // the first problem wins
		switch raw, ok := f[key]; {
		case why != "":
		case !ok:
			why = "no " + key
		case kind(raw) != '"':
			why = key + " isn't a string"
		case f.str(key) == "":
			why = "empty " + key
		}
		return f.str(key)
	}
	// stat: PID (COMMAND) STATE, then fields 4 to 22, the start time.
	end := bytes.LastIndexByte(stat, ')')
	ticks := strings.Fields(string(stat[end+1:]))
	switch {
	case len(entry) > maxEntry:
		why = "oversized"
	case json.Unmarshal(entry, &f) != nil:
		why = "not a JSON object"
	case f["pid"] == nil:
		why = "no pid"
	case kind(f["pid"]) < '0' || kind(f["pid"]) > '9':
		why = "pid isn't a number"
	case string(f["pid"]) != pid:
		why = "its pid isn't its file name's"
	case !pidDomain.MatchString(text("pidDomain")):
		why = cmp.Or(why, "pidDomain isn't a domain")
	case f.str("pidDomain") != domain:
	case end < 0 || len(ticks) < 20 || !bytes.HasPrefix(stat, []byte(pid+" (")) || !canonical(ticks[19]) ||
		len(ticks[0]) != 1 || !strings.Contains("RSDZTtWXxKPI", ticks[0]):
		why = "its process can't be read"
	case ticks[0] == "Z" || ticks[0] == "X" || ticks[0] == "x": // x: dead, on Linux 2.6.33 to 3.13
	case !canonical(text("procStart")):
		why = cmp.Or(why, "procStart isn't a canonical number")
	case f.str("procStart") != ticks[19]:
	default:
		if holder = text("sessionId"); why == "" && !validUUID(holder) {
			why = "sessionId isn't a UUID"
		}
	}
	if why != "" {
		holder = ""
	}
	return holder, why
}
