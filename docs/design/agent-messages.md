# Messages between agents: what `noclip-api` and the hub say to each other

`noclip-api` is how an agent starts others and writes to them. It is a small program of its own with no hub commands.
This page is its protocol with the hub; `internal/msgwire` holds the types and limits.

It was called `noclip-msg`. The hub still publishes it under that name too, for the agents that were told of it: those
running over an update, and those whose harness keeps the words a session started with. Agents are told of
`noclip-api` only. The names in the protocol and the environment keep `msg`: running agents hold what was made with
them.

## Where

The host box's agents and every container box's have it, each reaching the agents of its own box only. A box's
processes that already ran when the hub got this have no socket to ask until they start again: there the command says
at once that messages aren't available here.

Each run's environment has:

| Variable | What |
|---|---|
| `NOCLIP_MSG_SOCKET` | The hub's Unix socket. In a box, `/run/noclip/state/msg.sock`, in the journal folder the box already has. For the host box, `msg.sock` in its journal folder on the host (`boxes/host` in the hub's state folder). |
| `NOCLIP_MSG_TOKEN` | Who asks: `<run>.<MAC>`, made from a secret of the hub and the run's ID (`boxes.RunToken`, `boxes.TokenRun`). The command only passes it on. |

The programs folder, `/run/noclip/bin` in a box, is on the run's `PATH`, so `noclip-api` is found by name. The hub
publishes its embedded `noclip-api` there when it starts serving Host or existing boxes, including after a
downgrade. An atomic replacement reaches running agents on their next command. Failure is logged and the hub
continues to serve. A hub predating this refresh can leave a later command in place until it publishes a unit.

The command opens the socket's folder and connects through `/proc/self/fd`, so the path may be longer than the 108
bytes of a socket's address.

## One request, one answer

A connection carries one request and one answer, each a JSON object on one line, ending in a newline. A request is at
most 1.5 MiB, which holds a 1 MiB diff and any 64 KiB text however JSON escapes it, and an answer at most 256 KiB.
The hub gives a connection 10 s. The command waits 15 s for the answer and reads nothing after its first line.

Every request has `v`, `op` and `token`. Ordinary commands use version 1. A plain `start` with `--effort` uses version 2.
`start --json` and `send --json` use version 3, which requires receipt support and allows effort on starts.
An older hub can therefore reject unsupported options before saving anything. On rollback, a `bad_request` after
an uncertain attempt with a newer version or a prompt above the old 16 KiB cap gives exit 4.

`start`, `send` and `present` have a `key`, generated once per invocation and reused on every automatic retry.
For `start` and `send`, set `--key KEY` (1–64 ASCII letters, digits, underscores or hyphens) to retry across invocations.
Use a fresh key for each new request. Repeating the key with identical input gives the same receipt,
even after a hub restart or receiver resume. The `run` field names the run holding or handling the message.
When a retained message moves to a ready successor run, both retries and polls show that new run. Changing the request under a saved key fails.

### `start`

```json
{"v":2,"op":"start","token":"j-4f1c.9Qm","key":"MZXW6YTBOI5GQZLSMVXA","name":"ui-author","folder":"/home/u/d/ui","model":"default","effort":"high","text":"Read tasks/x.md and build section 1."}
```

```json
{"ok":true,"agent":"a-018f3c2a91b4-81d2c07e","name":"ui-author","run":"j-81d2","receipt":"b…"}
```

- `name`: 1 to 64 bytes, no control character. The sender picks it, so it must not be able to shape the line noclip
  writes above a message.
- `folder` is absolute, or left out. Then it's the starter's. In a box it's one that the user could start an agent in
  there: under the home or `/tmp`, a system folder, or in a bind mount that the box has now. The box looks whether it's
  there, and the answer says so if it isn't.
- `harness` is `claude`, `codex` or `agy`, or left out. Then it's the starter's own. The other one's agents get that harness's
  own mode, which on the host is as free as the starter's, and are refused if the starter's mode is stricter.
- `model` is one that the harness lists for the box, or left out. Then it's the one chosen for the starter, if any: by
  the user, or by the agent that started it. An agent of another harness than its starter's gets that harness's own
  default. Until a harness that takes one has told its list, any name is taken: the harness judges it, and a wrong one
  fails the turn.
