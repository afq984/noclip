# Antigravity ACP over stdio

One process speaks for one session. The caller saves the line before writing it once.
Use the successful initialize control payload as `Capabilities` for `SessionLine`.
Supply the expected session in `adapter.Input.Session` from the first read on resume.
A successful open yields a session observation followed by the correlated control.
The session observation has the `model` and the `effort` in use. A "models" one before it
has the list, with each model once and its efforts. `ModelLine` changes the model from the
next turn on. Save its line as any other, and hold the next prompt until its control.

The hub opens a turn at the prompt write using the line UUID. There is no receipt.
Match a result to that UUID before closing the turn. An RPC error fails the turn.
Results preserve the exact stop reason. `end_turn` reports completed, `cancelled`
reports interrupted, and `max_tokens`, `max_turn_requests` and `refusal` report failed.
A turn that an error stopped also has `end_turn`, and says the error only as its last
message, in one chunk of the form `\n⚠ …\n`: it reports failed, with those words.
An error that it tries again after, `API error (attempt …`, stops nothing. 1.6.4 only writes
those to its file, and says none.
An unfamiliar reason suspends dispatch.
EOF leaves an unanswered prompt unresolved.
`ask_question` ends the turn, and the next prompt is the answer, whatever it says.
A result's `question` is the call that is still open. The updates of the call say so:
`pending` until the next prompt, then `completed`. A new process has none open.
`Said` has the last message before each result, or the question's choices.
A failed result has `error`, in noclip's words where the protocol gives only a reason.

A prompt written mid-turn takes over at the next invocation. ACP answers the
earlier prompt immediately with `end_turn`, even while a tool or text stream
continues. The hub records that reply as delivery evidence. Only the newest
prompt's result counts a completion, settles waits and can notify the starter.
The same ordering is possible if the earlier prompt completed just before the
steer arrived. The hub groups the two if the steer was saved before the
earlier result was read. Text before that result cannot distinguish the cases.

A cancel names the entire session. Send it at most once while
the prompt is open. After its `cancelled` reply, the next prompt can proceed
(100 of 100 immediate follow-ups worked with the 1.6.4 stub setup). After any
other end, hold further dispatch for recovery. A late cancel can hit the next
prompt. No safe delay was established. Never resend an uncertain input.

## Reading between turns

Keep draining stdout through EOF. Live frames retain their original JSON and byte
offset. Decode `params` of `session/update` into `SessionUpdate`.

- Use `messageId` to reread the step. Keep `agent_thought_chunk`
  separate from `agent_message_chunk` even on the same step. Show a chunk without
  an ID on its own at the end, except for the printed options just after
  `ask_question`. The question itself shows them. No update belongs to
  a turn by arrival time.
- Join `tool_call` and `tool_call_update` by `toolCallId`. A daemon may finish and
  cause more text after the prompt result, with no second result.
- Usage, command lists, config options, titles and user echoes stay live as known
  updates. Skip them in the conversation. Other updates, non-text chunks,
  malformed display updates and unfamiliar notifications stay live with
  `Unrecognized` set. Show one notice per kind. They settle nothing.
- Every server request yields a permission observation for immediate refusal.
  Preserve the JSON type of `Question` when calling `RefuseLine`. The observation
  keeps the method and params within 16 KiB. Oversized params become a text
  prefix in `paramsPreview`. RPC errors keep up to 4 KiB of `data`, using
  `dataPreview` for a text prefix when the value exceeds that limit.
  Unfamiliar requests also have `Unrecognized` set on their live frame.
- Foreign sessions get no live frames. Their requests still require refusal
  and carry `foreign: true` in the saved payload.
  Ignore session updates without a matching session ID.
  Replies to unfamiliar client methods become control observations.
  Broken JSON, invalid envelopes, malformed replies or request IDs and truncated
  lines yield suspending faults. Oversized lines and invalid
  decoder state stop the reader at the last usable checkpoint.

## Conversation reader

A `Source` says where the conversation is. On the host its file is read directly, as a
`Stored`. In a box `noclip-ops` does that, for each batch of rows (`Ops`), and the hub
works out what is in them, as for the host's. It checks the order, range and number of
the rows, as a box can answer anything.

