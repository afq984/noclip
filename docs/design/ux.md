# Phone UX design

This design builds on [the working decisions](../working-decisions.md) and the owner's
[confirmed decisions](../decisions.md), which take precedence.
*(Collie)* marks ideas from Collie (MIT). The app also credits Collie’s Markdown parser (§7.1).
Wireframes use 40 columns and example names such as `api-refactor`, `devbox`, and `sandbox-2`.

## 1. Principles

1. **What needs you comes first.** Every screen answers "does anything need me?" first; a push lands
   on the thing that needs you.
2. **The transcript is the main view, the screen the fallback.** Read in the transcript, approve
   with buttons. The terminal screen is for dialogs we can't parse and for key-pad work.
3. **Every input is aimed** (§2.3). The hub delivers an input only while its aim still holds, and
   otherwise refuses it out loud. Nothing is retargeted silently; typed text is never lost.
4. **Nothing moves under a thumb** *(collie)*. A state change repaints; it does not re-lay-out what
   the user is aiming at. Content that must move eases, and is inert while it moves.
5. **Status is a shape plus a word**; colour comes third *(collie)*.
6. **Honest freshness.** Old data says how old it is; a frozen status mark never animates.
7. **Thin client.** The server sends styled runs, diff hunks, parsed dialogs and display-ready
   records; the client lays them out. Agent text only ever becomes text nodes.
8. **Bytes cost.** Nothing streams to a view nobody is looking at.

## 2. What the UI shows

### 2.1 Nouns

| Noun | Identity | Shown as |
|---|---|---|
| Machine | herdr profile id, or `local` | its label (`devbox`, `Local`) |
| Agent | machine + terminal id | pane label, else session title, else folder basename |
| Conversation | machine + kind + session id | agent name plus first prompt |
| Sighting | hub record of a conversation seen live | a History row; outlives the pane |
| Send | client request id + aim | a pending message, key press or answer |

### 2.2 Status (union of herdr and herdr-core) and freshness

| Source state | Mark | Word | In *Needs you* |
|---|---|---|---|
| `blocked`, kind `permission` | ▲ filled triangle | Needs approval | yes |
| `blocked`, kind `question` | ▲ | Has a question | yes |
| `blocked`, kind `auth` | ▲ | Needs sign-in | yes |
| `blocked`, no kind (herdr TUI) | ▲ | Needs you | yes |
| `error` (herdr-core) | ✕ heavy cross | Error | yes, after blocked |
| `done` | ● filled disc | Done | no |
| `working` | ◐ half disc, turns slowly | Working | no |
| `idle` | ○ ring | Idle | no |
| `unknown` | ◌ dashed ring | Unknown | no |
| *(hub)* pane gone | – dash | Ended | no |

- **Ends** of a box's or host agent have marks of their own: "Couldn't start" the ✕, "Stopped" the
  dash, and "Cut off" (§4.7) the dashed ring, with its word orange while it's in *Needs you*.
- **Unseen** ■ follows the name when an agent settled (`done` or `idle`) after this device last
  opened it *(collie)*. herdr 0.9 may report a finished agent as `idle`, so unseen comes from the
  hub's settle time against the device's read marker, never from a literal `done`.
- **A box's or host agent** gets no `done` and no settle time from the hub. Its row reads Done ● while
  it's idle, with no `background.agents`, and has a result (`completionSeq`) this device hasn't had
  on screen, and Idle from then on. What a device's first list from the hub holds counts as seen,
  and again after its data is cleared.
- **Work in the background** (`background`, box and host agents). While `agents` run, the row reads
  Working, idle or not, and line 2 says "2 subagents". `commands` leave it Idle or Done, and line 2
  then says "1 command running". A row with nothing for line 2 is one line at a desk, except in a
  narrow list, where the state word leads it; on a phone its line 2 is the folder ("Home" for the home
  itself), so that every row has two lines and the names are evenly apart.
  The conversation's header adds the counts to the state's word: "Working · 2 subagents",
  "Idle · 1 command running", "Working · 2 subagents · 1 command". With subagents only, the button
  is Send: no turn is open. A list that empties is shown a second longer, since a turn often starts
  just after (api.md §2.9).
- herdr-core's `msg` becomes the row's second line and `progress` (0–100) a hairline bar; `title`
  is unused. One component draws every mark; under reduced motion nothing turns.
- **Freshness.** Every live value carries `asOf`. Live: no age shown. Stale (socket down, or
  machine unreachable > 30 s): rows say "as of 14:02", marks freeze, the word goes muted. From cache
  and older than 1 h: "last known 14:02".

### 2.3 Aims: what each input is tied to

`working-decisions.md` ties each input to "the screen revision or hash it was aimed at". A strict
whole-screen hash would refuse nearly every message typed while an agent works, because spinners and
timers change the screen every second. Each kind of input has its own narrower aim (working-decisions.md, UX decision 1). Every input also
carries a client request id: retrying the *same* request returns its stored outcome, never a second
send.

| Input | Aim | Hub refuses when |
|---|---|---|
| Ask button (§6) | dialog id + dialog hash, pointer row excluded (the button sends an absolute choice) | dialog changed or gone, or id already used |
| Key-pad key (not Esc/^C) while a dialog is up | dialog id + *exact* hash, pointer included (Enter commits whatever is highlighted) | anything in the dialog changed, the highlight too |
| Other key-pad keys; raw terminal text; any text while status is `unknown` | screen revision + *stable* hash (volatile rows masked) | stable hash changed |
| Composer text | conversation + last user turn seen + dialog seen ("none" or "after dialog X") | session changed or ended; a prompt was added from elsewhere; a dialog the user hadn't seen is open (any `blocked`, parsed or not) |
| Esc, Ctrl-C | conversation only | session changed or ended |

Esc and Ctrl-C keep a loose aim because they only stop or cancel, never approve: if a dialog opened
in between, Esc cancels it, the safe direction. Text sent while the agent is `working`, or behind a
dialog the user saw, is **queued by the hub** and delivered when the turn ends (`idle`/`done`),
re-checking the aim then *(collie)*. In this doc **held** always means the device's offline outbox
(§5.4) and **queued** the hub's wait for the turn to end.

## 3. Navigation

| Route | Screen | Parent |
|---|---|---|
| `/` | Agents | — |
| `/a/:machine/:terminal[?view=screen]` | Conversation, live agent | `/` |
| `/c/:machine/:kind/:session` | Conversation from History (may be ended); redirects to `/a/…` while live | `/history` |
| `/c/…/sub/:toolUseId` | Subagent transcript, nesting level 2+ | its conversation |
| `/history`, `/settings` | History, Settings | — |
| `/pair` | Pairing; replaces every route while unpaired | — |

**Back goes up one level** *(collie)*: the history stack is the parent column, and a push deep link
gets Agents inserted beneath it so Back never exits the app. The Agents header opens History
and Settings. Sheets such as Connection details and Jump to prompt have no route.

## 4. Screens

### 4.1 Agents

**Purpose:** every agent on every machine; the ones needing you one tap away.

**Content.** *Needs you* on top: blocked agents across machines, then errored ones, each longest
wait first. Then machine groups: Local, then herdr's order; a header may say "not connected since
14:02". A machine that isn't connected and has no agent listed has no header: it may be off on
purpose. One of another version keeps its header, "version doesn't match": that can be mended.
Order inside a group is stable (herdr pane order) and never follows status *(collie)*; an
agent in *Needs you* also keeps its slot in its group as a one-line ▲ row, so nothing in the group
moves when it leaves. Row line 1: mark, name, ■ if unseen, ✎ if this device holds a draft, "Word ·
age". Line 2: blocked → dialog title; error → status `msg`; working → `msg` or latest tool step;
done or idle → first line of last reply; unknown → "Status unknown". A reply and a plan are shown as their
words, without Markdown's signs (`web/lit/plain-line.ts`); a step is shown as it is.
In a list narrower than 320 px (the desktop sidebar, 256 or 288 px) line 1 is the mark, the name, its flags
and only the time ("7m", or "as of 10:00" when stale), so the name keeps the width; "Word ·" leads
line 2 instead, in the attention colour when the agent needs you. A one-line ▲ row keeps the word
for assistive technology only.

```
┌──────────────────────────────────────┐
│ Agents                          ⇄ ⚙  │
├──────────────────────────────────────┤
│ NEEDS YOU · 2                        │
│ ▲ api-refactor      devbox · 3m      │
│   Allow Bash: go test ./auth/...     │
│ ▲ docs-site         sandbox-2 · 12m  │
│   Asks: Which site generator?        │
├──────────────────────────────────────┤
│ LOCAL                                │
│ ◐ web-ui ✎             Working · 30s │
│   Edit src/components.ts             │
├──────────────────────────────────────┤
│ DEVBOX                               │
│ ▲ api-refactor         Needs approval│
│ ● migrate-db ■             Done · 2m │
│   Migration applied; 3 tests added.  │
│ ◐ search-index          Working · 6m │
│   cargo build --release      ▂▂▂▂▁▁▁ │
├──────────────────────────────────────┤
│ SANDBOX-2  not connected since 14:02 │
│ ○ fuzz           Idle · as of 14:02  │
└──────────────────────────────────────┘
```

| State | What shows |
|---|---|
| First load, no cache | three skeleton rows per known machine; no full-screen spinner |
| Loading with cache | cached list at once, stale-styled until the snapshot lands |
| Offline / reconnecting | strip "Offline · showing 14:02" (§8.3); all rows stale |
| One machine unreachable | only that group goes stale |
| Nothing needs you | the section and its heading are gone, under settle-then-move |
| Agent gone | row reads "– Ended 14:10" in place and leaves on the next visit to the list; History keeps it |
| No agents | "No agents running", and the New agent button where an agent can be started. With no host and no box at all: "To start one here, turn on host agents in noclip.toml, or make a box." "+ New box" comes last. No *Needs you*; on desktop the middle holds the button or nothing |
| Unpaired | Pairing screen |

**Interactions.** Tap a row: open the conversation; a blocked agent opens with its Ask card ready
(the dialog came with the list). Tap a machine header: fold it (saved per device). **Settle, then
move:** while a finger is down or the list scrolls, and for 1 s after, *Needs you* changes queue;
they then apply with a 200 ms ease and a moved row ignores taps for 300 ms. Group rows only repaint;
a new agent is appended to the end of its group.
No pull-to-refresh; Resync lives in the connection sheet.

**Laptop.** ≥ 900 px: the list is a 320 px left column with the conversation beside it.
Alt+↑/↓ moves between rows, Alt+N jumps to the next agent needing you.

### 4.2 Conversation

**Purpose:** read what the agent did and answer it, in two views of one agent: **Transcript**
(default) and **Screen**. Top to bottom: header (Back, name, status word; machine · kind · folder;
`[Transcript | Screen]` on desktop, Screen icon on phone), body, a dock holding the collapsible
Ask card (§6) or Screen key pad (§5.6), then the always-visible composer (§5).

**How full the context is**, where the harness reports it: ⋯ says
"Context 62% full · 124k of 200k" under the agent's name, and from 75% the header says "Context 82%
full" after the state and what runs beside it, in grey; a header too narrow for that beside the
widest state says "82% full" in every state, and a screen reader still gets "Context". 100% is where
the harness compacts by itself, if it says so. Not known, as right after a compaction, shows nothing. An open ⋯ keeps the
line it opened with, and only its words change.

```
┌──────────────────────────────────────┐
│ ‹ api-refactor           ◐ Working   │
│   devbox · claude · ~/src/api        │
│   [Transcript] Screen           ⇄    │
├──────────────────────────────────────┤
│ You · 14:02                          │
│ ▌Fix the flaky test in auth_test.go  │
│ Running it to see the failure.       │
│ › $ go test ./auth/...      ✕ exit 1 │
│ It times out on retry. Fixing that:  │
│ ✎ Edit auth.go              +4 −2 ⌄  │
│   - if err != nil {                  │
│   + if errors.Is(err, ErrTimeout) {  │
│   +     return retry(ctx)            │
│ ≡ 3 steps 2 commands, 1 read      ›  │
│ The test passes 20 runs in a row.    │
│ ◐ Working · 1m 12s · go test -count  │
│              [↓ Latest]              │
├──────────────────────────────────────┤
│ ┌──────────────────────────────────┐ │
│ │ Message api-refactor…            │ │
│ └──────────────────────────────────┘ │
│ [Message field…]             [↑]     │
└──────────────────────────────────────┘
```