- `effort` is one of the levels listed for the model (or for `default` when no model is named and the harness lists a
  `default` entry, as Claude Code does), or left out. An explicit `effort` requires `v: 2` or `v: 3` and is validated even when
  `model` is omitted and inherited from the starter; without `effort`, Codex and Antigravity inherit the starter's
  chosen effort along with its model. On Codex and Antigravity (`AsSet`), `"default"` is never accepted as a model name.
  On Antigravity, an explicit `effort` always requires a saved model list offering that model and effort (and the
  combined `model-effort` identifier must fit within 128 bytes). On Claude Code and Codex, when a harness has no saved
  list yet and a real model is named (explicitly or inherited from the starter), the harness judges both `model` and
  `effort`; an `effort` without a model is refused.
- `ok` means the agent and its first message are saved, however the start then goes.

### `send`

```json
{"v":1,"op":"send","token":"j-4f1c.9Qm","key":"KRSXG5CTMVRXEZLUNBSW","to":"a-018f3c2a91b4-81d2c07e","text":"Two points from the review: …"}
{"v":1,"op":"send","token":"j-81d2.Kp0","key":"ONSWG4TFOQQHI2DJOMQG","to":"starter","text":"Section 1 is built."}
```

```json
{"ok":true,"agent":"a-018f3c2a91b4-81d2c07e","name":"ui-author","run":"j-81d2","receipt":"b…"}
```

- `to` is an agent's ID, or `starter`.
- `agent` and `name` in the answer are the receiver's. `name` may be empty.
- `ok` means the message is saved.

### Receipts and `wait`

`start --json` and `send --json` print the hub answer, including the opaque `receipt` on success.
A final hub refusal prints the JSON error on stdout and the message on stderr. Usage, transport and uncertain
failures give diagnostics on stderr. Plain output remains unchanged.

```text
noclip-api wait [--all] [--timeout SEC] RECEIPT... [--json]
```

Each poll sends `op: "wait"` and `receipts`, a list of 1–64 distinct receipts, over a fresh connection.
Only the sending agent in the same box may read a receipt. Unknown and foreign receipts give `not_found`
for the whole poll. The command retries busy or lost connections with pauses from 0.5 to 2 seconds.

The answer has a `turns` array in request order. Each row gives `receipt`, `agent`, `name` when available,
`run`, `since` (save time in Unix milliseconds), `state`, `settled` and optional `detail`.
`queued` includes pending delivery and a hold waiting for a run to become ready. A hold retained after a box
or host stop reads `kept` while the receiver awaits resume. It will deliver on resume. Do not resend it.
Both states remain unsettled. Use a timeout if the receiver may stay stopped.

`running` includes turns waiting for subagents. If the last subagent ends without a follow-up turn,
two observations at least half a second apart with no open turn and no active subagents settle the result.
A hub restart resets that observation period. The idle fallback is provisional. If another turn opens later,
the earlier receipt can read `running` again and then take that turn’s outcome. An unknown process exit
settles unresolved work as `error` with detail `exit_unknown`. A stream fault that suspends a live agent settles unresolved
work as `error` with detail `agent_suspended`.
`completed`, `question`, `error`, `interrupted`, `stopped`, `discarded` and `expired` are settled.
A question needs another message. A later turn leaves that question's receipt settled.

The command exits 0 when any turn settles, or all with `--all`. It waits indefinitely by default.
`--timeout SEC` takes whole seconds. Zero checks once. At a positive deadline the command allows up to 100 ms for a final snapshot.
On timeout the command exits 124 and shows all
last observed states, using `unknown` if no poll succeeded. Waiting and timing out never cancel work.
JSON output gives `turns` and `timedOut`.

### `present`

Shows the user a change (api.md, "Presented changes"). A box's agent presents as Host's does: the change is of the
box whose socket the request came by.

`noclip-api present --title T [--change c7]` with a diff on standard input, or `… OLD NEW` for two files, whose diff
the command makes with `diff -u`. The diff's labels are the two names as given, so that a comment names a file as
the agent did. `/dev/null` for one of them says that the file is created or deleted.
Only the command opens files. With `--jj REV` instead, it resolves one commit in its workspace, then runs
`jj diff --git -r` on that full commit ID. The optional `jj` object holds `commit`, `change` and the ordered
`parents` array of at most 100 full commit IDs. The command refuses control characters in jj file names. These are the agent's labels. The hub neither needs the repository nor
reads evolog in this trial.

