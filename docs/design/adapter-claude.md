# The Claude Code adapter

> **Draft, not approved.** How the hub drives Claude Code inside a [box](boxes.md) through its stream-json interface,
> over the box client (`internal/box/client`) and the box process. This note covers the **first slice**. Its durable
> half is [Records for the first Claude Code driver](box-hub.md#records-for-the-first-claude-code-driver), whose step
> names (Reserve, Bind, Initialize, Hold, Dispatch, Settle, Stop, Observe, Suspend, Release, Retire, Resume, History,
> Reconnect) and failure tests this note uses as they are. It follows the decisions in [decisions.md](../decisions.md)
> (Harness interfaces, Launching and hosting, Messages, Data, Capabilities). **Measured** marks what was run against
> the pinned Claude Code (2.1.332, `MODULE.bazel`) in a bubblewrap sandbox with a fresh home, an API key, no network but
> loopback, and a Messages stub on loopback; **both** means the installed 2.1.351 gave the same result. The tests with
> the real program in `internal/hub/boxes` and `internal/hub/boxes/claude` run with 2.1.332 and 2.1.355. **Guess** marks
> what nothing has tested. Nothing here was run with a real login.

## In short

The hub runs one `claude -p` process per agent, with stream-json in and out. The router owns every durable step; the
adapter is a pure package that builds the command and each input line, judges whether a prompt may go, and decodes
the CLI's output into small observations and live items. A process takes prompts only once Initialize has made it
ready. A busy agent's prompt goes into the CLI's own queue, under the records side's eligibility rules. The session
file in the box stays the conversation record. The box process stays a byte relay.

Words: **Stop** is the records step; **Drain** and **Stop now** are the user's two ways of taking it; **Interrupt**
is the ordinary control that ends a turn.

## The first slice

It covers:

- starting a Claude Code agent in a box (Create);
- sending a prompt and streaming its turn;
- Interrupt, Drain and Stop now;
- recovering across a hub restart;
- Resume, for an agent whose driver ended.

Each item below comes back in a second slice with its own records change. Until then the first slice behaves as
follows when one occurs; nothing is recorded as something it isn't. Router tests pin each refusal.

| Deferred | What the first slice does when it occurs |
|---|---|
| A session move that no `/clear` explains | The decoded `reset` with another trigger, or a `session` naming another session, is a refused effect. Observe ends the batch at that frame, refusing every observation of the frame, and Suspend records the fault (`reset` or `session_change`), barring every new write and keeping the old claim. See After a refused session move, below |
| A login refresh across harnesses | The router never starts one: no source is read and no helper starts. Box creation's first copy is M2-2 part 12's |
| Mode changes during a session, and plan mode | Every agent starts in the mode that doesn't ask. Plan mode, which the model enters by itself, is shown from the CLI's reports. It ends when the user approves a plan, and noclip never sets a mode |

Attach is how a host agent goes on with a conversation noclip didn't start (api.md §2.9): History gives the
conversation, and a box has none to give.

### `/clear`

The user's `/clear` (or `/reset`, or `/new`, each with a name after it or not) empties the conversation. The same process
goes on in a new session, with its background commands, subagents and timers (**measured**).

- **What moves the agent** is Claude Code's report: a `reset` with the trigger `clear`, then the next `init` that names
  another valid session. The report's `new_conversation_id` is not that session (**measured**). The decoder's state
  remembers the report, so a hub restart between the two frames changes nothing. A turn's end between them doesn't either.
- **A batch ends at that `init`.** What follows is read and saved for the new session. The commit that applies the
  `session` moves the claim too, or, if another agent in the box has that session, refuses the frame: a fault of this
  agent alone.
- **The process ends between the two frames:** the agent keeps the session it had, and Resume goes on there.
- **Its result is no turn of the agent's.** It says `empty`, so nobody is told that a turn ended.
- **The move follows the report alone,** not whether a message from noclip asked for it. The process is in the new session
  either way, and an agent that noclip suspended would go on there unseen.
- **A `/clear` goes only when the agent is idle** and Claude Code has no other prompt, and what is sent later waits until
  its turn is over (`Eligible`, `agent_clears`). Claude Code answers a prompt sent behind a waiting `/clear` in the new
  conversation or, in 2.1.332, in the one before (**measured**). A command of the user's own called `/new` moves nothing,
  and what waits goes after it.
- **The time of a move** is that of the report, as a hub that was away reads it late. Both versions give one
  (**measured**). Without it, or with one still to come, it's the hub's.
- **The name.** An agent that the user started is named after its first message, by the app. After a `/clear` the hub does
  the same with the next message from the user that has words of its own and is no command. An agent that another one
  started keeps the name it was given.

### After a refused session move

- **What still runs.** Suspension stops the hub's writes, not the CLI. Prompts already in the CLI's queue can run in the
  new session (**measured** in review 3: a prompt queued behind `/clear` ran there after input closed). The agent says
  so.
- **Stopping.** Stop now on a suspended child sends no line: it closes the input, and an agent that stays is signalled (api.md, agent.stop).
  Abandoning output still in the journal takes the records side's explicit loss cleanup. Work already dispatched keeps
  its own outcome, apart from unsent holds (History).
- **Resume** tries the old session only after Release or Retire. It can fail: when `/clear` was the session's first
  prompt, only the new session has a file, and `--resume` of the old one exits 1 with `No conversation found`
  (**measured** in review 3). The failure shows and an explicit fresh Create is offered, with no transfer or replay.
- **Other starts.** While the suspended driver isn't ended, the process may be working on a session no claim covers.
  The records refuse every new Attach in the box then; this slice refuses every new Resume in the box too (For the
  records side, below).

## Failure first

### Who can write what

| Who | What they write | What the adapter may use it for |
|---|---|---|
| The user, from a paired client or the hub's account | Create, prompts, Interrupt, Drain, Stop now, Resume | Requests, each saved before it is written (the records side's Keys and transactions) |
| The hub's account | The hub's store | Records |
| Anything in the box | All of the CLI's output and its exit status; the session files and live-session registry under `~/.claude`; `~/.claude.json`, settings, hooks, plugins, `CLAUDE.md` and MCP servers; the CLI's input too, since a process with the user's ID can open `/proc/<pid>/fd/0` (**guess**: Yama's ptrace scope 1 limits attaching, not this) | Observations about that box's own agents, and display data. Never a host path, a credential, an action as the user, a choice for a start, or a fact about another box |

### What is protected

- **The user's authority.** Nothing a box writes sends a prompt, answers a question, picks a session or changes a
  start's choices. One exception: after a user's message that Claude Code took for a command, such as `/effort` or
  `/config`, the agent's own next run gets the model or the effort that Claude Code said it uses then. The only lines the hub writes without a user request are
  `initialize`, the questions about the agent's models, and a refusal ("Refusing"). The adapter never replies to a
  request from the CLI otherwise.
- **The session.** At most one driver per session (Harness interfaces). Claude Code doesn't enforce that (row 12), so
  the records' claim does, and an advisory scan in the box warns about holders outside noclip.
- **Other boxes.** All keys include the router's box.

### Where it can go wrong

