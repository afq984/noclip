# Codex agents

> **Draft, not approved.** The owner decided the access that Codex has on the host (26 December 2026). The rest is the
> team's design. **Measured** marks what was run with the installed Codex 0.177.3 against a stand-in for its provider.

How the hub follows a Codex agent in a box or on the host. One agent is one `codex app-server --stdio`, a child of the
box as Claude Code is, and what [box-hub.md](box-hub.md) says of processes, output, inputs and records holds for it.
The codec is `internal/hub/boxes/codex`, and the hub's side is `internal/hub/boxes/codex.go`.

`offered` in `codecs.go` says which harnesses' agents can be started, resumed and written to. Those of another harness
that a later version left are followed, listed, stopped and recovered, so that one can go back to this one.

**Where they run.** On the host, and in a box that has Codex: there with full access and no questions, as Claude Code
does. What the host has comes from the code, not from its record, which is made once and names Claude Code alone. A start
has no mode, and none can take over a conversation from History yet. Codex keeps no file of a thread that never had a
turn, and refuses to resume it (**measured**, 0.180.0), so such an agent has no Resume.

**Its login in a box** is a copy of the host's `~/.codex/auth.json`, made with the box and again when the user asks
([api.md](api.md), Copying logins again). Nothing else of `~/.codex` is copied, and nothing goes back. A login that Codex
keeps somewhere else, as in the keyring (`cli_auth_credentials_store`), isn't found. A start in a box, a Resume too, is
refused with a line that says so if Codex has no login file there and its settings name no other provider, place for the
login or profile (`codex.LoggedOut`). What the hub can't tell it doesn't refuse.
**Measured** with made-up logins against a stand-in for the provider (0.177.3 and 0.180.0 alike; to be checked again after
an update):

- A running agent goes on with the login it began with. Once that is refused it reads the file again, and goes on in the
  same turn with a newer login that it finds there (`rereadsLogin`). So a copy helps from the next message on.
- It doesn't take a login of another account until it is stopped and resumed.
- With such a login, or one that Codex can't renew since another copy has used its refresh token, the turn fails with
  `unauthorized`. That is the login rejection that the app shows (api.md). Without any login, with an API key that isn't
  valid and with a bad key of another provider it is a plain 401, which the hub doesn't tell apart: the conversation then
  has Codex's words alone.

An agent starts one of the other harness with `noclip-api start --harness` ([agent-messages.md](agent-messages.md)). Its
start-up text names that only where both can be started.

**Model and effort.** Every process is asked `model/list` in the same write as its thread, and its answer goes into
`harness_lists` for the next agent ([api.md](api.md), `Box.modelsOf`): a start waits for nothing more. Without network
Codex answers with the list built into it, and doesn't say so. A start names what the user picked, or nothing, and then
`config.toml` holds. A model picked without an effort goes with the default that the list has for it, named too,
since Codex would take the effort in `config.toml`, which was set for another model and can turn this one's reasoning
off (measured with 0.177.3). That can still happen to a model that another agent names before any list is saved. An
agent that starts another of its harness passes on the model and the effort that were picked for it. A Resume names
nothing: a thread keeps the model and the effort that it used last, also in a terminal.
The hub also asks a Codex of its own (api.md, "Asking a harness for its models"). Its server has answered if there is a
`.codex/models_cache.json` then: without network, or with a login that has run out, Codex leaves none (**measured**).
**Measured** (0.180.0): `model/list` needs no login and answers in about 1 ms, and `thread/start` doesn't check either
name. The list has no entry for `config.toml`'s model, and doesn't say which ones an account may use.

