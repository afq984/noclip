# Phone UX design

This design builds on [the working decisions](../working-decisions.md) and the owner's
[confirmed decisions](../decisions.md), which take precedence.
*(Collie)* marks ideas from Collie (MIT). The app also credits Collie’s Markdown parser (§7.1).
Wireframes use 40 columns and example names such as `api-refactor`, `devbox`, and `sandbox-2`.

## 1. Principles

1. **What needs you comes first.** Every screen answers "does anything need me?" first; a push lands
   on the thing that needs you.
2. **The conversation is the main view.** Questions can be answered where they arise.
3. **Every input is aimed** (§2.3). The hub delivers an input only while its aim still holds, and
   otherwise refuses it out loud. Nothing is retargeted silently; typed text is never lost.
4. **Nothing moves under a thumb** *(collie)*. A state change repaints; it does not re-lay-out what
   the user is aiming at. Content that must move eases, and is inert while it moves.
5. **Status is a shape plus a word**; colour comes third *(collie)*.
6. **Honest freshness.** Old data says how old it is; a frozen status mark never animates.
7. **Thin client.** The server sends events, diff hunks, questions and display-ready
   records; the client lays them out. Agent text only ever becomes text nodes.
8. **Bytes cost.** Nothing streams to a view nobody is looking at.

## 2. What the UI shows

### 2.1 Names

Host and each box have their own agents. The app identifies an agent by place and agent ID.
A name can change. A conversation has its own key, which also identifies its pages in History.

### 2.2 Status and freshness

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
When the connection fails the last state stays visible with its age.

### 2.3 What each input addresses

A message names the agent and run the user saw. An interrupt also names the turn, and
an answer the open question. A retry uses the same saved request ID. See [api.md](api.md) §2.9.

## 3. Navigation

| Route | Screen | Parent |
|---|---|---|
| `/` | Agents | — |
| `/a/box:<id>/<agent>` | Agent conversation | Agents |
| `/c/<place>/<kind>/<session>` | Conversation from History | History |
| `/c/…/<agentId>` | Subagent transcript | Conversation |
| `/history`, `/settings` | History, Settings | — |
| `/pair` | Pairing; replaces every route while unpaired | — |

**Back goes up one level** *(collie)*: the history stack is the parent column, and a push deep link
gets Agents inserted beneath it so Back never exits the app. The Agents header opens History
and Settings. Sheets such as Connection details and Jump to prompt have no route.

## 4. Screens

### 4.1 Agents

*Needs you* comes first. Below it are the groups for Host and boxes.

Order inside a group is stable and never follows status. An
agent in *Needs you* also keeps its slot in its group as a one-line ▲ row, so nothing in the group
moves when it leaves. Row line 1: mark, name, ■ if unseen, ✎ if this device holds a draft, "Word ·
age". The second line can show a question, the latest step or the
first line of the last reply. A reply and a plan are shown as their
words, without Markdown's signs (`web/lit/plain-line.ts`); a step is shown as it is.
In a list narrower than 320 px (the desktop sidebar, 256 or 288 px) line 1 is the mark, the name, its flags
and only the time ("7m", or "as of 10:00" when stale), so the name keeps the width; "Word ·" leads
line 2 instead, in the attention colour when the agent needs you. A one-line ▲ row keeps the word
for assistive technology only.

**Interactions.** Tap a row to open its conversation. Tap a group heading to fold it.
**Settle, then
move:** while a finger is down or the list scrolls, and for 1 s after, *Needs you* changes queue;
they then apply with a 200 ms ease and a moved row ignores taps for 300 ms. Group rows only repaint;
a new agent is appended to the end of its group.
No pull-to-refresh; Resync lives in the connection sheet.

**Laptop.** ≥ 900 px: the list is a 320 px left column with the conversation beside it.
Alt+↑/↓ moves between rows, Alt+N jumps to the next agent needing you.

### 4.2 Conversation

On a phone, the back arrow counts the other agents in Needs you. The title stays in place when the count changes. On a subagent’s page the count includes its parent.