Each row names the records side's step, and the failure test there that catches it.

| # | Point | What happens | What noclip does | Step · test |
|---|---|---|---|---|
| 1 | Start lost between save and send, or its reply lost | The CLI may or may not run | `QueryStart` settles it; nothing is issued again | Reserve, Bind · Startup cuts |
| 2 | The CLI refuses at startup | **Measured:** `--resume` of a missing session writes one `result` (`error_during_execution`, no turns), no `started`, `init` or `initialize` reply, and exits 1 (`No conversation found …`). `--session-id` of a session that exists writes nothing to stdout and exits 1 (`Session ID … is already in use`) | The lone result is a `startup` observation, with no turn. Exit before readiness fails Initialize. A failed Resume keeps the Resume target | Initialize, Resume · Startup cuts, Resume twice |
| 3 | A gap between start and readiness | The hub dies after Bind, before Initialize, or between its write and the reply. The CLI waits silently | Initialize allocates only if absent, queries if pending, and waits for the reply. Prompts stay held until ready | Initialize · Startup cuts |
| 4 | Inherited resources | The child gets only standard input, output and error, and the environment the adapter passes. The box's own `~/.claude` settings, hooks, plugins and MCP servers apply: they are box data | The start request carries an explicit environment, never `nil` and never the hub's own | Part 1's golden test, and a test reading the started child's environment and descriptors |
| 5 | Torn or unterminated input | **Measured:** half a JSON line at EOF makes the CLI exit 1 (`Error parsing streaming input line`); a whole object without its newline, then EOF, runs as a prompt | `unknown` marks close due; the streams drain. Receipts and results say whether it ran. Only a turn left without a result is unknown | Settle · Duplicate prompt |
| 6 | A duplicate input after a lost reply | The box never writes an input ID twice | One request has one input ID and is only queried after that. The CLI's own UUID check is no protection: **measured**, a UUID whose turn was killed during text ran again after resume | Dispatch, Settle · Duplicate prompt |
| 7 | The CLI exits mid-turn | Standard output ends with no `result` | After the drain, the open turn is unknown. **Measured:** SIGTERM ends the CLI within tens of milliseconds, status 143; after SIGKILL during a tool call the session file keeps the prompt and the call, and resume adds a record that the call's outcome is unknown | Release · Release evidence |
| 8 | The CLI hangs, or an Interrupt goes unanswered | No frame tells a stall from slow work | After 10 s without a result the app offers Stop now, and only offers it | Stop · Stop race |
| 9 | Damaged or oversized output | A line split across reads; a line cut off at exit; a line over 32 MiB; a complete line that isn't JSON | Only complete lines are decoded. A malformed line, or a cut one at true EOF, ends the batch with a fault; an oversized line records a fault without advancing. Sends and turn effects stop there | Observe, Suspend · Broken result |
| 10 | Hub restart mid-turn | The CLI runs on; its output waits in the journal | Decoding resumes from the saved checkpoint and state; a replay gives the same observations. **Measured:** an unanswered question still waited after 40 s | Reconnect, Observe · Startup cuts, Broken result |
| 11 | Box restart | Every process in the box ends | Retire ends every driver of the instance; open turns are unknown; Resume is offered | Retire · Release evidence |
| 12 | A session claimed by a terminal the user started | **Measured:** a second CLI resumed a session another CLI held; both ran turns into one file. Each live CLI writes `~/.claude/sessions/<pid>.json` with `sessionId`, `pid`, `procStart`, `status` and `pidDomain`, and the entry follows `/clear` to the new session | Before Resume, the registry helper (part 5) reports holders: same PID domain, process alive, start time matching. A live holder refuses; an incomplete scan needs the user's acceptance. A holder can appear after it: for a host agent the hub looks on while it runs ("While a host agent runs") | Resume · Resume twice |
| 13 | A session move | **Measured:** `/clear` emits `conversation_reset` naming the `/clear` prompt, then an `init` on a new session, then a zero-turn `result` | The agent and its claim move to the new session (`/clear`). Any other move is a refused effect, then Suspend; no new Attach or Resume in the box until the driver ends (After a refused session move) | Observe, Suspend, Reserve · Broken result, Reset before Attach |
| 14 | Queued prompts outlive a stop | **Measured:** closing input ran two queued prompts after the turn; `interrupt` then close aborted the turn and still ran both; `interrupt` with `cancel_queued` cancelled both | Stop now includes `cancel_queued` when the latest `system/init` advertised it; Stop bars every later allocation | Stop · Stop race |
| 15 | The interface drifts | A CLI update renames or drops frames | Unrecognised frames are shown and counted. Without lifecycle frames the records' serial fallback applies, or a stall with Stop now | Dispatch · Queue after restart, and the drift test |
| 16 | Interrupt reaches a newer turn | A queued prompt starts between the last committed observation and the Interrupt's arrival | The CLI aborts whatever turn is running. The request keeps the user's intended turn. The CLI answers before the result of the turn it aborts (**measured**), so an answer after the intended turn's result didn't end that turn, and the app is told so | Dispatch · Stop race |

## Driving the CLI

### The process

```
$HOME/.local/bin/claude -p --input-format stream-json --output-format stream-json --verbose
    --replay-user-messages --include-partial-messages --permission-prompt-tool stdio
    --permission-mode bypassPermissions [--model <model>] [--effort <effort>] --append-system-prompt <stock start-up text>
    (--session-id <S> | --resume <S> [--system-prompt-snapshot off])
```

- **Program.** The launcher mounts the user's install at the same path in the box ([boxes.md](boxes.md), Mounts;
  `internal/box/harness`).
- **Environment,** exactly: `HOME`; `PATH` with noclip's programs folder first (`noclip-api`), then `$HOME/.local/bin`,
  then the box's default (`internal/box/launch/launch.go`, `arguments`); `LANG=C.UTF-8`; `DISABLE_AUTOUPDATER=1`,
  since the install is read-only in a box and noclip doesn't update harnesses. Also,
  to message other agents ([agent-messages.md](agent-messages.md)), `NOCLIP_MSG_SOCKET` and `NOCLIP_MSG_TOKEN`. **Measured:** in the
  agent's shell, 2.1.355 puts `~/.claude/rm-guard/<32 hex digits>` before this `PATH`, unless the home is under `/tmp`.
  That folder holds an `rm` that guards the home and the system's folders. `noclip-api` is still found, and `rm` still
  removes the agent's files.
- **Folder, mode and model** come from the start record's saved choices. The mode is `bypassPermissions`, the one
  that doesn't ask.
- **By operation,** as the records side's Start intent and Resume defines them:
  - **Create** passes the generated session ID with `--session-id` and default snapshotting.
  - **Attach** passes `--resume` with `--system-prompt-snapshot off`.
  - **Resume** passes `--resume` and inherits the original starter and snapshot policy. **Measured:** the CLI saves no
    session before its first prompt. So where noclip made the session and no message was written to any run, or the last
    run failed before readiness with exactly `No conversation found with session ID: <S>`, Resume passes
    `--session-id` instead. The CLI refuses that for a session it has.