Make a `NewReader` for one session and process. Set `Source.Running` even
between prompts. Drive the reader on one goroutine, away from writes and
Stop. Call `Refresh` initially, then at `NextRead` when nonzero. Recheck
the timer after `Live`, `Result`, `Ended` and earlier pages. Give it the
committed live frames in order, the prompt result separately and `Ended`
after draining the process. `Refresh` returns changes for `conv.Pages.Take`.
Use `Before` and `Entry` for earlier pages and text fetches in that generation.

The SQLite step supplies the text and status. A keyed chunk wakes the
reader even after a result. Antigravity asks the model again after some errors, up to
eight times in two and a half minutes, with a row for each. Those are `error` notices, and
the one that ends the turn is `failed`. Reads are at least 100 ms apart. Unfinished
steps get another look every half second for up to two minutes without
new frames. Each read has a five-second deadline. Transactions copy at
most 64 steps, stopping after 4 MiB. A row over 8 MiB gets a notice.

For a conversation that no process of the hub's has, as an old one in History, set
`Source.Others`. Call `InUse` with what `Stored.File` says before each `Refresh`, and
`Refresh` when the file changed too. `Stored.Head` gives its title and folder without a
reader. A subagent has a conversation of its own, in the same folder. The first step there is
its task, a message of type 101 as Antigravity's own are, and none is the user's (type 14):
seen with 1.6.4 and a stand-in for the model.

Compare stdout with steps until the first successful check. Defer comparison
only while a step is being written. Retry a failed read quietly.
After repeated failures, an unreadable row or a mismatch,
show live text below its row with a notice. A later match removes both
by refreshing the page. A tool update or exit revisits an unfinished
command even after polling stops. `Held` lets
the hub count this and standalone updates against its live memory limit.
A new reader after restart starts from SQLite. Supplements aren't kept: once no
page is open, or after a restart or a Resume, only what the file has is shown.

Pass a prompt line and evidence from its own stdout to `Source.Resolve`
on first output and recheck it at the result. Supply confirmed links
in `Reader.Links` by user step, removing a link on an ambiguous result.
Walk back from the output in at most 32 batches, matching the turn ID.
For numbered output also check the following 63 steps for overlap.
A missing or ambiguous prompt stays unnamed. The hub maps line IDs
to senders. It does all this in `boxes/agylinks.go`, for the eight prompts written last, with
each new step or call until the row is found, at the result, and after a restart. `End`, read
just before a prompt is written, is below its row, whatever late output leads to.
A turn can end with nothing that leads to its prompt: an error, or an Interrupt before the
first word. Its prompt is then the only user step after that `End` and not after the next
prompt's, if it has the words that were sent. Consecutive steers can share
one file position. Their rows must match the written group in order and
content. `Prompts` gives these steps.

In the hub, `boxes/agyview.go` has one reader for each run. Frames wait there for the
next read, so nothing waits for the file. Every page is served from a copy of the last
4 MiB of steps. `views.go` reads as `NextRead` asks, after each change of the agent's record
(a prompt's result is one), and every two seconds while someone looks. If too many frames
wait or some are dropped, a new reader starts from the file.

## Recordings

`testdata` contains selected lines from 1.6.4 with a scripted loopback provider,
dummy key, isolated network and disposable home. `>` marks input and `<` output.
IDs are normalized, keys sorted and catalogs, command lists, unrelated capabilities
and most usage data omitted. Replay needs no executable, login or network.

- `new` and `resume` used the Bazel archive. The first used skip with a matching
  ask rule, refused the request, printed question choices and cancelled a stream.
  The second was killed during its final answer.
- `move`, `late` and `daemon` start after session opening. They show overlapping
  prompts, a late cancel and a background completion. They record experiments,
  including writes the hub must avoid.

The SQL fixtures are reduced 1.6.4 snapshots from the same isolated setup.
Each test creates a fresh database with SQLite. The schema keeps the two
tables the reader uses. The steps keep the observed field numbers and
values for display, with replacement IDs. Omitted fields include model
context, settings, timestamps, paths, usage and stack traces.