```json
{"v":1,"op":"present","token":"j-4f1c.9Qm","key":"GEZDGNBVGY3TQOJQGEZA","title":"Answer 400 for an empty path","change":"c7","diff":"LS0tIGEKKysrIGIK…"}
```

```json
{"ok":true,"change":"c7","revision":2,"files":1,"added":3,"removed":1}
```

- `diff` is the diff's bytes (base64 in JSON), at most 1 MiB.
- `title` is one line of at most 200 code points. `change` adds a revision to that change, whose title stays where
  `title` is left out.
- `others` are the earlier revisions that another agent presented, at most 100, left out without any. An agent may go on
  with another's change. `several` is true where they are from more than one agent. The command says it, in a line of
  its own: "Revisions 1 and 2 are another agent's.", or with `several` "Revisions 1 and 2 are other agents'."
- A successful command points to Changes. A tool result with multiple presentations has no single card.
- Each new command creates a change or adds a revision, even for an identical diff. After an uncertain answer,
  ask the user to check Changes before running it again. While the revision exists, automatic retries by the same active run
  use the original encoded request and get the original result. A different request with that key fails.
  Deleting the change removes the keys too. A delayed creation retry can then make a new change.
  Appending to a deleted change fails.

### `list`

The agents the caller started, and no others. No `key`: it changes nothing.

```json
{"v":1,"op":"list","token":"j-4f1c.9Qm"}
```

```json
{"ok":true,"agents":[{"agent":"a-018f3c2a91b4-81d2c07e","name":"ui-author","harness":"claude","state":"working","model":"Big 1.0","effort":"high","since":1766500000000}],"more":0}
```