- **The stock start-up text** goes in `--append-system-prompt` on every start, naming the original starter. A new
  start has version 2, which tells of `noclip-api`'s commands; a Resume keeps its origin's version, so a session from
  before a box had messages keeps version 1, which names only `send`.
  **Measured:** the CLI records the system prompt at a session's first request and reuses it on every resume,
  whatever text the resume passes (until compaction, per `--help`). So a Create session keeps the text it recorded,
  even when a later resume passes none. A session the hub didn't create shows the text only on a process started with
  `--system-prompt-snapshot off`, which renders the prompt on every request; a later resume without that flag lacks it
  again.
- **No `~/.claude.json` is needed** (The `~/.claude.json` check, below).

### Lines in

Each input is one JSON line ending in a newline, written whole as one box input. The router checks the size after the
wire's base64 and envelope (the records side's Dispatch, rule 2), so a prompt line is at most about 15 MiB.

| Request | Line | ID in the line |
|---|---|---|
| Initialize | `control_request` `initialize` | `request_id`: the CLI line ID |
| Prompt | `user` message with text and image blocks, `session_id` empty | `uuid`: the CLI line ID |
| Which models it offers, and which one and which effort it uses | `control_request` `list_models` and `get_settings` ([api](api.md), "Models") | `request_id`: the CLI line ID |
| Another model or effort, from its list | `control_request` `set_model` with `model`, `apply_flag_settings` with `settings.effortLevel` | `request_id`: the CLI line ID |
| Interrupt, and Stop now's final interrupt | `control_request` `interrupt`. Stop now's carries `cancel_queued: true` only when the latest committed `system/init` of this process advertised `interrupt_cancel_queued_v1` | `request_id`: the CLI line ID |

**The CLI line ID** is separate from the hub ID and the child input ID. It is a name-based UUID, version 5, in the
namespace `6f7e1d2c-0b5a-4c3e-9d8f-1a2b3c4d5e6f`, of a name built from netstrings (each part as its byte length in
decimal, `:`, the bytes, `,`) of `noclip-claude-line/1`, the box, the source and the key. That encoding has no
ambiguity and no serializer choices. **Golden vectors:**

| Box, source, key | Name | CLI line ID |
|---|---|---|
| `b-0123456789abcdef`, `device:d-1`, `k-1` | `20:noclip-claude-line/1,18:b-0123456789abcdef,10:device:d-1,3:k-1,` | `d2ae018c-2008-5e33-846d-34e9d6734ae1` |
| `b-0123456789abcdef`, `hub`, `init:j-0123456789abcdef` | `20:noclip-claude-line/1,18:b-0123456789abcdef,3:hub,23:init:j-0123456789abcdef,` | `6ecd3fae-aa63-562b-8125-2e95cd4f28f3` |

**Measured:** version 5 UUIDs work as a prompt's `uuid` and as `initialize`'s `request_id`. The adapter gives Hold
the line, its encoding name (`noclip-claude-line/1`) and its exact length including the newline. An Interrupt's line
is built at Dispatch, and Stop now's at Stop, since `cancel_queued` depends on the advertisement then.

### Decoding

`Decode` is a pure function of explicit inputs, so the same inputs always give the same result:

- **The saved checkpoint:** both starting positions, and the decoder state, or version zero when there is none.
- **For version zero,** the job's immutable session from its start record, which the state then carries.
- **The bytes after each starting position,** and an EOF indication per stream.

It returns:

- for each stream, the length of the complete prefix it consumed;
- the observations, each with the absolute exclusive end of its frame, in byte order, with the ordinal of each within
  its frame;
- separately, a **zero-progress fault** for a stream that can't advance: an oversized line starting at the checkpoint,
  or an unusable state. It has no event end; the router records it in `box_stream_ranges` at the last safe position;
- the live items, and the next state.

It knows nothing of what the hub wrote; the router matches observations to assigned inputs (the records side's
Startup and input order). Only complete lines are decoded, so the result doesn't depend on how the bytes were split.
The router can decode a shorter prefix to get the state at any frame boundary, as Observe needs when it ends a batch at
an offending frame.

### Lines out

| Frame | Observations | Forwarded live only |
|---|---|---|
| `control_response` naming an open question | `answer`, with the question's turn, request and tool use IDs; the question is no longer open | |
| Any other `control_response` | `control`: request ID, success or error, and a small summary (below): for `initialize`, the models it offers, the commands it takes, account kind and session state; for `list_models` the same list; for `get_settings`, the model and effort `applied`, and none of the user's settings; for `get_context_usage` nothing, as the state keeps its figures ("How full the context is"); for an Interrupt, the counts of its `cancelled` and `still_queued` lists; for a withdrawal, its `cancelled` boolean. Never the whole body, which grows with the box's skills and plugins | |
| The same reply's `cancelled` and `still_queued` lists | One `listed` per entry, in order: its UUID and which list | |
| `system`/`init`, once per turn | `turn` if it opens one (none open); `session` with its session ID; one `listed` per entry of `user_message_uuids`, in order, with the turn and its ordinal. Its capability flags (such as `msg_lifecycle_v1`, `interrupt_cancel_queued_v1`), model, mode and version go to the state as this process's latest advertisement | |
| `command_lifecycle` | `turn` if a `started` opens one; a `receipt` for every frame, keyed by its `command_uuid` (its `uuid` names the frame), with its state, its `session_id` and the open turn if any | |
| `system`/`background_tasks_changed` | No row: the decoder's state keeps the counts of agents and commands its list holds, and the tasks themselves (api.md §2.9), saved with each commit | `ambient` tasks |
| `system`/`commands_changed` | `commands`: the whole new list, as in the answer to `initialize` | |
| `system`/`task_started` in a turn, with `is_backgrounded: false`, `task_type: local_agent` and no `parent_task_id` | No row: a subagent that the turn waits for, which no list has. It joins the same state until its `task_notification`, a list that has it, or the turn's `result` | Every other one: a list has it, or it's part of a subagent's work |
| `system`/`status` with `permissionMode` | `mode`, display only | Other status frames |
| `conversation_reset` | `reset`, naming the prompt in its `user_message_uuid` | |
| `control_request` `can_use_tool` for a named tool other than `AskUserQuestion` and `ExitPlanMode`, with `requires_user_interaction` absent, `false` or damaged (not `true`); in a turn or between turns | `permission`: request ID, `tool_name` and `decision_reason` (1 KiB). Never an open question: the hub refuses it (below) | |
| Any other `control_request` `can_use_tool` in an open turn | `question`: request ID, tool use ID, `tool_name`, bounded `input` as given (absent stays absent, `null` stays `null`), and `needsUser` only when `requires_user_interaction` is a boolean. One open question per request ID | |
| `control_request` of another subtype, outside a turn, a repeat of an open request, or a `can_use_tool` of `AskUserQuestion`, `ExitPlanMode` or no name whose `requires_user_interaction` is present but not a boolean | `request`: shown, unanswerable; a repeat says `"repeat":true` and leaves the open question as it was, its first tool use ID included | |
| `control_cancel_request` | `withdrawn`, naming the request ID; with its question's turn and tool use ID when it matches an open one | |
| `result` in an open turn | `result`: subtype, stop reason, terminal reason, error flag, and the counts of agents and commands if any run then | Usage and cost |
| `result` before any turn opened in this process | `startup` | |
| `result` with no open turn after one has opened | `orphan`: shown, no turn changes | |
| A complete line that isn't JSON, or a cut line at true EOF | `fault`, with its range: the batch ends there | |
| `stream_event`, `assistant` and `user` frames, the echo of a prompt, task and hook frames | | Yes |
| Anything unrecognised | Counted in the state | Shown as unrecognised (Capabilities) |
| Standard error, as bytes | Byte count; the last 4 KiB in the state as display text, a final line without a newline included | |

