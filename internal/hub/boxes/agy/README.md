# Antigravity ACP over stdio

One process speaks for one session. The caller saves the line before writing it once.
Use the successful initialize control payload as `Capabilities` for `SessionLine`.
Supply the expected session in `adapter.Input.Session` from the first read on resume.
A successful open yields a session observation followed by the correlated control.

The hub opens a turn at the prompt write using the line UUID. There is no receipt.
Match a result to that UUID before closing the turn. An RPC error fails the turn.
Results preserve the exact stop reason. `end_turn` reports completed, `cancelled`
reports interrupted, and `max_tokens`, `max_turn_requests` and `refusal` report failed.
Completed describes the protocol turn. A provider failure can appear only in a
message chunk followed by `end_turn`. An unfamiliar reason suspends dispatch.
EOF leaves an unanswered prompt unresolved.

Serialize prompts. A cancel names the entire session. A late cancel can hit the next
prompt. If a cancel races a normal end, hold further dispatch for recovery. No safe
delay was established. Never resend an uncertain input.

## Reading between turns

Keep draining stdout through EOF. Live frames retain their original JSON and byte
offset. Decode `params` of `session/update` into `SessionUpdate`.

- Append text by session, `Live.Type` and `messageId`. Keep `agent_thought_chunk`
  separate from `agent_message_chunk` even on the same step. Show a chunk without
  an ID on its own. No update belongs to a turn by arrival time.
- Join `tool_call` and `tool_call_update` by `toolCallId`. A daemon may finish and
  cause more text after the prompt result, with no second result.
- Other updates (including user echoes, usage and commands), non-text chunks,
  malformed display updates and unfamiliar notifications stay live with
  `Unrecognized` set. They settle nothing.
- Every server request yields a permission observation for immediate refusal.
  Preserve the JSON type of `Question` when calling `RefuseLine`. The observation
  keeps the method and params, including any tool, arguments and options.
  Unfamiliar requests also have `Unrecognized` set on their live frame.
- Foreign sessions get no live frames. Their requests still require refusal.
  Ignore session updates without a matching session ID.
  Replies to unfamiliar client methods become control observations.
  Broken JSON, invalid envelopes, malformed replies or request IDs and truncated
  lines yield suspending faults. Oversized lines and invalid
  decoder state stop the reader at the last usable checkpoint.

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