When a box stops, show how much of the conversation this device has. Date the copy from the last page of the newest messages or live update. Reading earlier messages does not change that date. If only the messages are dated, say how far the copy goes. Warn that later messages may be missing. With no copy, say so and point to Start box below.

Read what the agent did and reply in the same place. The current question appears above the field.

**How full the context is**, where the harness reports it: ⋯ says
"Context 62% full · 124k of 200k" under the agent's name, and from 75% the header says "Context 82%
full" after the state and what runs beside it, in grey; a header too narrow for that beside the
widest state says "82% full" in every state, and a screen reader still gets "Context". 100% is where
the harness compacts by itself, if it says so. Not known, as right after a compaction, shows nothing. An open ⋯ keeps the
line it opened with, and only its words change.

**Desktop.** From 900 px the list and conversation stand side by side.
The list is 256 px wide (288 from 1100 px). Prose, questions and composer share a centred column.
On a phone a file fills the screen. At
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

History lists local conversations from the harnesses' files and the conversations of Host and box
agents. Agents still in the list appear here only when filtering by name or folder. Removed agents
appear even without a conversation. A row from a stopped box says so with the box's name: "Box work (Stopped)".
The hub combines them as in [api.md](api.md) §2.3.

**Layout.** The page starts at the top, as wide as a phone or as a conversation. A row is the Agents
list's row: the name, then place, folder and age, and "Live" where it is. A folder too long for the
row loses its start, so that its own name stays. Every row begins with its place, a box by its name
and this computer as "Host", whether the conversation is from a terminal or a host agent: "Host ·
~/work · 2m". At desk width the program follows the place, as in a conversation's header: "Box work
(Stopped) · Codex · ~/shop · 1d". There are no icons or headings for days: the rows are in the order
of their times. The header of an old terminal conversation says "Terminal". A box or Host agent's
row opens the agent while listed. A conversation from a file opens read-only.

**States.** Loading: skeletons, or the last list cached in IndexedDB. Offline: cached list plus
"Search needs the hub". Empty: "No conversations yet. They appear once the hub has seen an agent.";
a search without a hit says "Nothing found for “…”". "Load older" is at the end.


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

Display settings are per device in IndexedDB and work offline. Notification rules and devices live
on the hub. While loading they show their last known values,
disabled, and offline they stay disabled with "Needs the hub". Hub-wide settings (notification delays) live in the hub's TOML
and appear read-only as "Set on the hub".

**Reload noclip** comes first in the row of actions at the end, with the reason for a failure under that
row. An installed app has no browser menu.
The icon beside "Agents" reloads too.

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

A notification opens the agent. The app checks its current status and asks the hub for any open question before accepting an answer.