**Screen view.** The server-rendered grid of styled runs. Fits the width if glyphs stay ≥ 8 px
tall, else opens at 1:1 scrolled sideways to the cursor. Footer: "rev 4182 · 2s", [−] [+] (grid
zoom; the system's page zoom is never blocked), [Fit], ⟳ (fetch now), [Keys]. Keys opens the pad in the dock only from this footer;
closing it keeps Screen open. Leaving Screen closes the pad. Screen replaces Transcript at every width.

```
┌──────────────────────────────────────┐
│ ‹ api-refactor     ▲ Needs approval  │
│   devbox · claude · ~/src/api        │
│   Transcript [Screen]           ⇄    │
├──────────────────────────────────────┤
│ ╭─ Bash command ──────────────────╮  │
│ │ rm -rf build/ && make           │  │
│ ╰─────────────────────────────────╯  │
│ Do you want to proceed?              │
│ ❯ 1. Yes                             │
│   2. Yes, and don't ask again for:   │
│   3. No, and tell Claude what to do  │
│ Esc to cancel · Tab to amend         │
│ rev 4182 · 2s  [−][+] [Fit] ⟳ [Keys]  │
├──────────────────────────────────────┤
│  Esc   Tab   ⇧Tab   ⌫    ^C          │
│  1    2    3          ↑              │
│  Enter              ←  ↓  →          │
├──────────────────────────────────────┤
│ [Type into the terminal…]      [↑]  │
└──────────────────────────────────────┘
```

| State | Transcript | Screen | Composer |
|---|---|---|---|
| Loading | cached turns at once; "Updating…" | last frame if cached, else "Fetching screen…" | usable; sends go to the outbox |
| Offline / reconnecting | readable, stale-styled | frozen, "as of 14:02" | Send reads **Hold**; an Ask tap is held (§5.4); Keys disabled in the Screen footer; Stop hidden |
| Working | live row with Stop (sends Esc; §7.3) | live, ≤ 1 frame/s | Send reads **Queue**: delivered when the turn ends |
| Blocked | Ask card in the dock (§6) | key pad aimed at the dialog | **Queue**: sent after the turn ends; Ask card collapsible; Queue hint |
| Blocked, not parsable | "Can't show this prompt as buttons. [Screen] [Esc] [Keys]" | key pad | as above |
| `auth` | "devbox needs you to sign in to Claude. This usually needs the machine itself. [Show screen]" | screen | as above |
| Error | inset notice with the status `msg` | screen | usable |
| Unknown status | hint "Status unknown, check the screen" | screen | Send reads **Type**: raw input aimed at the stable screen (§2.3); focusing the field opens Screen |
| Agent gone | header "– Ended 14:10"; transcript stays | "No screen, the pane closed." | replaced by "This agent ended. [Open in History]", plus [Copy] for an unsent draft |
| New session, same pane | "A new session started in this pane. [Open new] [Stay]" | — | old aim, so refused; the new session's composer offers [Move draft here] |

**Interactions.** Tap a tool row to expand it. ⋯ → *Jump to prompt* opens a sheet listing every
prompt sent here with time and tally ("5 bash · 3 edit", after claude-code-transcripts' index);
tap to load around it. A conversation loaded from its start with none says "No prompts yet.". View
switches are instant from the in-memory frame or cache, then refresh.

**Desktop.** From 900 px: an agent list of 256 px (288 from 1100 px) and the conversation. Screen replaces
Transcript in that pane; prose, Ask and composer share a centred 736 px column. Below 900 px,
show one pane with a 52 px header and an icon Screen toggle. A file is a whole screen on a phone; at
a desk it opens beside its conversation, for which the list makes way under 1400 px. What's beside
gets 860 px first, then the conversation grows from 420 to 832 px; below 1280 px it has 400. The
line between them drags (a finger takes it by a grip) and the arrow keys move it, the conversation
keeping 360 px and what's beside 480. The device keeps what was set, as a share of the room, and a
double press or Enter goes back to the default. An open file's text changes only by **Reload** in
its head: what was at the top stays there, and comments go where they would on opening it. History and
Settings are reached from the Agents header; no bottom tabs. Each is a whole screen on a phone. At a
desk it stands beside the list, in the conversation's place, and its button in the list is marked.
One takes the other's place, so they never stack. Its own button, the marked one, Escape and the
browser's Back all leave it for the screen it was opened over, with the draft, the reading place and
the focus as they were; opened by its address, it's left for the list. Escape closes what lies on top
first, then clears a search, and never reaches the agent. An agent chosen from the list takes the
place of Settings.

### 4.3 History

**Purpose:** find any conversation, live or ended, on any machine. Built from hub session
sightings, since herdr forgets closed panes. Hub-side search covers sighting metadata only (name,
label, folder, machine, kind). Each row's first prompt is fetched from its machine in batches and
cached on the device, never stored on the hub (working-decisions.md, UX decision 7). Filter chips: machine, Live, Ended,
kind. Rows are grouped by day of last activity, newest first: mark (– if ended), name, "machine ·
age", first prompt ("—" while its machine is unreachable), and for ended rows "kind · folder · N
prompts".

```
┌──────────────────────────────────────┐
│ History                          ⇄   │
│ ┌──────────────────────────────────┐ │
│ │ Search names and folders…        │ │
│ └──────────────────────────────────┘ │
│ (All machines ▾) (Live) (Ended)      │
├──────────────────────────────────────┤
│ TODAY                                │
│ ◐ api-refactor          devbox · now │
│   Fix the flaky test in auth_test…   │
│ – docs-site            sandbox-2 · 2h│
│   Build the landing page with Astro  │
│   claude · ~/src/site · 14 prompts   │
│ YESTERDAY                            │
│ – db-migrate            devbox · 1d  │
│   Split the users table              │
│   codex · ~/src/db · 41 prompts      │
└──────────────────────────────────────┘
```

**Layout.** The page starts at the top, as wide as a phone or as a conversation. A row is the Agents
list's row: the name, then folder and age, and "Live" where it is. A box or another computer is named
before the folder; this computer's conversations aren't, whether from a terminal or a host agent.
Where one of those needs a name, as in the header of an old conversation, it's "Terminal" or "Host".
A box or host agent's row opens the agent while it's listed. This
computer's conversations are read from their files while herdr isn't connected. Only rows that can't
be opened are muted, under one line: "‹machine› isn't connected, so these can't be opened now."
("the greyed ones" where others of its rows open), and for this computer's only "These can't be
opened now.", with "This conversation can't be opened now." on the page of one. An old conversation
is named as its row is, and has no Screen.

**States.** Loading: skeletons, or the last list cached in IndexedDB. Offline: cached list plus
"Search needs the hub". Empty: "No conversations yet. They appear once the hub has seen an agent.";
a search without a hit: "Nothing found for “…”". "Load older" at the end. An ended conversation opens read-only with "Ended 14:10" in place of the
composer; if its machine is unreachable (never a conversation that's read from this computer's files,
which is only read only): "devbox is unreachable · showing a saved copy" above the
composer's place, on one line that cuts the machine's name (with nothing saved, "devbox isn't
connected, so this can't be opened now." instead of the text); for a machine the hub's list doesn't have, "devbox isn't connected to this
hub" in the same places; if the file is gone: "The transcript no longer exists on devbox."

**Continue here.** Where the row says the conversation can go on (`continue`), the
composer's place has, above the field, "Goes on as a host agent: it can do anything you can, without
asking. Commands from the terminal don't come along.", and at the field "Continue here to send" with
**Continue here** beside it. What's typed stays and is never sent by itself. After the tap
("Continuing…") the same page becomes the agent's, with the draft; where another tap or device was
first, it opens that agent the same way. A refusal stands above the field, in place of the grey line: still open elsewhere
(`session_held`), a check that ran in part ("Continue anyway") or not at all, or the folder. With host
agents off: "To continue it here, turn on host agents in noclip.toml."

**Continue in a terminal…** In ⋯ of a host agent with a session, where the hub
reports how its harness goes on in a terminal (`terminal`), above "Stop agent…", whether it runs or not.
The sheet gives `cd FOLDER &&`, that command and the session's ID (for Claude Code `claude --resume ID`),
with Copy only once the agent has ended: two writers in one session lose messages. While it runs it has **Stop agent**,
with no second question, and the command appears in the same sheet. Where the end isn't known, no
command. Offline, the command of an ended agent stays, under "noclip isn't connected, so the agent may
be running again. With both open, messages get lost.": with noclip down, the terminal is the way on. A
folder name with control characters gets no command.

**Another program in the session.** A strip above the field and any
question card says where the session is open (grey), or that it went on in a terminal (amber), with
**Stop and resume**: one tap, unless the agent works or messages wait, when the Stop sheet comes first.
Nothing is sent after it went on until the agent has resumed; while it's only open, a message is sent and
waits. Answers go through. In the list an agent with its session open says so on its second line; one
that has to catch up is in Needs you. Every Stop sheet says that waiting messages won't be sent.

Where both went on, the agent's side counts: a Resume goes on with the side that ended last, so there is
no Stop and resume. While the terminal is still open, the strip says that the agent won't learn what's
written there, and every sheet that stops the agent says to close the terminal first. Once it's closed,
an amber strip says that the agent doesn't know what was said, with **Put it in the field** and ×.
The button writes the terminal's words after what's in the field, never sends them; too long for a
message, the user's own words come first and the end is left out with "…". The strip stays, on every
device, until × or until the words are sent; messages aren't held. Where the hub can't give the words:
"Tell it again if it matters.", with × alone.

**Interactions.** A live row opens `/a/…`, an ended one `/c/…`. Resume is out (§12). **Laptop:** a
table with name, machine, kind, folder, prompts and last activity.

### 4.4 Pairing

**Purpose:** give the device a credential; nothing else is reachable without one.

1. `noclip pair` prints the hub URL as a QR (no secret in it) and an 8-character code from
   `23456789ABCDEFGHJKMNPQRSTWXYZ` (no look-alikes) *(collie)*: valid 10 min, single use, dead after
   5 wrong tries.
2. On iOS Safari (not installed) the first screen is **Install first**: "On iPhone, notifications
   only work in the Home Screen app, and a pairing made here doesn't carry over to it. 1. Tap
   Share. 2. Choose 'Add to Home Screen'. 3. Open it from the Home Screen and pair there." [Pair in
   this browser anyway]. The home-screen app has its own storage.
3. Code and device name (pre-filled, e.g. "iPhone · Safari"). The code field upper-cases, inserts
   the dash, and turns autocorrect off.
4. "Paired." then **Turn on notifications**; the permission prompt only ever comes from that tap.
   Then Agents, or the deep link that led here.

```
┌──────────────────────────────────────┐
│ Pair this device                     │
│ Run  noclip pair  on the hub machine    │
│ and type the code it prints.         │
│ Code                                 │
│ ┌──────────────────────────────────┐ │
│ │ K7QF-3MZD                        │ │
│ └──────────────────────────────────┘ │
│ Device name                          │
│ ┌──────────────────────────────────┐ │
│ │ Sam's iPhone                     │ │
│ └──────────────────────────────────┘ │
│ [               Pair               ] │
│ That code is wrong or expired. Run   │
│ noclip pair again.                      │
└──────────────────────────────────────┘
```

Other errors: "Can't reach the hub. Check the URL and your network." · "Too many tries. Run hub
pair again." A revoked credential lands here with "This device was unpaired. Pair again to
continue." and keeps the deep link. Laptop: the same card, centred.

### 4.5 Settings

Display settings are per device in IndexedDB and work offline. Notification switches, snooze and
the device list are per device but **stored on the hub** (notification rules live in hub SQLite,
[working decisions](../working-decisions.md#data-model)): while loading they show their last known value,
disabled, and offline they stay disabled with "Needs the hub". Hub-wide settings (notification delays) live in the hub's TOML
and appear read-only as "Set on the hub".

```
┌──────────────────────────────────────┐
│ Settings                             │
├──────────────────────────────────────┤
│ NOTIFICATIONS             [Turn on]  │
│ Needs you                      [on]  │
│ Finished (turn over 1 min)     [on]  │
│ Show message text              [on]  │
│ Snooze             (Off)(1h)(4h)     │
│ DISPLAY                              │
│ Theme       (System)(Light)(Dark)    │
│ Thinking          (Hidden)(Folded)   │
│ Enter sends; Shift+Enter = newline   │
│ DATA  Cache 12.4/50 MB     [Clear]   │
│       2 drafts · 1 held message      │
│ MACHINES  Local ✓ devbox ✓ sandbox-2 │
│ DEVICES                              │
│ Sam's iPhone (this) · now            │
│ Work laptop · 2 days ago  [Revoke]   │
│ [Unpair this device]                 │
│ noclip 0.1.0 · Connection details       │
└──────────────────────────────────────┘
```

**Reload noclip** comes first in the row of actions at the end, with why it didn't reload under that
row: an installed app has no browser menu. It asks first where the Chat view holds something that a
reload would take. The icon beside "Agents" reloads too.

Where push is impossible the switch becomes a sentence: "Add to Home Screen to get notifications"
(iOS Safari) or "Blocked in the system settings for this app". **Unpair** confirms ("Unpair? This
deletes drafts, held messages and the cache on this device.") then tells the hub when there is a
connection, which drops the device and its push subscription (it waits 2 s at most, and says nothing
if it can't). It then clears IndexedDB, the push subscription and the credential, and closes the
notifications; a revoked device does the same. While another open page still holds the data, Pairing
says "Still deleting saved data. Close any other noclip tab or window." If deleting fails it says
"Couldn't delete saved data. Close noclip and open it again.", and if that deletion was already unfinished at the start, "If that doesn't help, clear
this site's data in your browser's settings." Pairing with a different hub deletes the previous
one's data and says what was unsent: "Deleted your drafts and 2 unsent messages for the old hub."
With drafts or unsent messages stored, the pairing screen says beforehand, unless the hub is the
same one: "Pairing with a different hub deletes your drafts and 2 unsent messages." After pairing
the same hub again, what was sent but not confirmed isn't sent again by itself. **Revoke** confirms
("Revoke Work laptop? It loses access until paired again."). Laptop: one column, ≤ 640 px.

### 4.6 Entry from a push notification

Every push carries a `url` naming the agent, the session and the turn it was about (e.g.
`/a/devbox/t7?s=<session>&turn=42`). A Needs-you push also carries a compact dialog copy (id, hash,
title, option labels, a cut subject). Web Push payloads are capped near 4 KB after encryption, so
the dialog copy gets at most 2 KB and is dropped when it doesn't fit; the card then waits for the
hub. On tap:

1. The service worker focuses an open window and navigates it, or opens one *(collie)*. The shell
   comes from cache, so it paints in about 300 ms even on a slow link.
2. The conversation renders from cache, and the Ask card renders at once from the push's copy with
   **inert** buttons and "Checking it's still waiting…", for at most 3 s.
3. The socket connects and the card resolves:

| Live state | What the user sees |
|---|---|
| Same dialog (id and hash match) | buttons come alive; caption "Waiting 4m" |
| Different dialog, same agent | the new card with "Changed since the notification"; inert 600 ms |
| Answered at the terminal or elsewhere | folds to "Already answered (from Work laptop, 14:05)" or "No longer waiting" |
| The pane now runs another session | "This pane has a new session." [Open the old conversation] (History) |
| Agent ended | "This agent ended at 14:10. [Open in History]" |
| Hub not reached within 3 s | "Can't confirm it's still waiting. [Retry]"; buttons take a tap and **hold** it (§5.4) |
| Unpaired | Pairing screen; the link is kept |

A Finished push opens scrolled to the start of the last reply, not the bottom. A summary push ("3
agents need you") opens Agents.

### 4.7 Boxes

**Purpose:** show which box each agent works in, without changing how the user finds what needs
them. Boxes are in the [decisions](../decisions.md) (Features → Boxes and Agents); what the hub
records and recovers is in [Boxes in the hub](box-hub.md). A preview with simulated boxes is at
`/?mock=1&scenario=boxes`.

**A box is not a machine.** A machine is a computer whose terminals the user watches, named by its
label. A box is a place on the hub's host where noclip runs agents, with its own files and
processes; one host holds many boxes. A box heading carries the box mark (▣ here, a cube in the
app) and the box's label; a machine heading is its bare label. A box agent's attention row and
conversation header name its box ("Box api"), never the host. Agents in different boxes may share a
name; the box tells them apart. Box agents have no terminal screen: their conversation always
shows the transcript, whatever the URL, a shortcut or history asks for, with no Screen toggle or
key pad, and their Ask card has no Screen or Esc button. A manager and the agent it manages share
a box, or are both outside boxes, and an agent without a running driver can't manage until it
resumes. A box agent's group row has only its state while *Needs you* also shows it: one line at a
desk, and on a phone the folder below it.

**Agents.** One *Needs you* section above every group, across boxes and machines (§4.1). Besides
questions and approvals it holds an agent whose last turn's outcome is unknown. Line 2 of each
attention row starts with the box. Then come the box groups in the hub's order, then the machine
groups. Order inside a box group is stable. A managed agent stays in its box, after the agents the
user watches directly, with "Managed by ‹manager›" on line 2, and never enters *Needs you*. A box's
stopped agents go into one line after the others, "Stopped · 7", closed until tapped, newest first.
Where no agent of a box or the host is left at work, as after the computer restarts, the line is
open, unless the user closed it then; it stays open while the page does.
One whose outcome is unknown stays out of it, and one that couldn't start until this device has had
it on screen: then it has been said. So does the open one while the
line is closed: it keeps its place, so that stopping it moves no row. Alt+↑/↓ pass over closed ones.
A box heading says why the box can't take work; a running box says nothing. A heading is orange only
when the box waits for the user: "Not installed", "Failed", "Needs a restart", "Not confirmed",
"Still running" and "Closed". The others are as quiet as "unreachable". The box's name gives way to
the heading's word, which is never cut. Under the heading there is a sentence only for what the word
and the button don't say: a check that failed, a setup that failed, an unconfirmed Start or Stop.
"No agents." is said of a running box the hub is in touch with. A phase the app doesn't know reads
"Unknown", and a reason it doesn't know adds nothing.

**Start and Stop.** A heading's ⋯ opens the box's sheet: its name, its state and one action; with
no action, or boxes off, there is no ⋯. Stop is only there, so the sheet is the confirmation; above
the button it says what would end, counting only agents that still run, one that waits for an answer
as unfinished: "3 agents running, 2 with unfinished work. It may be lost; files stay.", or "2 agents
with unfinished work. …" when all are, or "3 agents running. Files stay.", or "No agents running.
Files stay." Of a box that's just starting it says "Files stay.", and of one the hub is out of touch
with "Can't tell what's running. Unfinished work may be lost; files stay." A
box that waits for the user also has a quiet button under its heading: **Start** (stopped, failed, not installed),
**Stop…**, which opens the sheet with the reason (needs a restart, still running, closed, an
unconfirmed Stop), or **Check again**, which sends a start (an unconfirmed Start, a failed check).
Start never asks. After a press, Start turns into "Starting…" and Stop closes the sheet with the
heading at "Stopping…", until the hub's state takes over; its reply can come before its list does. A
refusal adds nothing, since the box's state says it, except `setup`: "Couldn't start: ‹the hub's
message›", or, where the hub has no words and sends its code as the message, "Couldn't start. The
hub's log says why." (for a Stop, "Couldn't stop"). Offline the buttons are disabled. Nothing is held
or sent again. A closed box that was stopped reads "Its processes have stopped." and offers no Stop
until the app is opened again. A sheet takes a press at once, but not the further taps of the run that opened it: each within 500 ms and 32 px (with a mouse 8 px) of the tap before, its backdrop included, is refused, however long the run. After a short pause, or elsewhere, a press counts at once. It closes on Escape, and closes when the box's state
changes. A Stop works while a Start waits.

**Bind-mounted folders** (tasks/box-folders-app.md). Where the hub offers them
(`boxes.bindMounts`), a box that lists its folders has in its sheet "Bind-mounted folders · 2" (or
"· None"), so it has a ⋯. The row opens them in the same sheet: a warning in black, one row a
folder with **Read-only** / **Read-write** and ×, **Add folder…**, "In the box they're under
/host." Every change counts at once, with no Save and no question; a refused one goes back and its
row says why, and after a lost answer the box's list says what came of it. A row says what waits
for the next start, what's mounted until the box stops (with **Keep**), what couldn't be mounted
and why (with "The next start tries again.", unless it has to be added again), and which folders
hold login keys. While anything waits: "Restart required." and **Restart box…**, a step in the same
sheet: "Restart box api?", what Stop says, "Agents stop too. A message resumes each one."
where agents may be running, **Cancel** and **Restart box**. That sends the Stop, and one Start once
the hub has confirmed it; after a refused or unanswered Stop, or another press on the box, no Start
follows, and no agent is resumed by the app. Where the box says why it waits, a Start might not
follow: "Restart required: stop the box and start it again." and **Stop box…**, which goes to the
box's actions, where Stop has its warning. **Add folder…** opens the host's folder picker in the
sheet, with Read-only ticked each time; × and Escape there go back with nothing lost. New box has
the same list below the harnesses: a picked folder is only checked, and is mounted with Create box;
a refusal makes no box and says why on that folder's row. Under a box's heading, grey and never in
*Needs you*, "Can't mount ~/d/noclip" (or "Can't mount 2 folders") opens them. On New agent the
box's line ends with what it has: "Bind-mounted folders: ~/d/noclip, read-only.", from two on
"3 bind-mounted folders, 1 read-write."
While any row waits for a restart, the running box may have other access than was chosen: the line
says only "Bind-mounted folders: restart required.", and the warning doesn't say that files can't be
changed.

**The host** starts by itself, so its heading has no ⋯ and no Start. Where that doesn't mend it, it
has a button under its heading: **Stop host…** (needs a restart, still running, closed, an
unconfirmed Stop), or **Check again** (an unconfirmed Start, a failed check while it's up). The
sheet reads "Host · ‹its state›", then "Ends 2 agents, 1 in the middle of work. Files stay.", or,
out of touch, "Ends every host agent. Unfinished work may be lost; files stay.", then "The host
starts again with the next agent or message." (closed: "It stays closed; the hub's log says why."),
and **Stop host**.

**Stop agent.** It ends one agent, a box's or the host's, and is only in the conversation: last in
the ⋯ sheet, below a line, in reach however many prompts are listed. The list has no such action.
The question is "Stop ‹name›?", then "Ends the agent and its unfinished work. The conversation stays,
and a message resumes it.", with "To end only the current turn, close this and press Stop." where a turn
is open. An idle agent's reads "Ends the agent. The conversation stays, and a message resumes it.", and
one that was never ready, or in which nothing was said yet, isn't told it can be resumed. Until it has ended, header and list
say "Stopping…" and the turn's Stop and Send are off. A refusal is said by the composer: it says
that nothing was stopped and why, until the user types, sends or leaves, the agent or its box
changes, or 30 s have passed. Back closes whatever lies over the screen it leaves.
One the user stopped in the middle of work, by this or by stopping its box or the host
(`driver.userStopped`), reads "Stopped" in grey and goes with the other stopped ones: its
conversation ends with "Stopped while it was working.". "Cut off" is for one that ended by
itself. A Resume of it that fails still says so. One stopped before it was ready reads "Stopped"
too, with "Stopped before it was ready." where a failed start says why.

**New box.** "+ New box" follows the last box, or ends the list where there are none; a hub without
`welcome.boxes` has no row. Its sheet asks for a name and offers only harnesses the hub can start
in a box, all ticked at first. With just one, the sheet names it in the login warning. Above
**Create box** it says, for the first box, "A box is a separate place on the hub's computer where
agents work." It names every login in the request, even on a retry of an older request. For Claude
Code alone it says "Your Claude Code login is copied in. Your agents on Host may get logged out."
Where the hub can't delete boxes it adds "A box can't be deleted yet." With boxes off it says only that, with the hub's reason.
The app saves the Create and its key before sending it. Until the hub answers, the sheet is locked,
and the app asks again with that key after
a reconnect, after a reload, or 2 s after a silence, so no second box is made. The sheet closes when
the box shows up in the list. On `ok` the app sends one `box.start`, unless the Create was saved by
an earlier run. A `setup` failure keeps what was typed and reads as a Start's does, "Couldn't start:
…"; `noLogin` adds "No Claude Code login to copy." under the box.

**Boxes off.** With recorded boxes, one quiet line after the last group reads "Boxes are off:" and
the hub's reason, and a box recorded as running reads "Not checked": "Boxes are off, so noclip
can't check it." A hub with no boxes says nothing of them in the list.

```
┌──────────────────────────────────────┐
│ Agents                         + ⟲ ⚙ │
├──────────────────────────────────────┤
│ NEEDS YOU · 2                        │
│ ◌ docs                  Cut off · 6m │
│   Box web · Last seen: Edit docs/ge… │
│ ▲ claude         Has a question · 3m │
│   Box api · Which site generator…    │
├──────────────────────────────────────┤
│ ▣ api                                │
│ ▲ claude         Has a question · 3m │
│ ◐ review                Working · 3m │
│   Managed by claude · Reading auth…  │
│ ▣ web                                │
│ ○ claude ✎                 Idle · 3m │
│ ◌ docs                  Cut off · 6m │
│ ▣ data                    Recovering │
│ ◐ etl          Working · as of 09:56 │
│ ▣ infra              Needs a restart │
│ ○ plan            Idle · as of 09:40 │
│ ▣ sandbox                  Starting… │
├──────────────────────────────────────┤
│ LOCAL                                │
│ ○ notes                    Idle · 2m │
└──────────────────────────────────────┘
```

| Box or agent state | Heading note | Rows | Composer |
|---|---|---|---|
| Starting | Starting… | none yet | — |
| Stopped | Stopped | unfinished turns read "Stopped" where the user stopped it, else "Cut off" | disabled: "Can't send yet: box sandbox · Stopped" |
| Running, recovering | Recovering | as of the last contact (§2.2), in the conversation too | disabled: "Can't send yet: box data · Recovering" |
| Running, needs a restart | Needs a restart | as of the last contact, under **Stop…**. The box keeps running, and stopping it can lose turns in progress: its sheet says so | disabled, as above |
| Cut off | — | ◌ "Cut off", in *Needs you*; only in its box's group, in grey, while the box is stopping, stopped or starting | open: Send resumes the agent |
| Lost track: noclip follows the agent no further, though it may still run (`driver.reason` of a live or initializing one) | — | "Lost track", in *Needs you* where the hub gives it an unknown outcome; line 2 "Stop it, then send a message", or "then try again" if it never became ready | disabled: "Can't send: stop the agent first" |

**Conversation.** Header line 2: status · Box ‹label› · harness · folder, with the box's state in
brackets while it can't take work. An agent whose driver ended without a turn result reads
"Cut off" in the header, the list and the screen reader's status alike. Its card says: "**Cut off
while it was working.** Some of the work may be done. Send a message to go on." The last sentence is left
out where the agent can't be resumed. The work may have finished before its report was lost, so the card
says no more of what was done. The last thing seen is in the transcript just above, and on the
list's second line.
A resume starts the harness on the same session and clears the card; it doesn't settle that
turn, which stays unknown. Nothing is replayed and no outcome is inferred.

A box conversation takes pictures and text files by paperclip, paste or drop. The drop area names
the box that gets the copies. A stopped box keeps the draft. On an older running box, pressing the
paperclip, pasting or dropping explains when to stop and start the box. A harness that cannot take
files has no paperclip, and a paste or drop names that harness. If copying fails, the message stays
with its files and offers Send again, Edit and Dismiss.

An agent noclip has lost track of has a card of its own in that place, never both: "**noclip lost
track of this agent.** It may still be working. What it does now may not show here, and it gets no
more messages. The conversation is kept: stop the agent, then send a message." **Stop agent…** opens the
sheet that ⋯ opens. Its open question leaves the page, as nothing can answer it. While it's being
stopped neither card shows.

```
┌──────────────────────────────────────┐
│ ‹ docs                               │
│   ◌ Cut off · Box web · claude · ~/… │
├──────────────────────────────────────┤
│ You · 09:54                          │
│ ▌Write a getting-started page.       │
│ Writing the page now.                │
│ › Edit docs/getting-started.md       │
├──────────────────────────────────────┤
│ Cut off while it was working. Some   │
│ of the work may be done. Send a      │
│ message to go on.                    │
├──────────────────────────────────────┤
│ [Message the agent…]             [↑] │
│ Send resumes the agent               │
└──────────────────────────────────────┘
```

**Switching.** As in §4.1: tap a row to open it. Back, the app's or the browser's, returns to the
list with focus on the row the agent was opened from, in *Needs you* or its group. If that row is
gone or folded away, or a reload forgot it, focus goes to the agent's other visible row, else the
group's heading. On desktop the list stays beside the conversation, and Alt+↑/↓ moves across
boxes. The selected row follows the same rule: exactly one row is selected, the one the agent was
opened from (a group row, even a one-line one, or its *Needs you* row). With no recorded origin
(a URL, a push, a reload) it is the *Needs you* row while it shows, else the group row; Alt+↑/↓
select the group row and Alt+N the *Needs you* row; a folded group hands it to the other row. Drafts belong to the conversation (§5.3), so a draft left in one box waits there while the
user answers a question in another, selecting an answer and then sending it.
With a mouse or trackpad, opening an agent by a tap on its row or by Alt+↑/↓ or Alt+N puts the
cursor in its field, so what's typed goes to it. Not on a phone, where the keyboard would cover the
conversation; nor with a card to answer, whose options their keys pick (§6.3), nor where focusing
the field opens Screen (unknown status).

**The preview** runs only when its own server opts in (`web/scripts/server.mjs
--preview`) and the URL asks for it. Asked for anywhere else, the page says "Open this preview on
its preview server" and starts nothing: no app, storage, push hand-off or transport. A banner
reads "Preview · simulated boxes" with **Reset**, which clears the preview's own device data, or
says why it couldn't, and reloads the preview's other tabs first so none can save older state.
The connection always reads "Simulated" beside the title (§8.3). The preview makes no hub connections, never opens the app's own storage or push
hand-off, and its reply delays say nothing about real latency.

### 4.8 Starting an agent

**+** in the list's header, or Alt+A, opens "New agent": an empty conversation that says where its
agent will start. At a desk its × leads back to the screen it was opened over. It's there where the hub can start an agent in the host or in a box. The places are
where most of the last 30 agents that the user started ran, at most five, most first, the last one's
always among them, so that one-off folders don't push out the everyday ones. Then comes one for each place with none
among them: Host's home, and in a box the folder its last agent ran in, or `~/work` where the user has
started none. The hub makes that folder as the agent starts. The first time none is ticked, unless the
user has started no agent yet and has just one box, which takes agents: then its folder is. Beside **Start** are the choice of harness, once there are two, the
last picked first, and the model button. A harness whose report has no `models` has no button there but
"Model as set in" and its name. One whose report has `asSet` shows the same until the place has its list;
then there is the button, which says those words until another model is picked, and they are the list's
first row, naming nothing. Each harness keeps its own pick. What's picked stays picked: where the place can't start it, Start is
off and the line above the message says why and what would work instead, so that no other harness
starts in its place. **Another folder…** opens a sheet (below).
Picking a listed place moves no row. A refusal of the picked harness goes before any other note.
Otherwise the line above the message says "Host. It can do anything you can, without asking." for Host.
Where the picked harness's report has `folderPrograms` it goes on: "Only use folders you trust: their files can
run commands and send your messages and login elsewhere." It is said of Claude Code, Codex and Antigravity. It asks nothing.
There is room for the longer note as long as such a harness can be picked.
For a box named work that takes agents the line says "Box work. It has its own files and can use the internet."
For a stopped box it says "Box work is stopped." with **Start box** beside it. Where the list offers
Start for another reason, the line says which: "Box work didn't start.", "Box work stopped by itself."
or "Box work isn't installed yet.", each with **Start box**. A keyboard press
returns the cursor to the message when the button disappears. A tap leaves the phone keyboard alone.
Other boxes that can't take agents show the same status as the place row, as in "Box work. Starting…".

**Another folder…** has the host and the boxes that take an agent. Where the hub lists the folders of
the one that's chosen, it shows one folder at a time; elsewhere, and for a box started before noclip
could list its folders, it has a field for a folder from its home. Where the choice of host and boxes
doesn't show which of them this is, a grey line under the title does: "Box api" or "Host".

- It opens on the folder that holds the ticked place, else home. **Used before** above it has at most five
  other folders that agents ran in there, last first; one press takes one. A box's **Bind-mounted
  folders** stand above that, and one press takes one too. After the user has gone anywhere, only the
  folder is shown.
- Rows are folders and links to folders; a link says where it leads, and inside it the path is the real
  one. A name in the path goes there. ✎ takes a typed or pasted path. **Show more** adds rows, and hidden
  folders show once asked for, until the sheet closes.
- **New folder**, a folder with a plus, is on Host only: it makes one and goes into it. A name is one
  level and replaces nothing.
- **Use ~/d** ticks the folder that's shown. It's on only while the hub's last answer about that folder,
  of this place, was its rows: anything asked about it, a refusal and a lost connection turn it off. It's
  off too for a path too long for a start, which is said.
- A refused folder keeps its path, so that one gets out again. A busy hub is asked once more after 2 s,
  and then there is **Try again**. Without a connection the rows stay, grey; once it's back the folder is
  read again. Where **Show more** follows a refusal or a lost connection, the rows are read from the first
  again. A new folder whose answer was
  lost isn't asked for again: the folder around it is read; one goes into the new one if its name is now
  among the rows, else the name stays in the field. A new folder refused for what the folder around it
  is (gone, not a folder, a box's, noclip's own, or closed to reading) reads that one again, which shows
  why.
- A box that stops meanwhile stays the one that's shown, and says so as in Files (§4.9).

The host is listed with the boxes, under a computer and the word "Host" where a box has its cube and
name: its heading, which has no actions, the agent's header, its rows in Needs you and the places.

**Start** (Enter at a desk, Ctrl+Enter or Cmd+Enter anywhere, as in the composer, §5.1) needs a place
and a message. It sends one `agent.start`
with the message inside (api.md §2.9), saved on the device first with its key, and asked again with
that key until the hub answers, so no second agent is made. The screen then becomes the agent's
conversation, and Back leads to the list. A phone that was paired again is a new device and doesn't
send what the old one saved: the text stays in the field, as one that may not have started.
From the press until the answer, the place, the harness and the model can't be changed. When the app
opens, the field and these pickers take nothing until what this device saved has been read, so that
nothing typed is written over.

The draft here is kept as one: its words, files, harness and place. With two tabs open, the last to
write it wins, so words never come back under another harness; a tab sees the other's after a
reload. Each tab's start keeps its own message and files under its own key until it has succeeded,
or the user has sent or discarded it. A success empties the draft only if it is the very one that
was sent, untouched since, and keeps a file that the draft still names. A refused start gives its
message back with the reason, into an empty draft or that untouched one; newer words stay, and the
message stays with its start.

**Files with the first message.** On New agent the paperclip, paste, drop and chips work as in a
conversation. Changing the place keeps the chips. Start stays off until the files can go.
The line above it gives the first reason that applies. The place or harness cannot take files,
a file failed or can't be sent; more files than a message takes;
offline; files but no words ("Add a few words: they give the agent its name."); the message is a
command of the harness's own ("Files can't go with a command. Remove them."); an upload still runs. The line stands between the note on Host and the chips. Its room is there as long
as the files are, so that no place moves as the reason changes; with a box ticked it takes the
note's room too.

"Edit" can put a message's files beside those already in the draft. Over the number the hub takes
with one message, Start or Send is off, a line says "Too many files · max 10 per message" (the hub's
number), and no file is added until enough are removed.

A start that was refused or not answered keeps the words and the files. After a start the files show
on the message. "Start again" on an agent that never got the message brings its files with its
words, and says how many stayed where the next start takes none. A form that already holds other
words or files gets none of it.

### 4.9 Files

**Files** in a host or box agent's ⋯ shows the agent's folder: over the whole screen on a phone, beside
the conversation at a desk, where a file opens. A link to a folder in a conversation opens that folder,
and so does the folder's name in the head of an open file, each in the host or box that it's a folder
of. Host's folders are browsed where the hub lists files, a box's where it lists boxes' folders.
Nothing is edited, renamed, deleted or uploaded here.

- The head has **×**, "Files" with "Host" or "Box api" in grey under it, **New folder** (Host only) and
  **↻**. The path and the rows are those of **Another folder…** (§4.8), without **Used before** and
  **Use**. Files follow the folders, each with its size and time. A link to nothing is a grey row with
  "broken link" there. An empty one says "Empty folder". A box's home is its own.
- The head of a box's open file says the box first.
- A box that can't be read says why where the rows would be: "Box api is stopped." with **Start box**,
  "Box api isn't ready yet. The folder opens when it is.", or what its heading says, as "**Box api.**
  Needs a restart". **↻**, ✎ and **Use** are off, and once it can be read the folder is read by itself,
  where it was. A box started before noclip could list its folders says to stop and start it once its
  agents are done. One that gives no usable answer says so, with **Try again**.
- A file opens in the file viewer, with **‹** for ×, and its comments go to that agent. What the viewer
  can't show has **Download**.
- At a desk, what the conversation opens keeps the folder. A file or a change goes on top, with **‹**
  back to the same folder and place; the next one replaces it, so **‹** is always one step. A link to a
  folder goes there, and **Back** returns to the one before, at its place.
- In the head of an open file a path that's too long loses its start, so that the folder's name stays.
- **Back** takes one step: from a file to its folder, at the same place in the list, then to the folder
  before. **×** closes all of it at once.
- **↻** reads the folder again, as does coming back to it from a file. Nothing changes by itself.

## 5. Composer

### 5.1 Layout, Send and keys

The field grows from 1 to 6 lines and then scrolls; 16 px text on touch so iOS doesn't zoom. Where
a phone's keyboard leaves little room it shows fewer, two at the least and one on a phone held
sideways, so that Send and Start stay in sight. New agent keeps the ticked place in sight too, except
on a phone held sideways, which has no room for it. With
`enterkeyhint="enter"` the soft keyboard's return inserts a newline and only [Send] sends. At a desk
(a mouse or trackpad) Enter sends and Shift+Enter makes a new line. Ctrl/⌘+Enter sends everywhere,
and an Enter that only finishes a composed character never does. The same holds for every agent, and
on New agent. At a desk, ↑ in the empty field brings back the last message the user sent in this
conversation, ↑ again the one before it, and ↓ leads back to the empty field. Once the words are
edited or the cursor moved, the arrows move the cursor. A message that failed isn't among them,
and a command brought back opens no command menu. The composer is a card: the field on top, and attach, a quiet state line and a round icon Send
below it (44 px on touch, 32 px with a mouse).
The arrow means Send and Queue (Queue still sends; the hub holds it), the tray Hold and the
terminal Type; the word is visually hidden and the title includes the key that sends. Every state except
Send has a quiet 12 px line in the composer card's bottom row, between attach and Send: "Sends when
the turn ends", "Sends after you answer the prompt", "Offline; sends when you reconnect", "Types
straight into the terminal".
An unknown session disables Send with “Can't send yet: waiting for the agent's session”.

| Situation | Label | Effect |
|---|---|---|
| connected, agent idle, done or error | Send | delivered now |
| connected, agent working (terminal agents) | Queue | the hub queues it until the turn ends |
| a dialog is open (terminal agents) | Queue | queued behind the dialog until the turn ends; hint "Sends after you answer the prompt" |
| connected, box agent busy or asking | Queue | goes in at the earliest point the harness allows without interrupting the turn, else noclip holds it (decisions, Messages). The hint says "Goes in at a safe point, without interrupting" (with a question open, see below), and the pending message shows which happened: "Waiting · goes in at a safe point" (noclip holds it) or "Taken by the agent". Where the harness takes messages only between turns (no `midTurn`), the hint says "Goes in after this turn", and the first message that waits "Waiting · goes in after this turn, or when you press Stop", the others "Waiting" |
| key pad open, no dialog | Type | raw input aimed at the stable screen |
| status unknown | Type | raw input into the terminal, aimed at the stable screen (§2.3) |
| offline | Hold | kept in this device's outbox (§5.4) |
| session not yet known | (disabled) | reason shown under the field |

A box or host agent's open questions are answered on the card that terminal agents have (§6.3),
without Screen, Esc, Keys or "Answer at the terminal", the oldest first. A card whose question was
cut to fit fills itself in; with questions left out, Send answers waits for the whole. What's picked
and typed is kept on the device while that question is open. Should the question go without having
used it (answered elsewhere, withdrawn, the agent ended or restarted), what's typed goes at once into
that agent's field: each question typed for, with its picks and the words, below what's there, after
an empty line. A pick alone doesn't go. Nothing is sent by itself. An answer isn't held for later:
offline the card says
"Offline. You can send this when you reconnect." and Send answers is off.

The field answers too. Written into an empty field, it replies to the whole card ("Answers the
question, instead of the options"). Text that was there when the question came is a message, which
waits ("Goes in once the question is answered").

What became of an answer is said where the card was: "You chose ‹label›", "You typed an answer",
"Can't tell if your answer counted.", "The question is gone, so your answer wasn't used.", "Already
answered from ‹device›" or "Already answered on another device.", "The agent ended, so your answer
wasn't used." and "The agent was restarted, so your answer wasn't used." A typed answer that wasn't
used goes back into the field, below what's there. An answer of which nothing was written opens the card
again, with "Your answer didn't reach the agent. Send it again." Still on its way after 30 seconds,
the card says "Not confirmed yet".

A plan's card has "Plan", its text formatted as an agent's is, and one button, **Approve plan**,
inert for the first 600 ms as answers are. A plan that the list cut can't be approved until the rest
has come ("Couldn't load the whole plan.", "Try again"); where even that is cut, it says "The rest is
too long to show." and can be approved. A plan whose text didn't come says so, and can be approved.
While a plan is open the empty field reads "Ask for changes…". Text
written into the field after the plan came goes back to the agent as what to change ("Asks for
changes to the plan") and never approves; text that was there before is a message ("Goes in once the
plan is answered"). The receipts are "You approved the plan" and "You asked for changes". While an
agent is in plan mode, its header says "Plan mode" after the status; only an approval ends that.
Something else that waits is shown to read only, with "Can't be answered here yet. Press Stop, then
write your answer." With text in the field, the line under it then says "Waits until you press
Stop", with a Stop beside it.

In the conversation a plan is a row of its own, not a tool's: "Plan", its first heading or line, and
in grey how it ended ("approved", "changes asked" or "not approved"), never red. Opened, it's the
whole plan, formatted. What the user asked to have changed stands below as their own message. There's
no row while the card has the plan. If the approved text isn't the one the card showed, the row says
in amber "The plan changed after you saw it. This is the version the agent got." and opens that one.
A terminal agent's row is the same, with what its user wrote in the tool's text shown below the plan
in grey.

At the end of such a conversation, where the agent didn't start: "Claude Code didn't start" (the
harness's name, as the hub gives it) and under it the harness's own last words, all of them, as
plain text; without any, "Claude Code didn't start and gave no reason." Then "Start again…", which
opens New agent with the same place, harness and model and the message this device sent. Where the
form there holds other words or files, or a start is under way, nothing in it changes, and a line
says "Your draft was kept. The failed agent's message is still in its conversation", where this
device has that message. The message stays as it was sent, without its own card and "Send again".
While a message of the user's own stands in a
conversation whose page hasn't come, neither "Loading conversation…" nor "No conversation yet." is
said, so that it doesn't move. A stopped agent's lost output
and its switch to another conversation are said there too, in grey, like "Interrupted".

A box or host that's stuck, so that nothing can be sent, has "Stop box…" or "Stop host…" in the
conversation too, beside the field's line, and it opens the same sheet as under its heading.

noclip's notice of an agent that this one started (api.md §2.9, `from.event`) is one quiet row, no
bubble and no box: "helper finished", "helper was interrupted", "helper hit an error",
"helper stopped", "helper stopped in the middle of its work", "helper didn't start", "Can't tell
whether helper started".
The row goes on with the first line of what that agent said, and all of it folds under the row,
closed at first: drawn like a subagent's report (§7.1). Its name opens it, while it's in the
list. Words that don't fit beside the name go under it, so that the name is cut only when it's
longer than a line. Rows that follow each other stand together.

Agent ended: the composer is replaced by the Ended dock (§4.2). The composer always remains
visible for a live agent, including with an Ask open. Limit 16 KB
("Too long to send from here, max 16 KB"). Text goes as typed, including slash commands.

**The "/" menu** (box agents that run). "/" as the first character of the field opens the commands
the hub lists for the agent, above the field: by name and other names, those that begin with what is
typed first, then those that contain it. A space, or no match, closes it, as do Escape and leaving
the field. With "/" alone, the user's own come first under "Your commands". Those that do nothing
without a terminal (`/fast`, `/focus`, `/color`, `/agents`, `/heapdump` and two of the harness's
internal ones) are left out, though typed they still go. It stays closed where what is typed would
answer an open question or plan, and where the hub lists nothing. Where the hub neither lists nor
reports any command of the harness's, none is one: what begins with "/" and a word goes as any
message, and the line beside Send says "noclip can't run Codex's commands yet. This goes as a
message." (with the harness's name).

**What can't run is said before Send**, and the line is never cut. Where it can only be meant as the command, Send is
off and the text stays:
- a command that only the harness's terminal has, alone: "Codex's /diff doesn't work in noclip."; `/clear` and `/new`:
  "Codex's /clear doesn't work in noclip yet. Start a new agent instead."
- words after one that takes none: "Codex's /compact takes no words. Remove them to compact."
- a skill that has gone: "Codex no longer has the skill /tidy."
With words, a terminal's command can be a sentence: it goes, and the line says "This goes as a message: Codex's /status
doesn't work in noclip." Any other "/word" goes without a remark. What the hub refuses all the same reads "Not sent:
Codex no longer has the skill /tidy." or "Not sent: Codex's /compact takes no words." New agent says the same of a first
message, with Start off.

**A command with a turn of its own** (Codex's `/compact` and `/review`) "goes in after this turn", and so does each message
while one waits or runs. After `/compact` the page has "Context compacted" in its place, or the command and why it failed.

"Your commands" are all that aren't the harness's: also a plugin's ("plugin:name") and an MCP
server's ("server:prompt (MCP)", which a message begins with in full, spaces and all). Where one
comes from is in its name, so a name too long for its row is cut in the middle and keeps both ends.

Its rows are equally high and their text stands where the field's does. It is at most five and three
quarter rows high, or half the screen, and a longer list is cut in the middle of a row, which says
that there are more. The row that Enter picks has a frame; the one under the mouse only a tint, and
on a phone none is marked. Where the hub names no harness, its commands are headed "Built in".

A pick puts "/name " into the field and sends nothing, and the line under the field says what may
follow; `/model` and `/effort` open the picker instead. At a desk Up and Down move the mark, Tab
picks, and Enter picks too, but sends a name that is already complete. The mark stays on its command
when a newer list arrives, and goes back to the first row with any change of what's typed. A key
never takes a row that has been scrolled out of sight: the first press brings it back. On a phone a
tap picks, the keyboard stays, and Enter is a new line.

A command of the harness's own takes only words: the draft's files and comments stay for the next
message. With one of the user's own they go along. No command answers a question.

**Quote.** While text of the conversation is selected (what's read in it, a waiting plan or question
included), **Quote** stands under the field and puts what Copy would give into it, `> ` before each
line: at the cursor, on lines of its own, after a quote the cursor is in, and the cursor goes to the
line under it. Trailing spaces and blank lines at either end go, several blank lines become one, and
one Undo takes the whole quote out. It's plain text of the message, any number of times, and has
nothing to do with comments on files. A subagent's page has no field and no Quote; text selected in
a file is for Comment. The message shows its quoted lines as quotes (§7.1).

**Presented changes** (only with `welcome.boxes.changes`). A change that a host agent presents has a card below
the step that did, and a row under the conversation's ⋯. It opens where a file would, one saved revision at a
time, never a newer one by itself, and its lines take comments as a file's do. A file named from the root is
only read. For this trial a comment stays on the revision it was made on: it doesn't yet follow its line as the
change evolves (decisions, Changes).

### 5.2 Local echo and the life of a send

On Send the text leaves the field and a **pending message** appears at the end of the transcript, in
the user style at full contrast with a dashed border, with a caption driven by the send log. When the agent's own record
arrives (matched on conversation plus normalised text within 5 min of delivery) it **replaces the
pending message in place**: a repaint, not a re-layout.

| State | Caption | Actions |
|---|---|---|
| held (offline) | ◷ Held · sends when back online · expires 14:32 | Cancel |
| sending | ◷ Sending… | — |
| queued (hub) | ◷ Queued · sends when the turn ends | Cancel |
| delivered | ✓ Sent 14:03 | — |
| in transcript | (caption removed) | — |
| delivered, absent after 2 min | ✓ Sent · not in the transcript yet | Show screen |
| refused | ⊘ Not sent: ‹reason› | §5.5 |
| expired | ⊘ Not sent: held over 30 min | Send now (fresh aim) · Edit · Discard |
| no reply | ? No reply from the hub | Retry: same request id, so the hub reports what happened or does it now |
| unconfirmed | ? Typed, but not confirmed on screen | Check screen · Send again: a new request, after "It may already be there. Send again?" |
| unknown, verification pending | ? No proof it went · Checking delivery | Check screen · Check delivery; Send again disabled |
| unknown, verification exhausted/failed | ? No proof it went · Delivery could not be checked | Check screen · explicit Check delivery; Send again disabled |
| unknown, verified not found | ? No matching prompt found; it may already be typed | Check screen · Send again with a fresh aim and confirmation |

A late Cancel reads "Too late to cancel, it's being sent" *(collie)*. Several sends queue in order,
each with its own aim.

### 5.3 Drafts

One per conversation (keyed by live agent id until the session id is known). Saved to IndexedDB
after a 300 ms pause in typing and on leaving; restored silently. A draft is cleared only when its
send is accepted (held counts: the outbox has it), by Discard, or by Unpair. Drafts never expire
and, like the outbox, are never evicted; 16 KB each; shown as ✎ on the agent row and counted in
Settings. A draft stays with its conversation: the Ended dock offers [Copy], and a new session in
the same pane offers [Move draft here]. Refused text is never lost: Edit appends it below whatever
is in the field, never over it; otherwise it stays in the send log until discarded. A send the hub
rejects outright (an error, not a refusal) goes back to the draft of the conversation it was
written in, below anything typed since, and says so in the composer's hint line ("Not sent
(bad_request). Your text is back in the box."; it wraps to a second line on a phone) until the next
edit, the next send or any change of conversation, and only while that composer is on screen: if the
composer goes while the note is up (the conversation ends), or was never there, the page's banner says it; if that conversation is
gone it stays in the send log, refused, with the page's banner. The two verification refusals are the exception: the message may already have been
delivered, so its text stays in the send log with Edit rather than returning on its
own.

With noclip open in two tabs, neither loses the other's (New agent's draft aside, §4.8): a write
changes only the drafts that tab changed, and text and comments written in one show in the other. A file added in one is added to
what is stored, and the other tab shows it after a reload. What one tab takes back or sends leaves
the other at once: a file removed or sent, and a message to a box's agent that was cancelled, edited
or sent again, which the other tab then doesn't send. The exception is a tab that never heard of it,
as one that was asleep can: it may attach a sent file again, or send a second copy with **Send
again**. A `/clear` takes the draft and its files to the new conversation, and with them what a tab
writes that hasn't heard of it yet, at the end. Where both edit the same field, the later edit wins.
Known limit: three lists of what waits are still one record each, so a second tab's write can lose
what another holds in them: messages held for a terminal's agent, held chat messages, and answers
held offline (5 min).

### 5.4 Held while offline

The outbox (IndexedDB) stores request id, conversation, aim, payload and `createdAt`. On reconnect
it sends held entries in order, one at a time; the hub re-checks every aim. Auto-send is safe
*because* of the aim: a held "yes" can't land on a dialog it wasn't aimed at, because dialog ids are
tied to the pending tool call (§6.1); and held text is refused if someone prompted from another
device meanwhile (§2.3). Text expires after 30 min, Ask answers after 5 min. The strip counts them:
"Offline · 2 messages held". **Key-pad keys are never held**: offline the key pad is disabled with
"Keys need a live connection", because a key only means something against a screen you can see.

### 5.5 "Screen changed, not sent": refusal and recovery

The hub names a reason; the client words it plainly, keeps the text and offers next steps. The
refused message stays where it is in the transcript with this card attached. There is no automatic
retry: every way back is a fresh tap with a fresh aim, made after seeing the new state.

| Reason | Wording | Buttons |
|---|---|---|
| a dialog opened | Not sent: a prompt is open on the agent. | **Review** (opens Ask card) · Queue (sends after the turn) · Edit |
| conversation moved on | Not sent: 2 new prompts came from Work laptop. | Review · Send anyway · Edit |
| session changed | Not sent: a new session started in this pane. | Send to the new session · Edit |
| agent ended | Not sent: the agent ended. | Copy · Discard |
| dialog changed (Ask) | Not sent: the prompt changed. Here is the new one. | (new card) |
| dialog gone (Ask) | Not sent: the prompt was already answered. | — |
| stable screen changed (key) | Not sent: the screen changed. Look again, then press it again. | (screen refreshes itself) |

```
│ You · not sent                       │
│ ▌run the migration again             │
│ ┌──────────────────────────────────┐ │
│ │ ⊘ Not sent: a prompt is open on  │ │
│ │   the agent.                     │ │
│ │ [Review]   [Queue]   [Edit]      │ │
│ └──────────────────────────────────┘ │
```

Input refusals: one latest, transient notice per agent. Stop feedback sits under the working row;
key-pad feedback sits above the pad; card Esc feedback sits beside its action. Each has Dismiss,
never says text is kept, and clears on a new input or any agent-status change. Completed key/interrupt
rows and these notices are not persisted. Pending interrupts share a guard across Stop and Esc.

### 5.6 Key pad

In Screen view, opened by Keys in the footer, a three-row pad above the composer, keys ≥ 44 px: `Esc Tab ⇧Tab ⌫ ^C` / `1 2 3 ↑` / `Enter ← ↓ →`.
Enter sits away from the arrows *(collie)*: a missed arrow can be undone, a missed Enter confirms a
prompt. Each key sends once, aimed per §2.3, and shows ✓ on the hub's ack; the ack carries the new
screen revision, which the next key aims at. Keys go out serially. A held arrow counts instead of
firing: from 350 ms, every 300 ms it sends one request with the count so far ("↓×3"), aimed at the
last acked revision, at most 20 in all; this survives a slow link. One ^C goes on a tap; a second
within 3 s must be armed ("Tap again: Ctrl-C ×2 may quit the agent"). Esc and ^C use the loose aim
(§2.3); Esc is one tap on the pad; from Transcript the working row’s Stop sends the same Esc. With the key pad open, the field's
placeholder becomes "Type into the terminal" and its text goes as raw input, aimed at the stable
screen hash. With a dialog open, the composer stays Queue; raw input is refused.

## 6. Dialog buttons ("Ask")

### 6.1 From a dialog to buttons

The coordinator parses the screen; the hub sends `dialog {id, hash, kind, title, subject, question,
options[], footerKeys[], asOf}` with `kind` ∈ `permission | question | plan | trust | unknown` and
options `{n, key, label, hint, role, isDefault, needsText}`. The hub mints `id` per episode, binds
it to the pending tool call when the transcript has one (Claude `tool_use` id, Codex call id) and
otherwise to the screen generation, and never reuses a spent or voided id. So two identical prompts
in a row get different ids even if the hub missed the first one closing. `hash` covers the dialog
region minus the pointer, so arrow presses at the laptop don't invalidate a button. The card sits in
the dock, between transcript and composer:

```
├──────────────────────────────────────┤
│ PERMISSION · Bash        waiting 3m  │
│ ┌──────────────────────────────────┐ │
│ │ rm -rf build/ && make            │ │
│ │ Clean and rebuild the project    │ │
│ └──────────────────────────────────┘ │
│ Do you want to proceed?              │
│ ┌──────────────────────────────────┐ │
│ │ 1  Yes                    default│ │
│ └──────────────────────────────────┘ │
│ ┌──────────────────────────────────┐ │
│ │ 2  Yes, don't ask again for      │ │
│ │    rm -rf build/*                │ │
│ └──────────────────────────────────┘ │
│ ┌──────────────────────────────────┐ │
│ │ 3  No, and tell Claude why…      │ │
│ └──────────────────────────────────┘ │
│ Show screen                     Esc  │
├──────────────────────────────────────┤
```

- The terminal's order and numbers are kept so phone and laptop agree; the TUI default is marked
  "Default" (what Enter does in the terminal; in the card Enter only chooses). A button sends the key its row prints (a digit, or a letter such
  as Codex's `(p)`); the hub never invents a digit for a row that prints none *(collie)*.
- All options look alike: no primary fill, and *No* is never red; red marks harm, not refusal
  *(collie)*.
- The subject (command, file and diff, or plan) sits above the question in monospace, capped at 30%
  of screen height with "Show all".
- Options are rows at least 44 px tall on touch (32 px with a mouse). The card is capped at 55 dvh
  and scrolls within itself; on a short screen only the card gives way, down to its actions and a
  row. While it scrolls, a 1.5 rem fade at each edge with more behind it is the cue (T3 Code's
  `scrollFade`), with no scroll bar; the fade stays off the chosen row. While anything is below, a small
  chevron also sits on the line over the actions, also when the chosen row has the fade off; it takes
  no room and no tap. If even the key pad and the composer can't fit, the dock itself scrolls, so every
  control stays reachable.
  On a phone Send is at least 88 px wide and "Answer at the terminal" wraps to make room; beside that
  button, a count of answers or the hint has its own line above them.
  **Choosing an answer never brings Send to a place where it wasn't:** the actions are always pinned
  to the card's bottom edge, Send keeps one size whatever is chosen, and a choice never scrolls the
  dock. So a second tap meant for an option can't confirm it.
  After a choice, and when the hint or the reason field appears, the card scrolls just enough that the
  chosen row (label, warning, reason field) is between the head and the actions. In a card too short
  for both, the head scrolls with the body; on a screen too short even then, the row shows from its
  label. The Esc link appears only when the footer says Esc cancels.

The sticky 44 px head row toggles the card to a 44 px amber bar (plus 8 px top gap).
It shows kind, ellipsized question and waiting age; sending/held/changed/refused show Sending…,
Held, Changed, Not sent instead. Changed and refused remain live alerts while collapsed.
Keep collapse state in a Map per dialog id. Navigation (including push entry) clears it and opens
expanded. A new dialog during an open conversation collapses for a non-empty draft or touch
composer focus; successors inherit the preceding state, including between updates. A changed hash
keeps it. Touch focus collapses immediately and blur never reopens. Selection and text survive.
Expanding locks answers and the Esc action for 600 ms. Typed text is cleared on every new dialog id.
All four arrows move and select, only from the radios of one pick-one question, with wrapping and
past an option that cannot be chosen; never from fields, boxes or actions. Esc from any option or
button collapses the card and focuses its head; in a text field (the typed answer or the deny reason)
it first focuses that field's option, and a held Esc takes one step. A number or letter selects only
where the row prints its keycap (the single question and approvals read from the screen, not exact
cards), while expanded and outside fields. Focus stays on the option just chosen, also when its row is
redrawn with a reason field.

### 6.2 Supported dialogs

| Dialog | Buttons | Keys the hub sends |
|---|---|---|
| Claude permission (Bash, Edit, Write, WebFetch, MCP) | all options | the digit |
| Claude plan approval | all except "Tell Claude what to change" | the digit |
| Claude trust folder | both | digit, or walk / read back / commit if unnumbered |
| Claude AskUserQuestion, single choice | all options + "Type an answer…" | digit, then Enter |
| Claude AskUserQuestion, several questions | one card per question ("Question 2 of 3"), then a Submit card | same, one step per Send |
| Codex exec / patch approval | all, including "don't ask again" | the digit |
| Codex request_user_input, single choice | all options | the digit |
| Multi-select, preview-select, Codex notes, unrecognised | **fallback** "Can't show this prompt as buttons. [Screen] [Esc] [Keys]" | key pad |

**"No, and tell Claude why…"** is two steps: the button sends **No**, then the composer switches
to feedback mode ("Tell Claude what to do instead") and the text goes as a normal prompt once the
dialog closes, so permission amend fields stay unsupported. **"Type an answer…"** is always a bordered 44 px field beside its radio and keycap,
with the option label as placeholder. Only typing, pasting or editing in it
(including cut, undo, drop and the first composing input), or its own radio, selects its option;
activating the radio chooses the retained text again. Focus, a click or tap in the field, a text
selection, a swipe and Tab never choose it. The last explicit choice wins: choosing another option
after typing selects that option and leaves the text in the field, unchosen, until typing again.
Deleting to empty keeps it checked, with Send disabled. Send always uses the checked option. It wraps to four lines, then
scrolls, but never stores line breaks (paste converts them to spaces). **Send answer** is one Ask action: the hub selects the row, checks the field has focus, types,
checks the text, presses Enter. Only Claude single-choice questions and wizard steps support it (working-decisions.md, UX decision 4).
The answer trims outer whitespace. Enter in the field sends only while the typed answer is checked
and has text; in an unchecked field it sends nothing and the field's line says "Select this answer
first" (with the typed answer checked and empty, "Enter an answer"), until the next choice or edit.
Outside composition Shift+Enter leaves the text and the choices unchanged and sends nothing, and Enter
while composing does nothing. A card of several questions applies all of this to each question's field
on its own: the prompt shows under the field where Enter was pressed (only one at a time), Escape
moves focus to that question's typed radio or box, and pasted line breaks become spaces, as on the
single card. In a "Choose any" question typing checks the typed box and leaves the other boxes;
unchecking it keeps the text, unsent. Enter in a checked field while another question is unanswered
sends nothing and shows no prompt. A modified Enter (Shift, Ctrl, Alt or Meta) never chooses and
never sends, on any control of the card (the deny reason keeps Shift+Enter for a new line). While an
input method composes, the text is its own; line breaks left in it become spaces once it commits.
On refusal the field keeps the text and offers Show screen.
Filled desk values are reached by arrows and cleared only after verifying the exact seen text;
multiselect, plan feedback, permission amend notes and Codex free-text fields use Screen.

### 6.3 Confirmation

Every option belongs to a single-select radio group. One tap selects; **Send** confirms every
choice, including permission widening (`approve_always`). Send is disabled until a choice is selected.
While expanded, an unmodified number or letter selects and focuses the option that prints it, outside
text fields. **Enter and Space on an option only choose or toggle it,** on every card, approvals included; a
second Enter never sends: on an option already chosen, with Send ready, it shows
"Press Send to answer" until the next choice, edit or send. The hint is drawn for a mouse pointer,
in the place of the count of answers; on touch it is only announced. What sends is activating Send, or a fresh plain Enter in the selected
answer's text field (the typed answer, or a deny reason) on a complete card. Enter on Show screen or
another control performs that control’s own action. A held key never both chooses and sends: a
repeating Enter does nothing; a Space release counts only on the control where the press began, in
the same card; a repeating Space, digit, letter, Backspace or Delete only writes, and only in the field where
the press began. A pointer acts the same way: a click or tap counts only if it began on the same control,
then usable, with the same card and answer (option, typed text, reason, picks). A change of the answer
or the card, the control disabled or moved, or a pointer cancel voids the press, also when it all comes
back before the release; so does a card that arrives under a resting finger. A click from the keyboard or
a script has no press and is not checked. An assistive technology's activation may arrive with one
(Chromium's accessibility action sends a mouse press and click on the control) and then passes as an
ordinary press does. A press that begins within 500 ms and 32 px (with a mouse, 8 px) of the last one, on something else, is
the second half of a double tap and is not counted: the keyboard, or a card that grew, has moved Send
under the finger. After a press on a text field or the bare page the wait is 1 s, so that a triple tap
does nothing either. A press that is not counted starts no new wait, so a button pressed again and
again gets through, and the key pad is one control, so its keys can be pressed in quick turn. A tap on bare page does not start such a pair unless it takes the focus from a text
field; a swipe or a turn of the wheel between two presses leaves them no pair. A change of viewport alone
refuses nothing. The same pointer rule holds for an agent's question card in the transcript. The double tap
rule alone also holds for what can't be undone outside the cards (Stop, the composer's Send, Cancel, Retry,
Send anyway, the key pad), so a deliberate press there counts the first time. A composing key's events are
the input method's. Navigation clears the selection. A changed dialog clears it and shows the prompt-changed
notice; no answer is sent automatically.

### 6.4 Sending, and when the screen changed

On Send the button spins and **every** button locks; the client posts `{dialogId, hash, option,
requestId}`. The hub writes the send log, then via the coordinator re-reads the screen, checks id
and hash, sends the digit (for unnumbered pointer lists: walk with arrows, read back that the
pointer is on the chosen row, then commit with Enter), and waits for the dialog to close or change.

| Outcome | What the user sees |
|---|---|
| answered | card folds (200 ms) into a transcript receipt "✓ You chose **Yes** · 14:03". Several sub-questions list the labels chosen, joined by ", "; a typed answer reads "You typed an answer", and typed text never appears in the receipt. "You" needs the hub's word that it took this client's answer (`sending`, or a delivered result): a cancelled, expired, refused, never-sent or merely accepted choice doesn't count, since the hub's record names no sender and a refusal can still follow an acceptance. "You" is this client's own record of sending the answer, never a device name. Another device's answer reads "Sam's iPhone chose **Yes**", or "Sam's iPhone answered" when the hub's label is the structured marker "your answers" |
| answered, then a new prompt | the receipt, then the next card slides in titled "Next prompt"; inert 600 ms |
| changed (pre-check failed, no key sent) | card redraws with the new dialog, outlined, "The prompt changed, nothing was pressed"; inert 600 ms so a thumb in flight can't hit a new option |
| gone | "Already answered at the terminal" (or "from ‹device›" if the send log knows); card folds |
| mismatch | "The highlight didn't reach your choice, so Enter wasn't sent." Card redraws from a fresh read |
| unknown | "Can't tell if your answer counted. Check the screen."; the card stays, and that line replaces "This prompt may already be answered." unless contact with the machine is lost. Every Ask tap gets a fresh request id; the dialog id stops a second answer |

Once the card is gone, a failed answer's line ("Not sent: …" or the unknown one) shows above the
message field only while nothing newer has gone to that agent and no later prompt has a receipt.

What is written on a card and not sent (the chosen options, a typed answer, a reason) is kept on
the device for that prompt alone, like a composer draft, and is never sent by itself. It comes back
after a reload, after a lost connection, and after a hub restart if the prompt keeps its ID. It
doesn't come back after a hub restart for a prompt that Claude's hook holds: the hook gives up, and
the card is then a screen card with another key. It is dropped once the prompt is answered or gone
or its agent is removed. While the list lacks the agent, as just after a hub restart, it is kept
until a day after the last edit (the day is the team's choice, not the owner's).

A dialog that closes with no send-log entry leaves the receipt "Answered at the terminal". Offline,
Send is accepted and **held**: the button reads "Held", the others lock, Cancel undoes it, and it
expires after 5 min (§5.4). During the deep-link "Checking…" (≤ 3 s) buttons take no taps.

## 7. Transcript rendering

The coordinator parses Claude Code and Codex into one record model; the client never sees JSONL.

### 7.1 Message types

| Record | Rendering |
|---|---|
| User prompt | a bubble on the right, no You label; as typed, with only text between single backticks on one line shown as code, which copies with its backticks, and lines that begin with `> ` drawn as quotes. One over about 14 lines is folded to 12 with "Show all" below them, and stays open once opened, also while it waits or after it failed, when what stands under the bubble stays in sight. Opening it keeps the text on screen where it is. Of one the hub cut, the head and end stand in the bubble and "Show all" asks for the rest too |
| Assistant text | Markdown renders through `web/lit/markdown.ts`, adapted from Collie under MIT. Lists keep their levels. Code wraps, tables scroll sideways. Code has Copy: "Copied" for 2 s once the browser confirms, else "Couldn’t copy" with the code selected. |
| Copy and time of an answer | under the text a finished turn's answer ends with, the time and then Copy, "14:02  Copy" ("3 Dec 14:02" from an earlier day; "Copy" alone where the record has no time). It copies all the agent's text that stands directly above it on screen: the answer, the turn's last run of text also when steps follow it, and in a folded turn the longer texts that then stand next to it. A turn that runs or waits for the user has none, and a message taken mid-turn starts no turn. Copy gives the Markdown as written. An answer that begins where the loaded messages do, with more before them, may be a part of one: its line has a button "Load the rest to copy" in place of Copy, which reads the next earlier messages at each press until the start is there |
| Copy of the user's message | a small button beside the bubble, in the free room on its left, which makes it no taller: always there on a phone, with a mouse on hover or keyboard focus. The words as typed, without the files and comments sent with them |
| Copy of a text the hub cut | all of it is read first, and never a part copied: "Copying…", then "Copied", or "Couldn’t copy". A browser that refuses the write only because the read took too long leaves "Copy", and the next press has the text at once |
| A finished turn | folds to what was said (below) |
| Tool step | one folded row (§7.2) |
| Thinking | folded "Thinking · 12s" with a greyed first line; redacted: "Thinking (hidden)"; setting Hidden drops it |
| Subagent (Claude `Task`/`Agent`) | card "Agent · Explore — Find the auth flow · 14 steps · 2m" (§7.3) |
| What a subagent reports, or a background command tells | one folded row: "Subagent reported" (finished, if it said nothing; failed; stopped) with what it was asked to do in grey, else its first line, or a command's line alone. Opened: all of it as Markdown, Show conversation, and Show original: the harness's note at its start is left out, and Markdown can hide something. Never inside "4 steps" |
| Todo / plan (TodoWrite, Codex `update_plan`) | checklist ○ pending, → in progress, ✓ done; only the latest open, older ones fold to "Plan updated" |
| Compaction | centred "Context compacted · 14:02"; summary folds behind it |
| Interrupt | "Interrupted by you" / "Interrupted" |
| Image | "Image · 240 KB · Tap to load" (§8.2 slow mode) |
| Hook output, system notes | muted line if < 160 chars, else folded behind "System" |
| Ask receipt (send log) | "✓ You chose "Yes" · 14:03" where the dialog was |
| Unknown record type | "Unsupported record (type x)": shown, never hidden; feeds the drift test |

Codex mapping: `exec_command` → Bash, `apply_patch` → Edit, reasoning summary → Thinking,
`update_plan` → Plan, MCP → generic tool.

**A finished turn folds.** Under the message that began it stands "Worked for 4m 12s · 14 steps · 1
failed ›", a step's row with a rule under it. Steps, thinking and remarks of up to 300 characters
with no heading, list, table or code block are out of sight. The answer, every longer text,
messages, notices about other agents, questions with their answers, plans, presented changes,
refused requests, "Context compacted", a remark that names a file which can be opened, and what
still runs stay. A press opens everything in its
place, and another closes it.

- Not folded: what would hide fewer than three rows (a group, a single step and a remark are one
  each), a turn that ended with an error, by Stop or cut off (as a whole, also the part before a
  message sent during it), and a turn without any text.
- A message sent during a turn starts a stretch with its own line.
- The time runs from the message to the last record, less the waits for an answer. Only the agents
  in a box or on the host have it: elsewhere, and where a time is missing, "Worked · 14 steps".
  Of a turn whose beginning isn't loaded, "Worked" alone.
- A turn that had ended when the conversation was opened is folded. One that ends while it's on
  screen stands as it did while it ran, with its Copy line at the end and no line above, so nothing
  moves as it ends; it folds when the user sends or the conversation is opened again. What was
  opened or closed by hand stays as it was left. Nothing folds by itself while someone reads.
- The reader's place is kept by a row in sight; the line stands for one that has folded. A jump to
  a hidden row opens its turn. Opening a conversation reads at most one earlier page to fill the
  screen.

### 7.2 Tool steps

One row each: a small picture of the kind of step, `Verb target … chip`, and at the end the arrow that
opens it, always drawn. The word says what the picture shows. A path is cut at its start (whole on
expand). Opened, the row has the whole path or command, and nothing below says it again: a file of a
change is named there only where the row doesn't name it or there are several. Below a change or a
to-do list, "ok" and a tool's own sentence that it took it aren't shown; any other reply is. A search's
query stands below as it ran where the row's title isn't the same to the space. A command too long to
be sent whole stays cut in its row, with all of it below:

| Tool | Row | Expanded |
|---|---|---|
| Bash, exec | `$ go test ./auth/...` · `exit 1` / `12 lines` | a description the row doesn't say, output head and tail 20 lines each around "⋯ 1,164 lines ⋯ Show all (48 KB)" |
| Read | `Read auth.go` · `212 lines` | head, loaded on demand |
| Edit, apply_patch | `Edit auth.go` · `+4 −2` | server hunks; lines wrap with ↪; ± in gutter and colour |
| Write | `Write new.go` · `+120` | first 40 lines, then more |
| Grep, Glob | `Grep "ErrTimeout"` · `7 matches` | matches |
| WebFetch, WebSearch | `Fetch example.com` | result text |
| other / MCP | `‹name›` + first argument | arguments as key: value, then result |

The end of a row says what the step did, told by what it carries and never by the harness. A change shows what it added
and took away over all its files, a new file only `+120`; a shut row that names one file of
several says "and 1 more" after it. A to-do list's row reads "To do" and the item in progress, with
`1 of 3 done` at its end, where the call carries the whole list. A reply of one line has no count.
The change counted and shown is the one the result says was made, where it says; else the one asked
for, without line numbers where it doesn't say where it goes. In a to-do list each item's state is a
mark, and the word shows for a dropped or blocked one, whose mark is a pending one's. An opened step
that ended with nothing to show says "No output.", also under what it was asked.

A failed step shows `✕ exit 1`, `failed` or `denied` in the error token and stays folded. One that the user's
Interrupt ended shows `stopped` like any other outcome, and doesn't count as failed.
Three or more consecutive steps fold into "5 steps 3 commands, 2 edits … 1 failed ›" *(collie)*. The
count of failures is grey, since failed tries are normal in an agent's work, and is never cut.
While the turn is live the group stays open showing the newest 6 under "N earlier steps", and it
stays open after it finishes so nothing jumps.

### 7.3 Subagents, long content, scrolling, working indicator

- **Subagents.** Level 1 nests inline: expanding the card shows its prompt, its steps (same
  grouping) and its report behind a 2 px indent rail. Level 2+ opens as a page
  (`/c/…/sub/:toolUseId`): a read-only transcript with no composer, the breadcrumb ("api-refactor ›
  Explore › general-purpose") and the parent's status mark in the header, so a phone never shows two
  rails. Records load on expand; a running subagent's folded card shows its latest step and ◐.
- **On demand.** First load is the last 3 turns (a prompt and what follows it) or 64 KB, whichever
  is smaller; "Load earlier" at the top keeps scroll position. The server trims tool output to
  head + tail (20 + 20 lines) and replies to 20 KB; the rest comes by byte range ("Show all 48 KB").
  Loaded records are cached by position, so reopening fetches only the delta; a shrunk file drops
  the cache ("Transcript was rewritten, reloading").
- **Scroll.** The view follows new content while within 48 px of the bottom; scrolling up stops
  following, and the keyboard opening doesn't count as a scroll. Scrolled up, a pill over the dock
  in the middle of the column, clear of the rows' results and arrows, reads "↓ Latest" or "↓ 3 new";
  tapping it jumps and resumes following. The "▲ ‹agent› asked you · Show" pill stands above it, each
  in its own place, and a wheel over either scrolls the text. Sending always jumps to the latest. A one-line pinned overlay at the top shows the prompt the visible turn
  answers; tap to jump to it *(collie)*. Scroll position is kept per conversation for the session.
- **Working.** While `working` the last row reads `◐ Working · 1m 12s · ‹activity›` (herdr-core
  `msg`, else the running step), plus `· 3/7` from a Todo list and a hairline bar from `progress`.
  The timer ticks on the client from `turnStartedAt` (no bytes). After 3 min with no new records:
  `◐ Working · no output for 3m`. Reduced motion: the mark is still, the timer still ticks.
  In the conversation of a box's or the host's agent the row reads only `◐ Working · 1m 12s`: its
  steps and words stand right above. The agent's row in the list keeps its line 2.

Stop sits at the right of the live working row, only while working and online. It sends Escape
with the loose conversation aim, without confirmation. Ignore taps for 600 ms after appearance.
While pending show Stopping… and aria-disabled. Reset on refusal or status change, or five seconds
after the hub ack if still working. Keys are never held offline.

For an agent in a box or on the host, Stop takes Send's place in the composer while the agent has an
open turn and the field is empty; typing brings Send back. It ignores presses for 600 ms after it
appears, so a double tap on Send can't interrupt. Each press posts one Interrupt, never posted
again (`api.md` §2.9). The hint line is empty beside Stop: how a message goes in is said from the
first letter, when the button is Send. It reads "Stopping…" until the turn ends; a refusal, or 30 s with
the turn still open, says so and offers Stop again.

**Send resumes.** To an ended agent in a box or on the host, while the hub offers to resume it and the
box takes work or is a stopped host, one writes as to any other; there is no Resume button. The line under
the field says "Send resumes the agent". The message leaves the field and stands in the conversation at
once: "Sending…", or "Held on this device" offline or while the box can't be asked yet; then "Goes in when
the agent is ready", with **Cancel** (the agent still starts). It's one request: the message asks the hub
to resume the agent and hold it for the new run (`api.md` §2.9), so a restart of the app or the hub loses
neither, and it never starts two runs. Messages sent meanwhile are held behind it, in order.

A refused resume sends nothing: the words and files stay in the message, with "Not sent: …" and why, and
**Send again**, **Edit** and **Dismiss**. After a check that ran in part it's "Not sent yet: …" with
**Send anyway**. Only a Send of the user's resumes: not another agent's message, not opening the page, not a
restart. "Stop and resume" resumes without a message, and its refusal stands above the field.

A hub from before this, under a newer app (an update under way, or a version gone back), is promised
nothing: the field holds what's written, under "Reload noclip to send to this agent", and a message
still to be posted says "Not sent: reload noclip first."

## 8. Low bandwidth


### 8.1 What is sent, and when

One multiplexed socket per client; compact JSON with permessage-deflate.

| Stream | When | Size |
|---|---|---|
| App shell | at install; afterwards a version check only (service worker serves it) | ≤ 300,000 B gzip, the gate's cap (`TestColdAppLoadBudget`, [api.md](api.md)); the self-hosted font files, already compressed, have their own cap of 762,423 B |
| Agents snapshot | on connect | ~150 B per agent |
| Agent deltas | status or `msg` change, ≤ 1/s per agent | ~60 B |
| Dialogs | with the snapshot for each blocked agent, and on change | ≤ 3 KB |
| Transcript | **open conversation**, plus the last turn of the top 3 *Needs you* agents (not in slow mode); deltas from cached positions | trimmed records |
| Screen | **only while the Screen view is visible**; row diffs, ≤ 1 frame/s | varies |
| Acks, refusals | always first in the queue | ~100 B |

On reconnect the client sends its cursors, snapshot version and held sends; the hub returns only
what changed. **Screen snapshots:** on change, coalesced, capped at 1 frame/s (1 per 3 s in slow
mode), as diffs of rows changed since the client's revision; superseded frames are dropped, never
queued. Hidden: nothing but the dialog payload. On request: opening the view, ⟳, and every key-pad
ack return a fresh frame. A "Paused" toggle stops live frames.

### 8.2 Making it feel fast

- Render from cache first, then reconcile; skeletons only with no cache at all. Local echo (§5.2);
  view switches from the last in-memory frame.
- Prefetch what a tap will want: dialogs of blocked agents ride with the list; the last turn of the
  top 3 *Needs you* agents loads once the list settles. Push payloads carry the dialog (§4.6).
- Reconnect on `visibilitychange` at once; the mark shows ↻ only after a 1 s grace.
- The shell's one web font is Inter, self-hosted and cached by the service worker with the shell.
  A one-time download such as the shell and its fonts matters less than the live traffic above
  (owner), so the fonts have their own budget beside the shell's. No images in
  the shell; relative times computed on the client.
- **Slow mode** turns on when median RTT > 800 ms or throughput < 50 KB/s (forceable in the
  connection sheet): images not auto-loaded, screen ≤ 1 frame/3 s, first transcript load 1 turn,
  prefetch off.

### 8.3 Connection health indicator

| Mark | Word | Meaning |
|---|---|---|
| none | none | live; median RTT < 800 ms |
| grey dot | Slow | RTT > 800 ms, or slow mode on |
| grey ring | Reconnecting | socket closed, or 2 heartbeats missed (20 s heartbeat); shown after a 1 s grace |
| red square | Offline | browser offline, or 3 reconnects failed |

Its glyphs never reuse a status mark. The word shows only while something is wrong. It stands beside
"Agents", or, in a list narrower than 320 px, in its place: the heading stays for screen readers, and
the word is announced as a status. It isn't amber, since nothing waits for the user there. A strip appears only for a standing condition and
sits under the header on a solid neutral ground, its text in full contrast; the conversation starts
below it, text never shows through
it, and the scroll position doesn't move when it comes or goes: "Reconnecting…" (after 5 s), "Offline ·
showing 14:02 · 2 messages held [Retry]", "Hub can't reach devbox since 14:02"; recovery shows "Back
online" for 1.5 s. Tapping the word, or "Connection details" in Settings, opens the connection sheet: RTT (median, p90), bytes this
session, slow mode (auto / on / off), per-machine reachability, held sends with Cancel, ⟳ Resync. An
auth failure is not a connection state; it goes to Pairing.

## 9. Notifications

The hub decides; the client never suppresses, because iOS requires every push to show a
notification.

| Event | Default | Fires when |
|---|---|---|
| Needs you (`blocked`, any kind) | on | still blocked after 20 s (a block resolved within 20 s never pushes) |
| Error | on | still `error` after 20 s |
| Finished | on | a turn ≥ 1 min settled and no new turn began within 20 s |
| Reminder | on | still blocked 15 min after the first push; once per episode |
| Machine not connected | off | > 5 min |

No push for an agent whose conversation is visible **and in use** (a tap, scroll or keystroke in the
last 2 min) on some device; clients report this over the socket, so a laptop tab left open on a desk
stops counting. Reminders ignore presence. Snooze (1 h / 4 h) holds everything, then sends one
summary.

**Wording.** Name = pane label, else session title, else folder basename. The body ends with the
machine, is cut to 120 chars.

| Event | Title | Body |
|---|---|---|
| permission | api-refactor needs approval | Bash: rm -rf build/ && make · devbox |
| question | docs-site has a question | Which static site generator should I use? · sandbox-2 |
| a box agent's plan | docs-site has a plan | ‹the plan's first heading or line› · sandbox-2 |
| auth | api-refactor needs sign-in | Open the screen to continue · devbox |
| blocked, no kind | api-refactor needs you | ‹dialog title or last screen line› · devbox |
| turn failed, the agent still takes messages | fuzz hit an error | ‹status msg› · sandbox-2 |
| process ended in the middle of a turn | fuzz stopped with an error | ‹status msg› · sandbox-2 |
| finished | migrate-db finished (4m) | ‹first line of last reply› · devbox |
| summary | 3 agents need you | api-refactor, docs-site, fuzz |
| summary, not only questions | 3 agents have news | api-refactor, docs-site, fuzz |

With **Show message text** off the body is only machine and kind ("devbox · Claude Code") and the
push carries no dialog copy.

**Grouping and dedup.** Tag `agent:<machine>:<terminal>`, so a newer push for an agent replaces the
older (Finished replaces Needs you); three or more pushes within 10 s collapse into one `summary`,
and the service worker closes the per-agent notifications it covers.
Dedup key `(agent, session, episode)`, where episode is the blocked period for a block (working-decisions.md, API decision 3) and the turn for
Finished, stored in the hub's dedup table: one push per episode, plus one reminder. On every push
and whenever the app opens, the service worker closes notifications of agents that no longer need
you (the payload lists resolved agents). `setAppBadge` (iOS 16.4+, installed, notification
permission granted) shows the *Needs you* count. Deep links: §4.6.

## 10. Platform constraints

**iOS home-screen PWA.**
- Push: installed app only (iOS 16.4+), permission from a tap, every push visible (§4.4, §9).
- Storage: separate from Safari's (§4.4). Call `navigator.storage.persist()`; cap the cache at
  50 MB, oldest out; never evict the credential, the outbox or drafts.
- Keyboard and viewport: `viewport-fit=cover`; while a text field has the focus, size the app to
  `visualViewport.height` at its `offsetTop` and track its `resize`/`scroll`, so the composer and a
  card's actions ride the keyboard (`web/lit/keyboard.ts`); treat a > 150 px shrink as keyboard-open
  *(Collie)*. A file or a change does the same. A comment's card comes into view whole, with its
  buttons, also as its words grow; where there isn't room they scroll in the field, and the bar below
  and a note under the head go while the keyboard is up. Not `interactive-widget=resizes-content`: iOS has it since Safari 27.3, where the page
  slides and jumps on focus ([WebKit 332686](https://bugs.webkit.org/show_bug.cgi?id=332686), open
  on 2026-12-23). Planned, not built: hide the Latest pill while the keyboard is open. Never
  `user-scalable=no`.
- Safe areas: `env(safe-area-inset-*)` on the header, composer, and sides in landscape.
- Standalone (`display-mode: standalone` or `navigator.standalone`): no browser back button, so Back
  is always on screen; `overscroll-behavior: none`. On resume the socket is dead: reconnect at once
  and keep the cached UI usable.

**Accessibility, dark mode, large text.**
- Tap targets ≥ 44 px on touch; Ask options ≥ 44 px (typed row 52 px). Status is shape + word; text contrast
  ≥ 4.5:1.
- Type follows the system (`font: -apple-system-body` at the root on iOS, `rem` throughout). At 200%
  text rows wrap rather than truncate the status word; the screen view keeps its grid and offers
  [−] [+] (§4.2).
- Transcript is a `role="log"` list; tool rows are disclosure buttons with `aria-expanded`; the Ask
  card is a group named by its question and is the accessible way to answer. One polite live region
  (sent, open agent's status) and one assertive (refusals, new dialog), mounted from the start; an
  element gets a role or `aria-live`, never both *(collie)*.
- Reduced motion: nothing turns, glides, rises or fades; folds are instant.
- Dark mode follows the system unless overridden; every colour is a token with light and dark
  values. Terminal colours arrive as palette indices or RGB; the client maps default fg/bg and the
  16 ANSI colours to tokens and passes 256-colour and RGB through.
- English only; all strings in one module.

## 11. Components

Inputs are plain data passed through Lit properties. Outputs are bubbling, composed
`CustomEvent`s. Shared state lives in signal stores with no framework imports;
components hold view state only. Agent text goes in via `textContent` or a text binding, never
`innerHTML`.

| Store | Owns |
|---|---|
| `conn` | socket, heartbeat, RTT, slow mode, health state, resubscribe on reconnect |
| `agents` | snapshot and deltas, machines, dialogs per agent, *Needs you* order and its settle queue |
| `transcripts` | records per conversation, positions, IndexedDB cache, load-earlier and byte-range fetches |
| `screens` | last frame per agent (memory), diffs, subscribe-while-visible |
| `sendlog` | outbox, request ids, aims, the §5.2 state machine, echo matching |
| `drafts` | per-conversation drafts, debounced saves, never evicted |
| `prefs` | display settings, read markers (unseen); mirrors the hub's notification settings and push subscription |

| Component | Inputs → events | Notes |
|---|---|---|
| `AppShell` | route | header, body, dock slot, tabs; visualViewport sizing; safe areas |
| `Router` | → `navigate` | route table with parents (§3); `up()` never pushes a parent |
| `StatusMark` | state, kind, frozen | the only place marks are drawn |
| `HealthMark`, `ConnectionStrip`, `ConnectionSheet` | conn | §8.3 |
| `Notice`, `Collapse`, `Sheet`, `Toast` | open, tone, text | `Collapse` (200 ms height + opacity) is the only way an in-flow box appears; `Toast` floats |
| `AgentList`, `MachineGroup`, `AgentRow` | agents → `open`, `toggle` | settle-then-move; rows inert 300 ms after moving |
| `ConversationHeader` | agent, view → `toggleView`, `openPrompts` | |
| `TranscriptView` | records, live → `loadEarlier`, `expand` | windowed by turn; follow-the-end; `LatestPill`, `PinnedPrompt` |
| `UserMessage`, `PendingMessage`, `RefusalCard` | record / send | §5.2, §5.5 |
| `AssistantText` (`MarkdownView`) | markdown AST | builds DOM from the AST |
| `ToolStep` → `BashStep`, `EditStep` (`DiffView`), `ReadStep`, `WriteStep`, `SearchStep`, `GenericStep` | step → `expand`, `fetchMore` | §7.2 |
| `StepGroup`, `ThinkingBlock`, `PlanList`, `SystemMarker`, `ImageStub` | records | |
| `SubagentCard`, `SubagentPage` | step → `expand`, `openPage` | §7.3; the page is a read-only `TranscriptView` plus breadcrumb |
| `WorkingRow` | status, turnStartedAt, activity, progress | client-side timer |
| `PromptsSheet` | prompts + tallies → `jump` | Jump to prompt |
| `ScreenView` | frame → `refresh`, `pause` | styled-run grid; Fit / 1:1 / − + |
| `AskCard` | dialog, state → `answer`, `showScreen`, `esc` | selection and Send, inert window, receipt, fallback |
| `Composer` | conversation, sendState → `send`, `toggleDock` | field, label slot, draft binding |
| `KeyPad` | aim → `key` | serial sends, hold-repeat, ^C×2 arming |
| `HistoryList`, `HistoryRow`, `FilterChips`, `SearchField` | sightings → `open`, `query` | |
| `PairScreen`, `InstallGuide`, `PushPermissionCard` | → `paired` | §4.4 |
| `SettingsScreen`, `DeviceList` | prefs, devices → `revoke`, `unpair` | |
| Service worker | — | shell cache; `push` (show, badge, close resolved); `notificationclick` (focus or open, navigate) |

## 12. Features outside the current scope

Files and Changes are in scope: an agent presents its changes for review (`docs/decisions.md`, Features).
The table was written for agents in herdr panes. What noclip does with the agents it runs itself is in §4.7, §4.8 and §5.

| Collie feature | Why it is out |
|---|---|
| Voice input (Whistle STT) | system dictation already works in a plain text field |
| Image editor | attaching pictures and text files covers the need (§4.7, §4.8) |
| Walky talky; durable agents and `/conversations` | separate products |
| Crews, packs, failover | our hub is multi-machine by design |
| Starting and resuming agents in herdr panes; worktrees | herdr starts and resumes its own agents; worktrees are under Not wanted in `docs/decisions.md` |
| herdr's panes, tabs and spaces (rename, close, pin) | herdr's job; mistakes there are destructive |
| Key-board editor, chords, presets, layout codes | one fixed key pad covers Claude Code and Codex |
| Harness bar (Compact, effort) | the "/" menu (§5.1), whose list the agent itself gives, and the model button |
| Output search, find-in-history | metadata search plus Jump to prompt is enough at first |
| Pinned panes, Activity / Cache sorting | *Needs you* is our only reordering |
| Cache countdown and cache-cold alerts; machine load charts | not about answering agents; noisy |
| Steer (send mid-turn) on terminal agents | queue-until-turn-ends is the safe default for the terminal path; box agents take a message as soon as the harness allows without interrupting (decisions, Messages) |
| "Really send?" for destructive commands | agents guard commands with permission prompts, which become our buttons |
| Multi-select / preview-select buttons, Codex notes typing | fragile and rare; fall back to screen and key pad |
| "Draft in terminal / Take over" | needs per-agent input-box parsing |
| Themes, theme editor, fonts, Zen, hand and wide modes | light and dark tokens only |
| Twelve UI languages | English first; strings kept in one module |
| Tour, hints, update ribbon, self-update | the operator updates the hub |
| tmux, zellij and other multiplexers | for terminal agents, herdr only ([working decisions](../working-decisions.md#topology)) |
| Idle lock, haptics | iOS has no web vibration; the OS lock is enough |

## 13. Decisions

See [UX decisions](../working-decisions.md#ux-decisions). With Show message text off, pushes carry no
dialog copy (§9).
