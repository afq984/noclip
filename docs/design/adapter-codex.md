# Codex agents

> **Draft, not approved.** The owner decided the access that Codex has on the host (26 December 2026). The rest is the
> team's design. **Measured** marks what was run with the installed Codex 0.177.3 against a stand-in for its provider.

How the hub follows a Codex agent in a box or on the host. One agent is one `codex app-server --stdio`, a child of the
box as Claude Code is, and what [box-hub.md](box-hub.md) says of processes, output, inputs and records holds for it.
The codec is `internal/hub/boxes/codex`, and the hub's side is `internal/hub/boxes/codex.go`.

`offered` in `codecs.go` says which harnesses' agents can be started, resumed and written to. Those of another harness
that a later version left are followed, listed, stopped and recovered, so that one can go back to this one.

**Where they run.** For now only the host can start them (`startsIn`). What the host has comes from the code, not from
its record, which is made once and names Claude Code alone. A start has no mode, and none can take over
a conversation from History yet. Codex keeps no file of a thread that never had a turn, and refuses to resume it
(**measured**, 0.180.0), so such an agent has no Resume.

An agent starts one of the other harness with `noclip-msg start --harness` ([agent-messages.md](agent-messages.md)). Its
start-up text names that only where both can be started.

**Model and effort.** Every process is asked `model/list` in the same write as its thread, and its answer is saved in
`harness_models` for the next agent: a start waits for nothing more. It names what the user picked, or nothing, and then
`config.toml` holds. A model picked without an effort goes with the default that the list has for it, named too, since
Codex would take the effort in `config.toml`, which was set for another model and can turn this one's reasoning off
(measured with 0.177.3). An agent that starts another of its harness passes on the model and the effort that were
picked for it. A Resume names nothing: a thread keeps the model and the effort that it used last, also in a terminal.
**Measured** (0.180.0): `model/list` needs no login and answers in about 1 ms, and `thread/start` doesn't check either
name. The list has no entry for `config.toml`'s model, and doesn't say which ones an account may use.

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
  becomes a `turn/start` as it goes out, as only then is the thread known. One that the box didn't take is held again as
  that line.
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

noclip adds nothing to a turn yet. A message goes out once no turn is open and Codex has answered the prompt before it,
as that one may still begin a turn. A prompt that Codex refuses doesn't hold up the next. What Claude Code makes of a
message that begins with a slash (`/clear`, `/model`) isn't Codex's: it gets the text.

## The conversation

An agent's page has the end of Codex's own file of the thread (its rollout), and after that what Codex is writing. The
hub reads the file itself, on the host. `codex.View` joins the two, and `ReadHistory` reads the pages before.

- **What Codex does is only read in the file.** That has a call before app-server says that it began, and every finished
  item a few milliseconds before or after (**measured**, 0.180.0). So the hub reads it as an item begins or ends, at
  most once a second.
- **What Codex writes, messages and summaries of its reasoning, comes live,** and is shown until the file has it. Both
  have the same ID. A message that the end of the turn or of the process cuts off goes from the page: Codex doesn't keep
  it either (**measured** for an Interrupt).
- **An entry's ID** is made from its row's offset. A live message gets one above all rows that can still come before its
  own, which its row then keeps, and later rows go on from there. A finished command's row takes the ID of its call. So
  an open page rarely has to be sent again as a whole.
- **The user's message** is known by `clientUserMessageId`, which is its line's ID. Codex files it in a row after the
  message's own, and the hub waits for that one before it shows the message.
- **A file that's missing** is only normal before the first turn. After that the page says that it can't be read. A read
  has 5 s.

## In a terminal

`codex resume <session>` goes on with an agent's thread once the agent has ended, and the agent can be resumed after
that. Codex itself lets only one program write to a thread (**measured**, 0.180.0, there and back):

- While the agent runs, the terminal shows the conversation as open in another app, and takes no message.
- The terminal's Codex leaves its work to a daemon, which keeps the thread for about a minute after the user has left.
  Until then a Resume fails, with Codex's words "thread … already has an active writer".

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

On the host Codex is started with `approvalPolicy` `never` and `sandbox` `danger-full-access`: it has the access that
Claude Code has there, and doesn't ask first. It then asks for hardly anything (**measured**, 0.180.0): it declines an MCP
server's question itself, and a command that the model marks `require_escalated`, of which it tells the model that it
can't ask. Its own questions reach noclip only with the feature `default_mode_request_user_input`. In a box it keeps what
its configuration says.

## Going back

A hub that doesn't know Codex agents, one without `agent_starts`, can't open a box that has a live one, and the Claude
Code agents in that box are out of reach until the newer hub is back. Going back that far needs every Codex agent
stopped first.