A Finished push opens scrolled to the start of the last reply, not the bottom. A summary push ("3
agents need you") opens Agents.

### 4.7 Boxes

**Purpose:** show which box each agent works in, without changing how the user finds what needs
them. Boxes are in the [decisions](../decisions.md) (Features → Boxes and Agents); what the hub
records and recovers is in [Boxes in the hub](box-hub.md). A preview with simulated boxes is at
`/?mock=1&scenario=boxes`.

A box is a place on the hub’s host where noclip runs agents with their own files and
processes. One host can hold many boxes. The heading and conversation name the box.
The group keeps a row for each agent also shown in *Needs you*. That row is one line at a
desk, and on a phone the folder below it.

**Agents.** One *Needs you* section stands above the groups. It includes questions and agents whose last turn's outcome is unknown. Then come the groups in the hub's order. A box's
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

**Start and Stop.** A heading's ⋯ opens the box's sheet: its name, its state and its actions. With
no action, or boxes off, there is no ⋯. Stop is only there, so the sheet is the confirmation; above
the button it says what would end, counting only agents that still run, one that waits for an answer
as unfinished: "3 agents running, 2 with unfinished work. It may be lost; files stay.", or "2 agents
with unfinished work. …" when all are, or "3 agents running. Files stay.", or "No agents running.
Files stay." Of a box that's just starting it says "Files stay.", and of one the hub is out of touch
with "Can't tell what's running. Unfinished work may be lost; files stay." A
box that waits for the user also has a quiet button under its heading: **Start** (stopped, failed, not installed),
**Stop…**, which opens the sheet with the reason (needs a restart, still running, closed, an
unconfirmed Stop), or **Check again**, which sends a start (an unconfirmed Start, a failed check).
A running box with no warning offers **Restart box…** after the login row even if no folders
need a restart. It opens the same confirmation as Restart under Bind-mounted folders. Offline,
the confirmation says "Needs a live connection" and the action is disabled.
Start never asks. After a press, Start turns into "Starting…" and Stop closes the sheet with the
heading at "Stopping…", until the hub's state takes over; its reply can come before its list does. A
refusal adds nothing, since the box's state says it, except `setup`: "Couldn't start: ‹the hub's
message›", or, where the hub has no words and sends its code as the message, "Couldn't start. The
hub's log says why." (for a Stop, "Couldn't stop"). Offline the buttons are disabled. Nothing is held
or sent again. A closed box that was stopped reads "Its processes have stopped." and offers no Stop
until the app is opened again. A sheet takes a press at once, but not the further taps of the run that opened it: each within 500 ms and 32 px (with a mouse 8 px) of the tap before, its backdrop included, is refused, however long the run. After a short pause, or elsewhere, a press counts at once. It closes on Escape, and closes when the box's state
changes. A Stop works while a Start waits.

**Bind-mounted folders** (tasks/box-folders-app.md). Where the hub offers them (`boxes.bindMounts`),
a box that lists its folders has in its sheet "Bind-mounted folders · 2" (or "· None"), so it has a
⋯. The row opens them in the same sheet: a warning in black, one row a folder with **Read-only** /
**Read-write** and ×, **Add folder…**, "In the box they're under /host." Every change counts at
once, with no Save and no question; a refused one goes back and its row says why, and after a lost
answer the box's list says what came of it. A row says what waits for the next start, what's mounted
until the box stops (with **Keep**), what couldn't be mounted and why (with "The next start tries
again.", unless it has to be added again), and which folders hold login keys. While anything waits:
"Restart required." and **Restart box…**, a step in the same sheet: "Restart box api?", what Stop
says, "Agents stop too. A message resumes each one." where agents may be running, **Cancel** and
**Restart box**. That sends the Stop, and one Start once the hub has confirmed it; after a refused
or unanswered Stop, or another press on the box, no Start follows, and no agent is resumed by the
app. Where the box says why it waits, a Start might not follow: "Restart required: stop the box and
start it again." and **Stop box…**, which goes to the box's actions, where Stop has its warning.
**Add folder…** opens the host's folder picker in the sheet, with Read-only ticked each time; × and
Escape there go back with nothing lost. Where the screen is too low for the folders and what stands
below them, the whole sheet scrolls, so that two rows stay in sight. Above the choice the picker
always says the whole of it: "Agents in this box can read everything in this folder, keys and hidden
files too, and talk to programs on Host through sockets and pipes in it.", then "They can't change
files there." or "They can change and delete files, also programs, scripts and git hooks that you
run on Host later." New box has the same list below the login's words, with a short warning under
the rows: "Agents in this box can read everything in these folders, keys too.", or with a read-write
one "Agents in this box can read everything in these folders, keys too, and change or delete files
in the read-write ones, also scripts that you run on Host later." A picked folder is only checked,
and is mounted with Create box; a refusal makes no box and says why on that folder's row. Under a
box's heading, grey and never in *Needs you*, "Can't mount ~/d/noclip" (or "Can't mount 2 folders")
opens them. On New agent the box's line ends with what it has: "Bind-mounted folders: ~/d/noclip,
read-only.", from two on "3 bind-mounted folders, 1 read-write."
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
conversation ends with "Last task stopped before it finished.", whether the harness still answered
for the turn (`interrupted`) or not (`outcome`). That speaks of the last task and not of this Stop,
which may have found the agent idle. "Cut off" is for one that ended by itself. A Resume of it that
fails still says so. One stopped before it was ready reads "Stopped" too, with "Stopped before it
was ready." where a failed start says why.

**Cut-off work.** A box's or host agent says whether its last work was cut off (`interrupted`), until a
turn ends. In the list the row's second line then says "Last task interrupted" instead of the agent's
last words, which belong to the task before; a question, "Open in a terminal" and work in the
background go before it, a row in *Needs you* as "Cut off" keeps its line, and while a turn is open
the line says what the agent does. The closed fold counts those among its rows: "Stopped · 3 · 1
interrupted". The state word doesn't change, and it brings no row into *Needs you*.

In the conversation, the first message of the run that follows carries the same, and one grey line
stands directly above it, for good: "Stopped while it was working." after a Stop of the user's, "Cut
off while it was working." where the run ended by itself, "Stopped by noclip while it was working."
after an automatic stop, each followed by "What it was writing then may be missing." An "Interrupted"
or cut-off line of the agent's own gives way to it where nothing that the agent or the user wrote or
did stands between the two, so one stop is said once. Until that
message there's only what stands there about an ended run. With a hub that sends neither field
nothing is said of it.

**New box.** "+ New box" follows the last box, or ends the list where there are none; a hub without
`welcome.boxes` has no row. Its sheet asks for a name and offers only harnesses the hub can start in
a box. What the newest box has is ticked at first, or without any box only the first in the hub's
list. With just one there is nothing to tick, and the login warning names it. In order: for the
first box "A box is a separate place on the hub's computer where agents work."; the name; the ticks;
the login warning, directly below them; the bind-mounted folders. **Create box** stays in sight
while the rest scrolls, with what went wrong and "Needs a live connection" above it, and so do the
title and ×, except where they and the button would leave no room between them. The login warning
names every login in the request, even on a retry of an older request. For Claude Code alone it
says "Your Claude Code login is copied in, if Host has one. Your agents on Host may get logged
out." The app can't know that before the copy, so the words claim none. Where the hub can't delete
boxes it adds "A box can't be deleted yet." With boxes off it says only that, with the hub's
reason. The app saves the Create and its key before sending it. Until the hub answers, the sheet is
locked, and the app asks again with that key after a reconnect, after a reload, or 2 s after a
silence, so no second box is made. The sheet closes when the box shows up in the list. On `ok` the
app sends one `box.start`, unless the Create was saved by an earlier run. A `setup` failure keeps
what was typed and reads as a Start's does, "Couldn't start: …"; `noLogin` adds "No Claude Code
login to copy." under the box.

**Adding a harness.** Where the hub can (`boxes.addHarness`), a box's sheet has a row for each
harness that boxes can have and this one hasn't, between "Copy login again…" and "Restart box…":
"Add Codex…". It is a step in the same sheet: "Add Codex to box api?", "The box has it from its next
start. Your Codex login is copied in then, if Host has one.", New box's login warning, **Cancel**
and **Add Codex**. Until that start the row reads "Codex · from the next start", with × to take it
back. The row has no Restart of its own, and the box's heading says nothing. New agent with that box
says "Box api has Codex from its next start.", or starts the box if it's stopped. The box starts
even where the login can't be copied, and says so under its heading: "No Codex login to copy." or
"Couldn't copy the Codex login." With only that harness ticked, the copy step then doesn't say
"again".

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
cursor in its field, so what's typed goes to it. So too with a question open: what's typed into
the empty field answers it in words (§5.1), and an option is chosen on the card. Not on a phone,
where the keyboard would cover the conversation.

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
started none. The hub makes that folder as the agent starts. Up to three mounted folders come before
an unused `~/work` or after places already used in that box. Only for the first agent in the user's
only box, when it takes agents, is a place ticked in advance. It's the sole mounted folder, or
`~/work` if there are none. With several mounted folders the user chooses. Beside **Start** are the choice of harness, once there are two, the
last picked first, and the model button. A harness whose report has no `models` has no button there but
"Model as set in" and its name. Where the report has `asSet`, the button says those words until a model is
picked, and else "Usual model". They are the picker's first row too, which names nothing. Opening New agent,
and picking another harness, has the hub ask the harness for its models, and so does opening the picker of a
conversation whose agent takes another model with its next turn. Nothing waits for that, and no words speak of
it. Below the first row the picker shows a spinner while there's no list yet, and "Couldn't load the models." with
**Retry** if none came. Rows that change under an open picker look as before and take no press for 600 ms, and so do
a model's levels of effort. The first rows of a conversation's picker take one at once, as none was there before.
What's picked stays on the button, also once the list lacks it, and goes with the start: it may work all the
same, and if not the harness says so. In the picker it then has a row after the first, "Picked, not in Codex's
list", until that closes. Each harness keeps its own pick. What's picked stays picked: where the place can't start it, Start is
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
The arrow means Send or Queue. A hint tells when a queued message will go.

| Situation | Label | Effect |
|---|---|---|
| connected, agent idle, done or error | Send | delivered now |
| connected, box agent busy or asking | Queue | goes in at the earliest point the harness allows without interrupting the turn, else noclip holds it (decisions, Messages). The hint says "Goes in at a safe point, without interrupting" (with a question open, see below), and the pending message shows which happened: "Waiting · goes in at a safe point" (noclip holds it, or the agent queued it; only noclip's can be cancelled; of a queued one that's said only while the turn that was open when it was sent still runs, else just "Waiting", as the open turn may be its own) or "Taken by the agent" (the agent started on it). Where the harness takes messages only between turns (no `midTurn`), the hint says "Goes in after this turn", and the first message that waits "Waiting · goes in after this turn, or when you press Stop", the others "Waiting" |
| offline | Hold | kept in this device's outbox (§5.4) |

Open questions are answered on the card (§6.3), oldest first. A card whose question was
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

A question that ended the turn has no card (Antigravity's): the next message answers it, whatever it
says. It stands at the end of the conversation with its choices, which are to be read and not pressed,
and "Your next message answers this." (of several, "these"). The empty field reads "Answer the
question…", and with something in it the line under it says "Answers the question", or of a command
"noclip can't run Antigravity's commands yet. This answers the question." All of it goes once the
question is answered, on any device, or the agent is stopped; what's typed stays. A message written
before the question was on screen, as one held offline, isn't the answer: it says "Waiting · goes in
once the question is answered", and Cancel puts its words back into the field. The row then folds
like any other question's, with the answer under it. In the list the question's words stand where a
card's would.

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

On Send the message appears in the conversation. Its saved ID matches it to the hub's
updates. When the event arrives the pending copy gives way to it. A refusal keeps
the text and files available to review or send again. See [message recovery](api.md).

### 5.3 Drafts

The app saves a draft per conversation on this device. A refusal never overwrites newer typing.

With noclip open in two tabs, neither loses the other's (New agent's draft aside, §4.8): a write
changes only the drafts that tab changed, and text and comments written in one show in the other. A file added in one is added to
what is stored, and the other tab shows it after a reload. What one tab takes back or sends leaves
the other at once: a file removed or sent, and a message to a box's agent that was cancelled, edited
or sent again, which the other tab then doesn't send. The exception is a tab that never heard of it,
as one that was asleep can: it may attach a sent file again, or send a second copy with **Send
again**. A `/clear` takes the draft and its files to the new conversation, and with them what a tab
writes that hasn't heard of it yet, at the end. Where both edit the same field, the later edit wins.
### 5.4 Held while offline

The device keeps unsent messages through a disconnect. The app checks saved request IDs
when it reconnects so losing a reply cannot send the message twice. Question answers
need a live connection.

## 6. Answering questions

### 6.1 The card

- Options are rows at least 44 px tall on touch (32 px with a mouse). The card is capped at 55 dvh
  and scrolls within itself; on a short screen only the card gives way, down to its actions and a
  row. While it scrolls, a 1.5 rem fade at each edge with more behind it is the cue (T3 Code's
  `scrollFade`), with no scroll bar; the fade stays off the chosen row. While anything is below, a small
  chevron also sits on the line over the actions, also when the chosen row has the fade off; it takes
  no room and no tap. If even the card and the composer can't fit, the dock itself scrolls, so every
  control stays reachable.
  On a phone Send is at least 88 px wide and "Answer at the terminal" wraps to make room; beside that
  button, a count of answers or the hint has its own line above them.
  **Choosing an answer never brings Send to a place where it wasn't:** the actions are always pinned
  to the card's bottom edge, Send keeps one size whatever is chosen, and a choice never scrolls the
  dock. So a second tap meant for an option can't confirm it.
  After a choice, and when the hint or the reason field appears, the card scrolls just enough that the
  chosen row (label, warning, reason field) is between the head and the actions. In a card too short
  for both, the head scrolls with the body; on a screen too short even then, the row shows from its
  label.

The sticky 44 px head toggles the card. Escape from an option or button collapses it.

### 6.3 Confirmation

Enter and Space on an option choose or toggle it. Only Send answers confirms the choices.
A second Enter on an option already selected explains how to send. On a typed answer,
plain Enter can send when the answer is complete. Modified Enter does nothing there.
Digits typed in a field are text.
A button performs its own action. A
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
again gets through. A tap on bare page does not start such a pair unless it takes the focus from a text
field; a swipe or a turn of the wheel between two presses leaves them no pair. A change of viewport alone
refuses nothing. The same pointer rule holds for an agent's question card in the transcript. The double tap
rule alone also holds for what can't be undone outside the cards (Stop, the composer's Send, Cancel, Retry,
or Send anyway). A composing key’s events are
the input method’s. Nothing sends an answer automatically.