- **Refusing.** noclip can't pass a request for permission on yet, and Claude Code asks even in the mode that doesn't:
  for an `ask` rule or a hook in the user's settings, and for its own safety check, from a subagent too, also after the
  turn has ended. The hub answers each `permission` once with a `deny` and words the agent can act on, which Claude Code
  makes the step's result. A `refuse` request is saved before it's written; one the box says it didn't write is sent
  again under a new key, at most five times. A request that was withdrawn gets none. Everything else is left unanswered:
  other kinds of request, and ones whose mark or tool name is damaged. The agent's questions wait for the user.

- **Summaries.** A `control` payload holds `subtype` and `error` from the reply, `session_state`, and:
  - `models` and `commands`: of each entry what the app shows (api.md §2.9, "Models" and "Commands"), in order, as long
    as their encoding fits the room the rest of the observation leaves. `modelsOmitted` and `commandsOmitted` count the
    entries left out: damaged ones, those with a name over 256 bytes, and every one after the first that doesn't fit;
  - `account`: its kind only, `apiProvider`, `apiKeySource`, `tokenSource` and `subscriptionType` (the last
    unmeasured, from a live login); never who it is;
  - `cancelled` and `still_queued`: list lengths, an empty list counted as 0; a withdrawal's `cancelled` as a boolean.

  For the fields a `control` summarizes, and a `receipt`'s `command_uuid`, `state` and `session_id`, a field the
  frame doesn't have is left out, and one present with an unexpected type is named in `invalid`, so absent, empty and
  unreadable values stay apart. A `receipt` carries its `state`, and its `session` when that is a UUID. Other
  observations keep their own rules: a `question` whose `requires_user_interaction` isn't a boolean becomes a
  `request`, and a `result` keeps the defaults its row gives.
- **Bounds.** Every observation is bounded on its fully encoded form, IDs and escaped strings included: 64 KiB, or
  1 MiB for a `question`, which over that bound becomes a small `request`. Long lists become one `listed` per entry,
  never one large observation. **Measured** in review 3: 1,800 queued prompts gave a reply naming all 1,800 (70 KB of
  UUIDs alone), while the next turn's `init` and `result` each listed only 64, the first 63 and the last. A UUID
  missing from a shortened list establishes nothing.
- **What the router does with them.** The records project `session`, `turn`, `question` and `result`. A matched
  successful `control` for the job's `initialize` is one of readiness's facts: Initialize also needs that input
  `written` and the child still eligible, and either fact may come first. An `answer` or a `withdrawn` closes its
  question's display, and says what became of the user's answer.
  A matched `receipt` or `listed` feeds the queue accounting. The rest are recorded with no effect.
- **Refused effects.** A `session` naming the job's own session confirms it, and one with `moved` is where a `/clear`
  leads. Any other one is a refused effect, like a `reset` with another trigger; the router refuses every observation at that frame's end and Suspend records the fault
  `session_change` or `reset`.
- **Measured:** these frames, in the orders described here, on every probe; the installed CLI matched on the fresh-home
  and busy-agent probes. The account kind comes from the `initialize` reply; the capability flags only from
  `system/init`.

### How full the context is

The state keeps it for `context` in [api.md](api.md) §2.9:

- **What it has** is the tokens of the latest request of the main conversation, cached ones included, and of its answer.
  They are in the `assistant` frame's `usage`, and `message_delta` then has the whole answer's. A frame with a
  `parent_tool_use_id` is a subagent's and doesn't count, nor does `result.usage`, which adds up all requests of a turn.
- **Where it is full** Claude Code says only when asked, with `get_context_usage`. With `"detail":"summary"` it doesn't
  have the API count tokens. The hub asks once there is something in the context, and again after what may have changed
  the answer: another model, or a command such as `/model` or `/config`, which its `result` names in `local_command`.
  A setting changed in a file meanwhile is noticed only then. The limit is `autoCompactThreshold`, or `maxTokens` while
  `isAutoCompactEnabled` is false.
- **It is forgotten** with a `compact_boundary` or a `/clear`, and if the answer names another model than before, until
  the next request. An older Claude Code that doesn't know the question shows nothing.

**Measured** with 2.1.332, 2.1.355 and 2.1.358, which did the same, against a stand-in for the API. After an update
these can be checked again:

- The answer to `get_context_usage` takes about 10 ms and has 16 to 30 KB, and no request goes out for it. It has a
  threshold of 167,000 for a window of 200,000, of 267,000 for one of 300,000 that a setting asks for, and of 967,000
  for one of 1,000,000.
- Claude Code compacted before the next request once the last one and its answer had reached the threshold: at 167,602
  and at 983,703, and not at about 964,000. `totalTokens` in the answer, which `/context` shows, leaves the last
  answer out, so it is lower than `used` by that.
- Two of the older models with a window of 200,000 have the threshold too, but Claude Code compacted only once the API
  said that the prompt was too long. They read 100% too early.

### Turns

Claude Code's stream has no turn ID. The adapter keys turns by these rules (**measured** on every probe):

- A turn opens at the first `command_lifecycle` `started`, or `system`/`init`, while none is open, with one `turn`
  observation. Its key is the started prompt's UUID, or the first of `init`'s `user_message_uuids`. With neither it is
  `at:<offset>`, the absolute standard-output position where the opening frame starts: a background task that finishes
  while the agent is idle starts a turn by itself. Turn keys are local to their job.
- Every `started` while a turn is open joins it, and its `receipt` carries the turn key. A prompt sent while a tool runs
  joins that turn; prompts sent during streamed text start together after its result, as one new turn.
- Only a `result` closes a turn; the CLI's `num_turns` is not used. Interrupt ends the open turn with
  `error_during_execution`, and queued prompts start next unless it cancelled them.
- The state remembers whether any turn has opened in this process, so a lone `result` before that is a `startup` and
  one after it is an `orphan`, whatever the records' startup status says.

### Prompts

A prompt's facts stay apart from its turn's: sent, when Settle records `written`; acknowledged, by a `queued`
receipt from the same job; taken, by `started`, which binds it to the turn and session it actually joined; and its
turn ended, by that turn's `result`. Cancellation before or after the start, refusal and discard are prompt facts of
their own (**measured** both orders). With no receipt the app shows only "sent". No delivery, success or safe retry
follows from silence, an echo, an isolated `completed`, or the session file (Principles: Observed facts).

**Whether a prompt may go** is the adapter's judgement on rows the router reads inside Dispatch's transaction, by the
records side's rules 1–4. The adapter's inputs come from the state and the matched observations:

- the latest `system/init` advertisement of this process. `initialize`'s reply lists neither `msg_lifecycle_v1` nor
  `interrupt_cancel_queued_v1` (**measured**), so before the first `init` a prompt goes only when idle with nothing
  outstanding;
- the open turn, if any, and whether it has had its own `init`;
- `receipt`s, and for the serial fallback, the `listed` entries of an `init` with the matching turn's `result`. That
  pair frees the prompt's queue space; it proves no delivery.

`Eligible` (`internal/hub/boxes/claude/eligible.go`) makes this judgement on hub part 7b's `Queue`:
- **What frees a line's space:** a receipt in state `started`, `cancelled`, `refused` or `discarded`; a `listed`
  entry of an Interrupt reply's `cancelled`; or a `user_message_uuids` entry whose own turn has a later result.
  Facts in any order or repeated free a line once.
- **What acknowledges a line:** only a receipt in state `queued`. A `still_queued` entry, an isolated `completed`, or
  a state or list that is missing, empty, of another type or unknown confers nothing.
- **What is an error, never a hold:** a damaged, unsupported or inconsistent checkpoint (state, session or open turn),
  or an event that isn't a receipt or `listed`, isn't a JSON object, or has a payload version other than 1, the form
  `Decode` writes.
- **Cost:** it reads each event once. 10,000 written lines with three events each took about 23 ms a call
  (**measured** on this computer).

**Measured:** three prompts sent back to back were A queued and started, then B and C queued, and only then A's `init`;
three 11 MiB prompts queued during text produced echoes of 11.5, 11.5 and 34.6 MB, the last carrying all three. Those
are why prompts go one at a time before the first `init`, and why the 16 MiB cap exists.

### Questions

A question is a `question` observation with its request and tool use IDs, shown with its bounded input. In the mode that
doesn't ask, AskUserQuestion still asks (**measured**), and a plan question appears only if the model enters plan mode
itself. The agent shows Needs you with Interrupt and Stop now; Interrupt withdraws the question with
`control_cancel_request` and ends the turn (**measured**). The matching `withdrawn` closes the question's display at its
commit, even before the turn's `result`; an Interrupt request alone proves no withdrawal.

**Answering** is one line, a `control_response` with `behavior: "allow"` and an `updatedInput`: the `questions` as they
came, and `answers`, with the text of each question as the key and as its value a label, several joined by a comma, or
the user's own words. In place of `answers`, `response` holds one text as the reply to all of them. **Measured** with
2.1.332 and 2.1.355:

- The harness finds a value only under the question's exact text, so half a character that the model cut in two goes back
  as it came. Under any other text the model is told that the user didn't answer.
- The model gets the values as they are. Own words needn't match an option, and 16 KiB of them arrive whole.
- Claude Code prints an answer that it took, the same line on its standard output, and the turn goes on. For a second
  one, or one that comes after the question was withdrawn, it prints nothing and does nothing.
- **The same line approves a plan that waits** (2.1.332), and the agent leaves plan mode. So the hub chooses the line by
  its own record of the request, which says `AskUserQuestion` or `ExitPlanMode`, exactly. Any other tool, also one that
  Claude Code adds later, gets none. A request for permission is no question, so no answer can name one.

**A plan** is approved with `behavior: "allow"` and its input as it came, or goes back with `behavior: "deny"` and a
`message`, the user's words after a sentence of noclip's that says whose they are. **Measured** with 2.1.332 and 2.1.355:

- Approved, Claude Code goes back by itself to the mode it had before (tried from the one that doesn't ask), and tells
  the model to begin, all in the same turn. No permission rules are needed.
- Sent back, the model gets the `message` as the tool's error, and the agent stays in plan mode: the next plan is a new
  question. A message that waits in the CLI goes on waiting.
- Both are printed as an answer is, and only the first counts. An Interrupt right after an approval ends the turn before
  the model hears of it, with the mode already back.
- **What noclip can't rule out:** Claude Code reads the plan file again as the plan is approved. If something in the box
  changed it since the agent asked, the model is told that this text was approved, and not the one the user read. The
  conversation has both texts, and says so (`Proposal` in [transcript-events.md](transcript-events.md)).
- **Without a plan file there is no text to approve, so the card has none.** The model can put its plan into the call
  instead, but Claude Code goes by the file alone. **Measured** with no file: 2.1.355 turns the call down by itself and
  tells the model to write the file, and the user isn't asked. 2.1.332 asks with an empty input. Approved, the model hears
  only that it may leave plan mode, and Claude Code's own record has no plan. The model's text is in the conversation.
  On the card it would look like what the user approves, and it isn't. The hub could make it so by sending it back as the
  input: 2.1.332 then saves it as the plan file and calls it "edited by user", which the user didn't do.
  With both versions, text in the file wins over other text in the call, and an empty file or an empty call without a
  file asks for the approval of nothing.

### Interrupt, Drain and Stop now

- **Interrupt** is an ordinary input. It takes the write slot ahead of held prompts and keeps the user's intended turn.
  **Measured:** its receipt comes within milliseconds; when idle it is harmless.
- **An Interrupt turns a waiting plan down and leaves the agent in plan mode** (**measured** with 2.1.332 and 2.1.355):
  "go ahead" then brings the next plan. Only the user's approval ends plan mode.
- **Drain** saves a local Stop and closes the input. **Measured:** the CLI finishes its turn and any prompts it already
  queued, then exits; a waiting question is withdrawn and queued work still runs.
- **Stop now** follows the records side's Stop step:
  - **during initialization,** it saves a local Stop and closes, with no interrupt; Initialize never restarts on a
    failed, closing or suspended job;
  - **for a ready, admitted, writable child with a free slot,** it reserves one final interrupt: plain before the
    process's first `system/init`, and with `cancel_queued` once the latest one advertised
    `interrupt_cancel_queued_v1`. **Measured:** with it both queued prompts were `cancelled`, none ran, and the CLI
    exited 1 because its last result was an error;
  - **during recovery or suspension,** it closes and offers cleanup with no new write.

  An agent still there after Stop now is signalled (api.md, agent.stop).

## The contract with the records side

| Step | What the adapter supplies |
|---|---|
| Reserve, Resume | The session ID for Create; the command for Create, Attach or Resume from the saved choices |
| Bind | Nothing |
| Initialize | The `initialize` line and its CLI line ID; Observe's `control` observation for its reply |
| Hold | The prompt line, its encoding name, exact length and CLI line ID |
| Dispatch | Whether the prompt may go, from the rows the router reads; Interrupt's line |
| Settle | Nothing |
| Stop | Stop now's final interrupt line, plain or with `cancel_queued` |
| Observe | `Decode`, and the state at any frame boundary by decoding a shorter prefix |
| Suspend | `fault` observations and zero-progress faults; a `reset` or another session that no `/clear` explains, as refused effects |
| Release, Retire | Whether a turn is open in the saved state |
| History | Nothing |
| Reconnect | Nothing: decoding resumes from the saved checkpoint and state |

**The state,** version 1, at most 64 KiB encoded, in `box_processes.adapter_version` and `adapter_state`: the job's
session; whether a turn has opened; the open turn's key, opening position and whether it has had its `init`; the
latest `init`'s capability flags, model, mode and version (at most 16 KiB together); the open questions (at most 64, one
per request ID, all of the open turn, which isn't saved with them), each its request ID and its tool use ID's bytes,
which JSON writes in base64 so that they can't grow under escaping and must be valid UTF-8 when read back; counts of
unrecognised frames and standard error bytes; the standard error tail (4 KiB). An
unknown version is never read as empty: it suspends the child.

### For the records side

The records side settles round 3's items: the decoder's state alone remembers whether a turn has opened; Dispatch and
Stop read only the latest committed `system/init`; Interrupt's saved turn is intent; a matching `withdrawn` closes the
display; and Reserve refuses every new Attach or Resume in a box while any driver with an unreleased `reset` or
`session_change` fault hasn't ended, even after an empty or accepted registry scan (`box-hub.md`, Reserve; hub part 6b).

### The registry helper

Before Attach or Resume, the hub runs one fixed command in the box through its start issuer: `/bin/bash -c` with a
fixed script (`internal/hub/boxes/claude/registry.go`) and the box home as its only argument. The script fails, which
is an error, unless `head -c N -- FILE | base64 -w0` works on known input, and whenever `base64` later fails. Within
64 KiB, which it counts itself, it prints:
- its own PID domain, formed as the CLI forms `pidDomain`: `linux:`, `/etc/machine-id`, `:`, then the PID
  namespace's link (**measured**: an unreadable machine ID leaves that part empty);
- the folder `~/.claude/sessions`: readable, missing (only when a readable parent's listing lacks it), or unreadable
  (anything else: a link, even to a folder, no permission, an unsearchable parent, a file in its place);
- for each candidate, a regular file named `<pid>.json` with a PID of one to seven digits: if `/proc/<pid>` exists,
  at most 4 KiB of the file (one byte more is detected) and 1 KiB of `/proc/<pid>/stat`; if not, that the PID is
  gone; or that the file is too large, or that its read failed, which leaves it unjudged even if what was read
  parses. Any other `*.json` is reported as odd.

Entries whose `/proc/<pid>` exists come first, in file name order; other lines follow. A line that doesn't fit is
left out, the report says so, and every later line that fits still follows. The hub keeps only the helper's standard
output, in memory, then checks its exit. `runHelper` (`internal/hub/boxes/helper.go`) runs every such helper: it drains
both pipes, saves each position before the box may drop those bytes, and records its exit and forgets it only through
`cleanHelper`, so that can finish the job after a restart at any point. A helper that doesn't end is killed first. An
agent's exit and release go through the records side's Release, and neither cleanup touches the other's process.

- **A holder** is an entry whose `pid` matches its file name, whose `pidDomain` is the helper's, and whose process is
  alive: its `stat` names the same PID, has a state that is one of the kernel's letters and not a zombie (`Z` or `X`),
  and has a start time (field 22) equal to `procStart`, which the CLI writes as a decimal string. Both start times must
  be canonical unsigned 64-bit decimals, so only different numbers mean reuse; any other spelling leaves the entry
  unjudged. Another domain, a gone, zombie or dead process, or a PID reused with another start time holds nothing.
  Each held session is reported once.
- **An incomplete scan** has no error: an unreadable folder, an odd entry, an entry too large, unreadable or not an
  object, a field missing, empty or of another type, a `pidDomain` not in the CLI's form, process facts that can't be
  read or don't match the PID, or a line left out for the bound. Holders already found stay. Any entry whose PID
  exists, held or not, uses space: a holder is left out only if its own line no longer fits, and the scan doesn't
  know the requested session, so it can't put that one first.
- **An error**, never an incomplete scan, is a failed or killed helper, one that doesn't end, a cancelled or
  timed-out scan (30 s), or a report that is cut, oversized or not in its form. Acceptance can't override it.

### While a host agent runs

The user can open its session in a terminal at any time. What the app is told, and what is held back, is in `api.md`
§2.9, "Another program in the session". This is how the hub knows (`internal/hub/boxes/elsewhere.go`,
`claude/holders.go`).

- **It reads the registry itself,** in the user's home, by the helper's rules, but in Go: once a second while a host
  agent runs, for all of them at once, and before each held message, also right as it is written, since it may have
  waited for another write. Only a message that is being written then can still cross with a terminal. **Measured:**
  0.15 ms for 12 entries, where the helper's script alone takes 25 ms and its run several saves. A box isn't looked at.
- **Another program** is there when two live entries name the session. The agent's own is the one that isn't in a
  terminal, and of those the oldest. **Measured** with 2.1.332 and 2.1.355: an entry is there 0.07 s after the start,
  before anyone can type, and follows `/resume` and `/clear`; an agent's subagents have none; `claude -p` and
  `--fork-session` have another session. So none of these is a false alarm. An entry that can't be judged counts for
  nothing, and is logged once, so that a new form of entry never holds messages for good; but one that is being written
  doesn't end what the hub knew. If the whole registry can't be read, or the session's file is gone, what the hub knew
  holds for 10 s more. A terminal's entry without the agent's own counts for nothing either.
- **Not seen:** a program in another PID namespace with the same home, and one that comes and goes within a second.
- **What is lost, measured** with both versions. Nothing by opening the session, though the terminal files a notice of the
  agent's background commands at once. Each row names the one it goes on from (`parentUuid`), so once both sides have
  written, the file has two branches. The page shows both. **A Resume follows one of them:** that of the program that ended
  last in good order, whoever wrote last. It leaves a `last-prompt` row with the place where it stood, and what was added
  after that place counts too. So:
  - Only the terminal wrote, and the agent was at rest, also with a command in the background: after a Stop, Resume knows
    all.
  - The agent was working as the terminal opened, or went on later by itself: Stop and Resume follow the agent's side. The
    terminal's words are gone from it, also if they came last.
  - The agent was killed, or stopped before the terminal ended: Resume follows the terminal's side, and what the agent did
    since is gone from it.
  - Nobody can choose the side: `--resume-session-at` finds only rows of the one that Claude Code follows.
- **`written` or `both`** comes from these branches (`claude/sides.go`). What another program said counts if its row
  has another `entrypoint` than the agent's own entry and is newer than the start of the agent's run. An older branch
  may be one that the user gave up with `/rewind`. A prompt and a message of Claude's are words; a notice, a slash
  command, a tool's result and a subagent's row aren't. If the words go on from the agent's last row and no turn is
  open, only the other program wrote. Else both did. As soon as a row of the agent's goes on from the words, the agent
  knows them. That is all in the file, so the next hub finds it too; of `both` it saves where the words stand, and
  whether the user dismissed them (table `elsewhere_said`). The hub looks until the agent's process is gone, also
  during a Stop.
- **Not noticed:** the words of another `claude -p`, which has the agent's own `entrypoint`, and words that a run lost
  and that ended while no hub was running.

## The session record

- **The file is the conversation record.** A session's transcript is `~/.claude/projects/<folder>/<S>.jsonl` in the
  box home. The hub stores no transcript, only the observations above, including results and stop reasons, which the
  file doesn't hold (**measured**: it has no result rows).
- **Reading it** happens where the agent is, in a box by `noclip-ops` ([boxes.md](boxes.md)), so links in the box home
  resolve inside the box. `claude.Ops` lists all that the hub asks for: a bounded byte range of one file, after the hub
  checks the ID is a UUID. What a box answers is box data, parsed strictly, and never enters the event table. Older hubs
  ran a helper for each read, and a new hub still cleans up one that was left running.
- **The reader needs two more forms** (**measured**). A prompt that joined a turn during a tool call is an `attachment`
  row of type `queued_command`, with the prompt as a block array, its own row UUID, and the prompt's UUID in
  `source_uuid`; the existing reader (`internal/transcript/claude/parse.go`) misses it. Prompts that started together
  after streamed text are one `user` row with the last prompt's UUID and the others in `mergedSendUuids`; the reader
  takes the row but not the extra UUIDs. Review 3 measured a row with 1,799 such aliases.
- **One read** (`claude.ReadRange`) takes at most 32 MiB and one byte of the file from an offset. It opens the file once,
  tells its device, inode and size and the bytes, and reads the bytes again to compare. A rename during the read
  can't mix two files; a rewrite in place, a short body or an extra byte is an error; an append is neither. A box's answer
  can't be longer than the range that was asked for takes in base64, and 4 KiB. A missing
  file is reported only when every place it could be was looked at: a folder that can't be listed or searched, or a
  folder link that doesn't resolve, is an error unless the file is found. Two folders holding different files for one
  session, or a file that isn't regular, is an error. The file found is held before it's opened, so a FIFO or a device
  never is, and another file that takes its name meanwhile isn't read instead. What a box says went wrong isn't repeated
  in the hub's errors. Links out of `projects` are followed, on Host too, also by the check before Resume
  (`HasRecord`). Two things still don't take a file there: the history, and the look at the size of an ended Host
  agent's file, so what a terminal adds to it isn't noticed while a page is open.
- **The window** (`claude.Window`) is the end of the file as one read found it, whole rows only. A refresh replaces it as a
  whole. It reads from the last message shown, or from 1 MiB before the end of the last whole row if that is earlier, so
  what was written in between can't fall out. If that is over 32 MiB, or the file got shorter, it takes the last 1 MiB
  instead, and the last 32 MiB if those show nothing. The first refresh does the same. A missing file, a failed read or
  a file cut short during a refresh is an error, and the old window stands. An emptied file gives an empty window. A
  window says whether the file ends in an unfinished row, so the caller can look again though nothing else happens.
- **A window parses at most 131,072 JSON values,** keys included, or about 2 MiB of text if that is reached first. Both are
  counted from the end, before anything is parsed. A box can write many values in a small file, and each can take over
  500 bytes of the hub's memory. The parser also takes texts apart, into lines or commands. Letters, digits and base64
  don't count, so photos are free.
- **At that limit the window just starts later,** and older pages have the rest. A "too large" notice is shown only when no
  row is, for a row that is over the limit, or over 32 MiB, by itself.
- **What comes before the window** (`older.go`) is read when someone goes back, and not kept: the 1 MiB before the oldest
  row they have, or 4 or 32 MiB if that holds no whole row, with the window's command, parser and limits. It must be the
  same file, and no shorter: else it's an error, and the window is read again.
- **IDs of older rows:** a window's numbering starts at 2^52, and a row before it has its offset plus one. A row that leaves
  the window keeps the ID it had. The view notes that and the offset, 16 bytes, until readers get everything anew, as when
  the file grew by more than a window at once. A live message without a row whose place is among such rows comes with them.
  Each reader also notes the `uid` of every event it was given, so that none comes twice. That is about 100 bytes each,
  by estimate.
- **The turn in progress** comes from live messages. A `claude.View` (`view.go`) keeps the window and an ordered list of
  them. It says nothing about who sent a prompt, whether it was delivered or how a turn ended.
- **A row replaces a live message** of the agent's, or a tool's result, by its ID. **For a prompt the ID is never enough:** the
  row must hold the same content, whole or, for prompts that started together, in the order of `mergedSendUuids`. Texts
  may differ by new lines at their end, and images must be equal. No other block equals another, as noclip sends none in
  a prompt. In doubt a prompt shows twice, so none is lost.
- **Shown twice for a moment:** when several prompts start together, Claude Code echoes all but the last alone, and then all
  in one message. A queued photo that it shrinks stays twice until the session is opened again.
- **Order:** rows go in file order. A live message without a row goes before the rows of all messages seen after it, and
  otherwise last. This relies on Claude Code not repeating old messages on Resume, which `TestViewLive` checks.
- **The agent's text shows as it's written,** one entry for each block, which keeps its `Off` while it grows. The whole block
  then takes its place, and a row replaces it by the message's ID and the block's index. A block that is never finished goes
  when its child begins another message, ends its turn or dies. Message IDs must be unique, so a mock API needs new ones for
  each run. The text of a message whose ID is over 100 bytes shows only once it's finished.
- **Joining partway:** Claude Code writes a message's rows only when all of it is finished. So a view that first sees a message
  after its start shows a notice, `joined-late`, until a row of it is there: "Reconnected partway through this message. The
  rest shows when it's finished."
- **Looking again:** each refresh says whether live messages still wait for a row and whether the file ends inside one.
  Unfinished blocks don't count, as they can't have a row yet.
- **Limits:** a live frame has the window's limit of values, and one ID finds at most 8 live messages. `Held` says about how
  much the live messages take. Nothing in the view limits that. A growing text is parsed each time the view is shown and
  not for each piece, so many pieces of a long text cost little.

**What the hub does with a view:**

- **Start a new view** at a committed move to another session, a refused one too, and after a hub restart. What comes later is another
  conversation.
- **Refresh** when it opens, after each turn, when a live message arrives, and within a long turn whenever `Held` has risen by
  4 MiB since the last refresh. At most one refresh runs and one waits for each view, and they start at least 1 s apart. They
  wait for each other, so one for every message would pile up. Without the refresh at each 4 MiB, a turn longer than the
  window leaves messages waiting for good, and they show twice beside older pages. While a refresh says to look again, repeat it for about two minutes, then stop.
- **Give each process its own `child`,** also after Resume. With an old one, new messages are dropped without a word.
- **Call `Ended`** when a process is gone and all its output was given to `Live`. Otherwise the text it left unfinished, and
  the notice that the rest shows later, stay for good.
- **Limit `Held`, and the refreshes that run at once,** for all views together, and tell the user when a view is over the limit.
  A box can print any number of messages that never get a row. 5 MiB of crafted output takes 432 MiB.
- **Show the view again** after any live `user`, `assistant`, `stream_event` or `result`, not only when `Live` reports a new
  message: a text grew, or something went.
- **Send whole changes:** when a row replaces a live message its `Off` changes, so the old entry goes and the row comes in one
  update. Otherwise the message flickers or shows twice.
- **Send a phone at most 10 updates a second,** each with only the new text: if an entry has the `Off` of one already sent and
  its text begins with what was sent, send the rest, and otherwise all of it. Claude Code passes on every piece of an answer
  by itself, as fast as the API sends them: 4,000 in under 0.1 s from a stub without pauses. For a 7 KiB answer over 5
  seconds, only the new text is about 7 KiB, against about 210 KiB with the whole text in each update and 135 KiB for the
  frames as they come.

## Recovery

- **After a hub restart,** Reconnect settles every outstanding start and input and catches up from the committed
  positions; decoding resumes from the saved checkpoint and state. A waiting question is still shown; receipts for
  prompts written before the restart arrive from the journal. A child still waiting for Initialize gets it only if it
  is eligible after reconciliation. Live items before the committed position are gone; earlier parts of the turn come
  from the session file.
- **After a box restart,** Retire ends every driver of the instance; open turns are unknown and Resume is offered.
  Prompts still held for an ended job show as not sent (History); sending again is a new request.
- **Cut off, and Resume,** as UI preview 1 shows them ([ux.md](ux.md) §4.7): a turn whose driver ended without a
  result shows **Cut off** with the last facts observed. **Resume** is the records side's Resume step: it names
  the latest attempt and the Resume target, runs the registry check first (row 12), and starts `--resume` with the
  saved choices. Only the new job's readiness clears the card; the unknown turn stays unknown, and nothing is replayed.
  If the session has no file (**measured:** a process closed before its first prompt leaves none, and `--resume`
  then fails alone), the failure shows and an explicit fresh Create is offered, with no replay.

## The `~/.claude.json` check

Claude Code's per-user state file isn't copied into a box. **Measured** with the stub and an API key in the
environment, no login token, in fresh homes:

| Home | stream-json: `initialize`, a turn, Bash, a question | The terminal app, `--resume` in bypass mode |
|---|---|---|
| No `~/.claude.json` | Works (both). The CLI writes its own file: first-start time and version, machine and user IDs, migration markers, seen notifications, no projects | A welcome screen, then a failed connection check (the sandbox has no network) |
| Only `{"hasCompletedOnboarding": true}` | Works (both) | Asks to trust the folder, then whether to use the API key, then to accept the bypass-mode warning |

So the driver needs no file, and noclip writes none; onboarding and folder trust stay Claude Code's. Whether a
terminal takeover in an unseeded home completes is not measured. **Still to measure, with a live login,** once the
owner allows it, outside the gate: a box whose home holds only the copied `.credentials.json`, with the adapter's
environment; check `initialize`'s account kind, one short turn, and what the CLI adds to `~/.claude.json`. Keep no
account details.

## Approvals and the default mode

Agents start in the mode that doesn't ask (Approvals). **Measured:** in it Bash ran without a card and AskUserQuestion
still asked; in the default mode a `touch` waited for an approval and a denial left no file. Not asking loses the
chance to refuse an operation before it touches the box's files or uses its copied logins. Asking costs a round trip
per gated operation and unattended waits, and until approvals come, only Interrupt and Stop now for each request.
Neither changes a security promise: processes in one box share its authority, and only a paired user or the hub's
account acts through noclip.

**A folder's own programs run, and nobody is asked.** The hooks in its `.claude/settings.json` and the MCP servers in its
`.mcp.json` run as noclip starts Claude Code, also where its terminal would have asked whether to trust the folder. So
does the `apiKeyHelper` in those settings, and their `env` can send the messages and the login to another address (all
**measured**, 2.1.358). New agent says so of the hooks and MCP servers, for the host (`folderPrograms` in
[api.md](api.md)).

## Box process version 2

The first slice needs none of it. Taking a session over in a terminal needs version 2's terminals, with the session
reserved from the driver's stop through the terminal's whole life. Delivering agents' messages as prompts needs its
messaging socket. A bounded file read would make transcript reads cheaper, but isn't required.

## Parts

Adapter code only, production lines without tests; the budget is three times the happy path. The records
prerequisites are the records side's parts 4b.1–4d, and the router's duties its parts 6a–13b.

| Part | Happy | Budget | Boundary to test | Can start |
|---|---:|---:|---|---|
| 1. Commands, lines and IDs | 90 | 270 | Golden arguments, environment, lines and ID vectors for Create, Attach, Resume, Initialize, prompts, Interrupt and both forms of Stop now's interrupt; each line accepted by the pinned CLI against the stub; the started child's actual environment | Now |
| 2. Framing, faults and state | 80 | 240 | The same bytes split differently give the same observations and state; a restart at a nonzero offset; EOF flags; malformed and cut lines; an oversized first line as a zero-progress fault; standard error without a final newline; encoded bounds; version zero with the job's session; an unknown state version; decoding to a frame boundary | Now |
| 3. Turns, startup and sessions | 90 | 270 | Recorded output: joined and merged prompts, a background turn's `at:<offset>` key across differently sized prefixes, Interrupt with queued prompts, the lone startup error, an orphan result, `/clear` refused for the whole frame, mode reports | Now, from recorded traces |
| 4. Receipts, controls, questions and eligibility | 100 | 300 | Recorded output: receipts by `command_uuid`, `listed` entries with ordinals, cancellations before and after start, controls, questions withdrawn by Interrupt, unanswerable requests; the 1,800-prompt reply as bounded observations; the merged traces with lifecycle frames removed and a restart between `init` and `result`, each prompt's space freed once; the eligibility judgement on the records side's Queue after restart cases | Traces now; eligibility once hub part 7b fixes its rows |
| 5. The registry helper | 70 | 210 | Fixed command, bounded output, entries outside the box's PID domain, dead and reused PIDs, an incomplete scan, a live holder | After hub part 6b |
| 6. Transcript forms | 60 | 180 | `queued_command` rows and merged rows with many aliases, with images; existing goldens unchanged | Now |
| 7a. Transcript ranges | 30 | 90 | Helper ranges match the file; unusual paths and links; the file replaced, rewritten or cut during a read; a damaged report | After hub parts 8a.1 and 8a.2 |
| 7b. The live view | 440 | 900 | Which rows replace which live messages; every arrival order, with restarts and a cut or replaced file; a lagging file; a partial last row; the pinned CLI, with Resume | After 7a |
| 8. Gate traces, drift and the early milestone | tests | — | Fresh homes with and without the minimal file; the pinned CLI's frames, flags and capability names, asserted as observations, not exit codes. The early milestone drives the pinned CLI through the real box client and process, with the stub on the box's loopback and a fresh home: one prompt, streamed text, Interrupt and its observed result, with request counts; after hub part 9b, the hub worker killed and restarted mid-turn against the same store and running box, with one submission and the right outcome | Throughout |

About 580 lines on the happy path, 1,740 budgeted; the largest budget is 300.

## Second slice

Each comes back with its own records change: a login refresh across harnesses, with stable per-file keys before reading; a session picker for a box; mode
changes during a session.

## Open points

- Claude Code's own messaging between its sessions: each live CLI's registry entry names a messaging socket. Whether
  sessions in one box message each other through it, outside noclip's link rules, is not measured. Turns noclip didn't
  start are labelled as such.
- `--allow-account-switch`, listed by the installed CLI and not the pinned one, is never passed. That alone doesn't
  guarantee account continuity.