**Without its suggestions, for now.** Codex offers the model plugins that the user could install, and for that reads and
parses its whole catalog of plugins for nearly each request: **measured** with 0.180.0 and a catalog of 193 MB, 30
requests took 1.4 GiB and 8 s of CPU, and 100 MiB and 0.5 s without. So an agent starts and resumes with
`--disable tool_suggest`. Plugins that are installed keep working, and the hub refuses an offer to install one anyway.
Codex ends at its start if it's told to turn off a feature it doesn't know (**measured**, 0.177.3 and 0.180.0), and an
update could drop this one. So where the agent runs, `codex.WithoutSuggest` first has that Codex list its features with
this one off, which takes about 10 ms and nothing of the user's. The hub keeps the answer while Codex is the same file
there. If Codex refuses, or can't be asked, the agent starts as it would without this. Listing models runs no turn and
leaves it alone. This goes once Codex keeps the catalog in memory
([openai/codex#68694](https://github.com/openai/codex/issues/68694)).

**Another model in a conversation.** Codex takes one with `turn/start`, for that turn and all later ones, and keeps it
over a Resume and a SIGKILL. While a turn runs it changes nothing: `turn/steer` has no model, and what a `turn/start`
names then holds from the next turn. A model alone keeps the old effort, even one that the new model doesn't list, and
`null` changes nothing. (All **measured**, 0.177.3 and 0.180.0.) So the hub does this, with `turn_models` and
`turnmodels.go`:

- **A pick is saved and Codex asked nothing.** The next message that begins a turn names it, always with both the model
  and the effort. The pick is read as that message is made into its line, so it counts for one on hold too. A message
  that goes into the running turn names nothing: the old model answers it.
- **The effort of a model picked alone** is the one that the user picked last, if the model lists it, then the model's
  default. A model without a default goes on with the effort in use. If it doesn't list that either, the hub refuses the
  pick until it names an effort. The model in use always comes back with the effort in use, so this takes back a pick
  that waits. An effort that was picked with the other model stays the one picked last.
- **A pick is used up** when Codex answers that message with its turn, however the turn ends. Only the pick that the
  message named is: one made since waits on. If Codex declines the message, or the box didn't take it, the pick waits.
- **What is in use** is in Codex's answer to `thread/start` and `thread/resume`; there `null` stands for the model's
  default effort. Later it is what a used pick named. Of an agent that runs since before the hub had `turn_models` it
  isn't known until its next pick or Resume.
- **At a Resume** the answer is compared with the pick that waits and with what was in use. Codex names the pick: it had
  taken it. It names what was in use: the pick waits on. It names anything else: that was set in a terminal and is newer,
  so the pick is dropped. **Limit:** who sets in the terminal just what was in use before can't be told from who set
  nothing, and the pick stays.
- **A change to or from some models** has Codex ask the old one for a summary first, and the new one gets that instead of
  the conversation: with one of the 12 that 0.180.0 lists (**measured**). The list doesn't say which. The page then has
  "Context compacted".

**How full the context is** (`context` in [api.md](api.md) §2.9) Codex says after each step, in
`thread/tokenUsage/updated`: `last.totalTokens`, of the latest request and its answer, and `modelContextWindow`. The
decoder's state keeps the last one of the agent's own thread; a subagent has another. After a turn has begun with another
model or effort it isn't shown until Codex counts again, as Codex doesn't say which model a count is of. Codex doesn't
say where it compacts by itself, so `limit` is the window that it reports. **Measured** with 0.180.0, against a stand-in
for its provider, for each of the 15 models it lists and one that it doesn't know; after an update these can be checked
again:

- It compacted before the next request once the last count was at 94 to 95% of the reported window: not yet at 94.2%, and
  always at 94.8%.
- It counts right after `thread/resume` too, and after a compaction, with an estimate of its own.
- **Limit:** with `model_auto_compact_token_limit` in the user's settings it compacts there and still reports the whole
  window. The app then shows too low a percentage.

## What is saved

- **The start's details** (folder, model, operation and so on) are in `agent_starts`, as `box_starts` has columns for
  Claude Code's alone. Everything reads both through one view of them, `starts`.
- **The start is two steps**, each a request of the hub's that is saved before it is written, and written once:
  - `handshake` (key `handshake:<job>`): `initialize`.
  - `thread` (key `thread:<job>`), once Codex has answered the first: `initialized` and `thread/start` or
    `thread/resume`, in one write, with `model/list` after it, whose answer no step waits for.

  The agent is ready once `thread` is written and answered with success, and the thread's ID is saved. That ID is the
  session: Codex chooses it. A step whose write may not have been made ends the start; it is never written again. Why
  Codex refused a step stands with the last lines that it printed, as why the agent didn't start.
- **A message on hold is its text**, a notice of noclip's too: a JSON string with the line version `noclip-text/1`. It
  becomes a `turn/start` or a `turn/steer` as it goes out, as only then are the thread and the turn known. A `turn/start`
  that the box didn't take is held again as that line, and a `turn/steer`, which is for one turn, as its text. A message
  keeps the line of its `turn/steer` until it's known what became of it.
- **Codex is sent only lines of version `noclip-codex-line/1`.** This is checked where a write is reserved.

## Turns

A turn is open from the answer to the prompt, which names it, or from `turn/started`, whichever comes first, until its
`turn/completed`. The answer is saved as a receipt: `started`, or `refused` with Codex's reason. The end of Codex's
output is no result: a turn that is open then has none.

Codex says a turn's last message before `turn/completed`, which doesn't have it. The decoder keeps the start of it, up to
16 KiB, in its state until the turn ends, for the notice to the agent's starter
([agent-messages.md](agent-messages.md)). A hub that doesn't know of this drops it from the state, and then the notice
has no message.

An Interrupt sends `turn/interrupt`, which names the turn and so ends no other. Stop sends it too if a turn is open, and
closes the input. Codex then exits by itself before it says `turn/completed`, or even answers the interrupt (**measured**
12 times of 12, 0.177.3): its own record of the thread has the turn as interrupted, and noclip's has it without a result.
The answer to an interrupt decides nothing: only `turn/completed` ends the turn.

**A command can outlast its turn.** By default a turn waits about 10 s for one, and no end of a turn ends it, an Interrupt
neither. Codex says when each begins and ends (`item/started`, `item/completed`), also when no turn is open. So the
decoder's state keeps those that run (`background.go`), and from the end of its turn on a command is in the agent's
`background` ([api.md](api.md) §2.9). **Measured** with 0.177.3 and 0.180.0, for models that call commands directly and
for those that write scripts:

- The end always came: of a command that couldn't start, of one that was stopped as it began, after a compaction and with
  another model. Codex keeps 64 at most, and for one more it ends another and says so.
- Except in a review: Codex ends its commands with it and doesn't say so. So the decoder drops them then.
- What a command leaves in the background of its own shell (`&`) ends with it. What detaches itself (`setsid`) goes on,
  and isn't counted.
- No turn begins by itself when a command ends.

They end as Codex stops, though not always if it's killed, and a new process starts with none. A subagent's commands
aren't counted.

Messages go out one at a time and in their order:

- **With no turn open** as a `turn/start`, once Codex has answered the prompt before it, as that one may still begin a
  turn. A prompt that Codex refuses doesn't hold up the next.
- **Between two steps of the open turn** as a `turn/steer`. Once all tools of a step have ended, Codex counts the tokens
  (`thread/tokenUsage/updated`) and asks the model again (**measured** with 0.177.3 and 0.180.0, for one command, two at
  once, a patch and an MCP server's tool). For a message it drops that request and asks once more with it. While the
  model writes, a message would cut its answer off, so it waits for the next step's end or the turn's.

It is between two steps until the model begins a message, a thought or a tool. Codex doesn't say when the model writes
a call, so a message that comes in the middle of one goes in too. That call is dropped and doesn't run, and the model
begins anew with the message (**measured** for a command with 0.177.3 and 0.180.0).

**Commands.** The protocol has no slash commands, but requests that do what some of the terminal's do. All of this is
**measured** with 0.177.3 and 0.180.0. The hub makes them from the first word of a message of the user's
(`internal/hub/boxes/codex/commands.go`); what another agent sends never begins with one.

- **`/compact`** is `thread/compact/start`, a turn of its own. The answer is empty and names no turn, and Codex takes no
  words with it, so the hub refuses a message that has some (`takes_no_words`). It's taken when a turn begins whose first
  item is `contextCompaction`, or that ends without an item, and that no other request began: two in a row have a turn each.
- **`/review`** is `review/start`, also a turn of its own: with words a `custom` target with them, else
  `uncommittedChanges`. Codex then begins a second turn within it, in the same thread, whose end it never tells. An
  Interrupt has to name that inner turn: Codex refuses the outer one's name. Until Codex has named it, the hub waits up to
  1 s and then answers `busy`. Any other turn that begins meanwhile is still a conflict, and suspends the agent.
- **Both break off an open turn**, so they wait for its end, and Codex refuses each message while they run, so all that
  comes later waits too. The hub keeps which turns they began (`codex_commands`): the file doesn't say it.
- **A skill** goes along with the message as a second input, `{type: "skill", name, path}`, into the open turn as well.
  If its file is gone, Codex says nothing and takes the text alone. So the hub looks the name up as the message goes, and
  refuses one whose skill has gone (`skill_gone`). The name decides: a skill whose file moved is used from there.
  What a message is was settled when it was held, or by the first list after that (`noclip-codex-skill/1`, or plain text):
  one that named a skill never goes as text alone, and a word that named none isn't one later.
- **The list** is `skills/list`, asked for before the thread, and again at each `skills/changed`. Until it's there, a message
  that may name a skill waits. The question's ID has the number of changes before it, so an answer from before the last one
  counts for nothing. A Codex that answers with an error is asked three times. Then none of its skills is used until the
  next change, as Codex would say nothing of one that's gone. The hub keeps the names of skills
  that went, the last 5,000 of an agent: a draft that was open meanwhile can still name one, which is then refused, not sent
  as text. All this is in `codex_lists`, not in `agent_commands`: a hub from before this would offer the commands there, and
  send them as text.
- **A held message** that begins as a command has a line version of its own (`noclip-codex-slash/1` or `noclip-codex-skill/1`). A hub from before this
  doesn't know it: it leaves the message on hold, and those behind it, until the user takes it back.
- **Going back a version while a command is under way:** the older hub doesn't know the answer, so all that's sent later
  waits, also after the turn, and in a review the inner turn is a conflict that suspends the agent. Stop and Resume help:
  the command is then "unconfirmed", and what waited says it wasn't sent (tried with the hub of 2026-12-28).
  Nothing in the app says so. The user has to stop the agent, resume it, and send the unsent messages again by hand.
- **In the file** a compact is a `compacted` row, also one of Codex's own, with the last turn's ID. Its summary is filed as
  if the agent had said it, with `compaction_output`, and isn't shown. One that failed leaves only the end of its turn, so
  the hub shows the command above that. A review is `EnteredReviewMode` with what was asked. The reviewer works in a thread
  of its own, with its own file.
- **Left out:** `/clear` and `/new` need another thread in the same process. A goal has Codex go on by itself without end
  (74 turns in 2.5 s with a model that answers at once). A shell command runs outside the sandbox. The names that only the
  terminal has are in `TerminalOnly`, from the menu of 0.180.0.

**Accepted isn't taken.** Codex answers a `turn/steer` at once and takes the message as it asks the model again, which it
says by beginning an item with the message's `clientId`. With an Interrupt in between it often never does (**measured**,
31 of 60 with 0.177.3 and 72 of 200 with 0.180.0), and then the model hasn't seen it. So:

- **Taken** is the receipt `started`.
- **Refused, or not taken by the turn's end,** is the event `untaken`. The message goes back on hold in its place, so no
  later one overtakes it, and is the next prompt. No turn is tried twice.
- **The process ends before Codex says either,** as at a Stop. Then the file of the thread decides (`codex.Took`): it
  has the message exactly if the thread goes on with it (**measured** 80 times, 0.180.0). A process that is killed may
  not have named it yet (15 of 220 times), and then its words in that turn say it. Only if the file can't be read or
  doesn't have the turn is the message "unconfirmed". So is each one whose box ended before that, as its file is then out
  of reach. It's never sent again.

Nothing goes into a turn once an Interrupt of it is saved. What Codex does take before a turn completes, it answers
(**measured** 233 times with 0.180.0 and 189 times with 0.177.3, around the turn's end and in a Stop hook).

## The conversation

An agent's page has the end of Codex's own file of the thread (its rollout), and after that what Codex is writing.
`codex.View` joins the two, and a `History` reads the pages before.

- **The file is read where the agent is,** in a box by `noclip-ops` ([boxes.md](boxes.md)). `codex.Ops` lists all that the
  hub does in a home with a Codex. What comes back is the rows that show something, as they are in the file, and the hub
  parses them on Host and for a box alike. So a box can say no more than its file could, and nothing that is the hub's
  own of a message, as who sent it. Their order, size and number are checked too.

- **What Codex does is only read in the file.** That has a call before app-server says that it began, and every finished
  item a few milliseconds before or after (**measured**, 0.180.0). So the hub reads it as an item begins or ends, at
  most once a second.
- **What Codex writes, messages and summaries of its reasoning, comes live,** and is shown until the file has it. Both
  have the same ID.
- **A message cut off** by the end of the turn or of the process, or by a message put into the turn, isn't in the file,
  and Codex doesn't remember it (**measured**, 0.177.3 and 0.180.0, for an Interrupt, `turn/steer` and a lost
  connection). The View keeps what there is of it, marked as cut off, as long as someone has the conversation open and
  30 s more, or until the hub loses its connection to the box. It's saved nowhere. It stands before the first row after
  its turn's prompt that ends the turn, or that is the user's next message. A half-written thought goes, and so does a
  message whose beginning the hub missed.
- **After a lost connection** Codex begins the message anew under another ID, and never ends the first one
  (**measured**). So what's unfinished goes from the page as the next message or thought begins.
- **An entry's ID** is made from its row's offset. A live message gets one above all rows that can still come before its
  own, which its row then keeps, and later rows go on from there. A finished command's row takes the ID of its call. So
  an open page rarely has to be sent again as a whole.
- **The user's message** is known by `clientUserMessageId`, which is its line's ID. Codex files it in a row after the
  message's own, and the hub waits for that one before it shows the message. What Codex writes in answer is held as long,
  or it would stand above the message, which the app still has on its way. It's held for 2 s at most, from when there
  is an answer to show, as a hidden answer is worse than a misplaced one. A turn that's over holds nothing back.
- **A file that's missing** is only normal before the first turn. After that the page says that it can't be read. A read
  has 5 s.

## In a terminal

`codex resume <session>` goes on with an agent's thread once the agent has ended, and the agent can be resumed after
that. Codex itself lets only one program write to a thread (**measured**, 0.180.0, there and back):

- While the agent runs, the terminal shows the conversation as open in another app, and takes no message.
- The terminal's Codex leaves its work to a daemon, which keeps the thread for about a minute after the user has left.
  Until then a Resume fails with "thread … already has an active writer". The adapter knows that error, and the app says
  that Codex still has the conversation open, with Codex's words under Show original. Nothing resumes it by itself.

## What Codex asks

noclip can't pass a request of Codex's on yet, so it refuses each at once with the error -32601, and the turn goes on
(**measured** for a command's approval).
That goes for every method, in a turn or in none, for a subagent, and before the agent is ready. A request that Codex
has settled itself (`serverRequest/resolved`) gets nothing. The records say what is still owed, so the next hub goes on.

The user sees each one in the conversation, with what was asked, as a notice `refused`
([transcript-events.md](transcript-events.md)). Codex's file doesn't have most of them, so the decoder saves the words with
the request, up to 16 KiB, and where it stands: at the call that asked, or else after the last thing that the file had by
then. `withAsked` puts it into that row's entry. A question takes the place of its call, whose words are the same. A
request from before anything of the conversation, which none of the known ones is, isn't shown.

Codex is started with `approvalPolicy` `never` and `sandbox` `danger-full-access`: it has the access that Claude Code has
in the same place, and doesn't ask first. A box is itself the boundary. It then asks for hardly anything (**measured**,
0.180.0): it declines an MCP server's question itself, and a command that the model marks `require_escalated`, of which
it tells the model that it can't ask. Its own questions reach noclip only with the feature `default_mode_request_user_input`.

**Folder settings.** New and resumed agents use the folder’s Codex settings, including its
MCP servers. New agent gives the same warning as for Claude Code and Antigravity. The hub passes
a process-only `-c projects=…` entry for the Git root, or for the working folder outside Git. It
leaves trust to Codex if the user marked the folder or any ancestor untrusted. For linked
worktrees this check also covers the common Git directory and its parent. A submodule or
repository with a separate Git directory has no `commondir` and uses its own working root.
The hub also defers to Codex if it cannot resolve the Git paths or read the settings reliably. The hub never saves project trust. A `thread/start` with `cwd` and
write access can make Codex save it, so the process starts in the folder and that request omits
`cwd`. A `thread/resume` names the folder and saves nothing. Tested on 0.177.3 and 0.180.0 with
`TestRealCodexUntrusted` and `TestInstalledCodexUntrusted`. Older `leftOut` records stay in the
journal and no longer add a terminal command to the conversation.

Codex 0.180.0 silently skips new or changed folder hooks until the user approves them in
Codex’s terminal. Approved hooks run on both start and resume.

## Going back

A hub that doesn't know Codex agents, one without `agent_starts`, can't open a box that has a live one, and the Claude
Code agents in that box are out of reach until the newer hub is back. Going back that far needs every Codex agent
stopped first.

A hub that knows Codex agents and no `turn/steer` goes on with them. It can take over between Codex's answer to one and
the taking: usually some milliseconds, or as long as the model's server takes to begin its answer. Codex still takes the
message, once, but that hub doesn't see it. It holds what is sent to the agent later, and at a Stop of the agent it says
"unconfirmed" of the first message and "Not sent" of the held ones. After a Resume the user sends those again. The newer
hub also holds them until the Stop, but finds the first one in Codex's file. (**Tried** with 0.180.0.)

A hub that names the folder in `thread/start` has Codex trust it with each new agent. noclip leaves what is saved so in
Codex's settings: it can't tell that from what the user trusted. The thread itself is the same for either hub.

A hub that doesn't count the commands that outlast their turn drops them from the state as Codex next writes. The newer
hub then counts only those that begin under it.

A hub without `turn_models` names no model in a message, so a pick that waits isn't used until the newer hub is back. One
that was used is Codex's own by then, and stays. (**Tried** with 0.180.0, with agents at work each way.)