## 7. Transcript rendering

The hub gives the app a common event model for all three harnesses.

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
Interrupt ended shows `stopped` like any other outcome, and doesn't count as failed. So does `interrupted`, where the
harness only says that it no longer waited for the call: a Codex command goes on running after Stop.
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
- **Working.** The timer uses the turn start time.
  The row reads only `◐ Working · 1m 12s`. Its
  steps and words stand right above. The agent's row in the list keeps its line 2.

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
| Transcript | open conversation | up to 64 KiB per page |
| Acks, refusals | always first in the queue | ~100 B |

On reconnect the client sends its cursors, snapshot version and held sends; the hub returns only
what changed. See [api.md](api.md) for the page and agent budgets.

### 8.2 Making it feel fast

- Render cached content first, then reconcile.
- Reconnect on `visibilitychange` at once; the mark shows ↻ only after a 1 s grace.
- The shell's one web font is Inter, self-hosted and cached by the service worker with the shell.
  A one-time download such as the shell and its fonts matters less than the live traffic above
  (owner), so the fonts have their own budget beside the shell's. No images in
  the shell; relative times computed on the client.
- **Slow mode** turns on when median RTT > 800 ms or throughput < 50 KB/s (forceable in the
  connection sheet). The app requests smaller pages.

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
showing 14:02 · 2 messages held [Retry]". Recovery shows "Back
online" for 1.5 s. Tapping the word, or "Connection details" in Settings, opens the connection sheet: RTT (median, p90), bytes this
session, slow mode and Resync. An
auth failure is not a connection state; it goes to Pairing.

## 9. Notifications

Push rules are per paired device. See [Web Push](api.md#4-web-push) for timing, grouping,
presence and the message preview setting.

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
  the rows wrap so the status word stays readable.
- Transcript is a `role="log"` list; tool rows are disclosure buttons with `aria-expanded`; the Ask
  card is a group named by its question and is the accessible way to answer. One polite live region
  (sent, open agent's status) and one assertive (refusals, new dialog), mounted from the start; an
  element gets a role or `aria-live`, never both *(collie)*.
- Reduced motion: nothing turns, glides, rises or fades; folds are instant.
- Dark mode follows the system unless overridden; every colour is a token with light and dark
  values.