- `harness` is the agent's harness (`claude`, `codex` or `agy`).
- `state` is printed as it is: `starting`, `working`, `blocked`, `idle`, `stopping`, `exited`, `failed` or `unknown`.
- `model` and `effort` are included when known (the harness's words, as the app shows them).
- `since` is when it got into that state, in Unix milliseconds, or 0 where the hub doesn't know.
- The hub leaves out the oldest to stay within the answer's limit and counts them in `more`.
- `noclip-api list --json` prints `{"agents":[...],"more"?}` with each agent's fields plus `duration` and `durationMs`
  when `since` is known.

### `models`

The harnesses the caller can start in this box, with each harness's saved models, efforts and `defaultEffort` from
`harness_lists` (the same source as New agent). No `key`: it changes nothing.

```json
{"v":1,"op":"models","token":"j-4f1c.9Qm"}
```

```json
{"ok":true,"harnesses":[{"harness":"codex","name":"Codex","models":[{"value":"vast-3","name":"Vast 3.0","description":"For hard work","efforts":["low","high"],"defaultEffort":"low"}]}]}
```

- A harness available in the box whose list hasn't been saved yet appears with an empty `models` array.
- `noclip-api models` prints a human-readable summary; `noclip-api models --json` prints `{"harnesses":[...]}`.

### `rename`

Names the caller, or with `to` an agent that it started. No `key` and no `text`: saying a name again changes nothing.

```json
{"v":1,"op":"rename","token":"j-4f1c.9Qm","name":"login-fix"}
{"v":1,"op":"rename","token":"j-4f1c.9Qm","to":"a-018f3c2a91b4-81d2c07e","name":"reviewer"}
```

```json
{"ok":true,"agent":"a-018f3c2a91b4-81d2c07e","name":"reviewer"}
```

- `name` follows `agent.start`'s rules: 1 to 64 bytes, one line, with something to see in it.
- A name that the user gave stays. The answer is `not_allowed`, "The user chose this agent's name, so it stays. …",
  which the command doesn't repeat.
- Messages go by the ID, so a rename breaks none on its way.

`text` is UTF-8, not only white space, at most 65536 bytes. The command drops one final newline, the heredoc's.

## Refusals

```json
{"ok":false,"error":"limit","message":"Hourly limit reached. Retry in 25 seconds.","retry_after":25,"retryAt":1798891234000}
```

The command prints `message` as it is, so it says what happened and what to do. `error` is a short word; the command
acts on two:

| `error` | Meaning | The command |
|---|---|---|
| `busy` | Nothing was saved, and the same request may succeed soon, as while a box recovers | repeats it |
| `unknown` | The hub can't say whether it was saved | repeats it |
| anything else, such as `token`, `bad_request`, `not_allowed`, `not_running`, `limit` | Final: nothing was saved | stops |

## Repeating a start or a send

1. Check the token: its MAC, and that the run is the current one of an agent of the box whose socket this is.
2. Look the `key` up, among this agent's. A saved one gets the saved answer, before any other check: a repeat
   after a lost answer must not be refused for a limit, or because the receiver has stopped since.
3. Only then check the rest, and save the key and the message in one step.

A final refusal saves no new request. A conflicting key still names the earlier request.

A start can take up to 30 s, longer than a connection's 10 s. The hub answers `unknown` in time, and the command's
repeat with the same key gets the saved answer.

## The hub's end

`internal/hub/boxes/msgserve.go`. The hub listens on a box's socket while the box is open, and answers for that box only.

**Who may ask for what:**

- **`send`** goes to agents the caller started and to its starter. Any other is `not_allowed`, the caller itself too.
- **`start`** makes an agent in the caller's own box, whatever token it shows. So no boxed agent starts one on the host
  or in another box.
- **`list`** has what the app shows, from a reading less than a second old: reading takes the lock of the app's own list,
  which an agent that asks without pause would otherwise hold. A start or a rename through the command shows at once.
  It holds the newest 400.
- **`models`** returns the harnesses the caller can start in its box (from the box's active launch settings and the
  caller's mode) together with the hub's saved `harness_lists`.
- **A resumed agent has a new token.** The old run's is refused.

**The loop bound:** 30 messages an hour between two agents, both directions together, and 30 starts an hour for all that
one agent of the user's sets off, directly or through others. A message from the user to either agent, or for starts to
that first one or the one that asks, starts the count anew, and so does an answer to a question of that agent's. What
isn't saved isn't counted. The count is in memory, so a new hub starts anew.
An hourly refusal gives `retry_after` in seconds rounded up and `retryAt` in Unix milliseconds, when the oldest
counted request leaves the window. The separate queue limit has no predictable retry time.

**The notice.** An agent hears from noclip what became of one it started, as a message that wakes it
(`internal/hub/boxes/notices.go`):

```text
[noclip] Not from the user. An agent you started ended its turn, with 1 command still running: a-018f3c2a91b4-81d2c07e, named "ui-author". Its last message is every line that starts with >:

> Section 1 is built.
```

| `event` | What noclip's line says | What stands under it |
|---|---|---|
| `ended` | ended its turn | Its last message, up to 16 KiB. The line says how much there was. |
| `ended` | ended its turn with a question, which your next message to it answers | The question and its choices |
| `interrupted` | was interrupted | Nothing |
| `error` | ended its turn with an error | The error |
| `stopped` | has stopped | Nothing |
| `cut_off` | has stopped in the middle of its work | Nothing |
| `failed` | didn't start | What it printed last, up to 512 bytes |
| `unknown` | may not have started, noclip can't tell | Nothing |

**A message that isn't delivered.** `ok` says that a message is saved, not that it arrives. If the receiver stops, or
noclip can write to it no more, before the message is written to it, the sender hears that in the same way, as event
`undelivered`, whether the receiver is its starter or one that it started:

```text
[noclip] Not from the user. Your message to a-018f3c2a91b4-81d2c07e, named "ui-author", wasn't delivered: that agent takes no more messages. It begins with every line that starts with >:

> Please look at section 2 next.
```

There is one for each message, with up to 512 bytes of it. If the receiver runs on, but three writes in a row were cut
off, the line says "noclip couldn't write it to that agent". A starter whose new agent didn't start gets only `failed` or
`unknown`. Of a message that was written nothing is said, also if the receiver stopped before it answered: noclip can't
tell what became of it.

**When a whole box or host stops,** or ends by itself, the senders stop with the receivers, and none could be told. So
what was held for an agent, from other agents and from noclip, is kept. It goes to the agent's next run when that one is
resumed and ready, before anything newer. A run that fails or is stopped before that leaves it kept. A hub put back to
the version before this one drops what's kept. An agent that's never resumed keeps it until its box is deleted. The user's own held
message is shown as not sent, as at any stop.

- **Once.** The hub saves the notice in the step that saves what it tells of, as a message held for the agent that is told.
  So a hub that ends in between neither loses it nor sends it twice. If that agent doesn't run, there is none.
- **Not for a turn that only the user wrote in.** If the starter wrote in it too, or nobody did, as when a command in the
  background ended, the notice comes. That an agent stopped is always told. An answer to the agent's question changes
  nothing here: the starter isn't told of it, and hears of the turn's end as it would without.
- **Antigravity's question ends the turn,** and the next message is the answer, whatever it says. So the starter hears of
  the question at once, if the turn's end would be told. If the user answers instead, the starter hears of the end of
  the turn that follows too. What an agent writes after its turn, when a command in the background ended, makes no
  notice: Antigravity marks no end of that.
- **While the agent's own agents work, its turn's end isn't told.** Claude Code goes on by itself when they end. The notice
  comes at the first turn's end with none left, with that turn's message, also if only the user wrote in that one. Nothing is
  stored for this: the hub finds in the run's records that an earlier turn is still to be told of. An interrupted or
  stopped agent is told of at once. If the last of its agents ends and Claude Code doesn't go on, the notice comes with
  the next turn, or the run's end is told.
- **At most 30 an hour about one agent for turns that nobody asked for,** in which neither the user nor an agent wrote.
  An agent goes on by itself, for one, when a command in the background ends, and a notice can begin a turn too. Past the
  bound the ends of such turns are left out, and the next notice says how many. A message or an answer from the user to
  either agent starts the count anew, as does a new hub. That an agent stopped or didn't start is always told. A turn that an agent
  asked for is bounded by its `send`.
- **It goes up only,** from an agent to its starter, so it can't go round. It doesn't count toward the messages between
  two agents. `undelivered` goes to the sender, and there's never more than one for a message, which did count.
- **Several at once cost one turn at most.** Those that come while the starter runs a tool join its turn. Those that come
  while it writes start one new turn together (**measured** with Claude Code 2.1.332). The app shows a line for each
  (api.md §2.9, "Conversations").
- **It holds nothing up.** If the hub can't save a notice, it logs that and saves the rest.

**For each box,** 8 connections at a time and 8 requests being saved. More wait in the socket's queue, or are told `busy`.

### What the box puts in the socket's place

The box can write in the folder that the socket is in. The hub opens that folder without following a link, and only if
it is the user's with mode 0700. In it, it removes the name `msg.sock` and listens there.

| What the box put there | What happens |
|---|---|
| A file, a link, a hard link, an old socket | It is removed, never followed. The hub listens. |
| A folder, or anything put there between removing and listening | The hub doesn't listen, and logs it. The agents of this box can't use the command until the box opens again. All else goes on. |
| Another socket, or nothing, once the hub listens | The box's agents reach that, or nobody. The hub answers only on what it made. |

The hub changes nothing outside the folder. It doesn't set the socket's mode by its path or remove the socket when it stops
listening, as the path could mean something else by then.

**Proven** in `internal/box/escape`, from inside a real box: it reaches its own message socket (`TestMsgInBox`, with
each of these cases), and neither another box's nor the host's (`TestEscape`). `internal/hub/boxes` refuses another box's token.

## The command's end

| Exit | Meaning |
|---:|---|
| 0 | Done. |
| 1 | The hub refused. Nothing was saved. |
| 2 | Wrong use, a text that can't be sent, or no messages here. The hub wasn't asked. |
| 3 | The hub wasn't reached, or was busy, for 60 s. Nothing was saved. |
| 4 | This or an earlier attempt may have saved the request. With an explicit key, even an unreachable hub, an invalid token or a rollback refusal leaves that possibility open. Reuse the same key and identical input. |
| 124 | The wait condition was unmet at timeout. |

Except for `wait`, the command retries every half second while the hub is away.
Each attempt has 15 s for its answer, also one that starts just before the 60 s are up, so the command ends within
75 s.
