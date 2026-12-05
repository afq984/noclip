# Agent channel: Antigravity CLI

This extends the agent channel (`channel.md`, `channel-v2.md`) to the Antigravity CLI (`agy` or
`antigravity`),
pinned at 1.5.13 (`agy_cli_linux_amd64` in `MODULE.bazel`). The measurements come from
`//cmd/noclip:real_agent_agy_spike_test`. Each is cited as [m Gn], after the test
`TestRealAgyGn…`, and was taken with a stub Gemini API, a temporary home and loopback only.

## 0. Decisions

The principles of channel-v2 §0 hold unchanged: the channel never types into a pane or reads its
screen, herdr is used only for agent identity, and delivery happens only through hooks and pulls.

- **A1. Scope.** agy joins the agent channel as Codex did in channel-v2 §1–§3:
  - attribution, hooks and doorbells;
  - `noclip msg` and `noclip whoami`;
  - managed agents, waits that end early, and the headless hub.
- **A2. Not in this step:**
  - chat with the owner, which needs an agy transcript in the client (channel-v2 §6.7);
  - exact approvals and questions (channel-v2 §5);
  - transcript rendering.

  `Agent.chat` is unavailable for agy, with reason `agy_chat`. §7 lists what the measurements give
  that later work.
- **A3. Doorbells** use three hooks, which share channel-v2 §1.4's single ring state:
  - **SessionStart**, at the first turn;
  - **PreInvocation**, before every model call, which covers both the turn start and the point
    after tool results;
  - **Stop**, as the backstop.
- **A4. No idle wake.** As with embedded Codex, a message to an idle agy waits for its next turn
  (§4).
- **A5. `agy --sandbox` has no channel.** Commands in its terminal sandbox can't see the agent
  socket [m G3]. The coordinator detects the flag, and the hub refuses agy's hooks and sends to it
  with `sandbox_blocked` (§1.3).

## 1. Attribution

### 1.1 Anchors
This changes channel.md §3.1, step 2. For a pane whose herdr agent is `agy` [m G1], take the
foreground processes whose `argv0` basename and Linux process comm are each `agy` or `antigravity`.
The subcommand is the first positional argument before `--`, skipping values of the global flags
listed by Antigravity 1.5.13's `--help`. Exclude these subcommands:
- `acp`, `agent`, `agents`, `changelog`, `help`, `install`, `mcp`;
- `mic-serve`, `models`, `plugin`, `plugins`, `remote-control`, `update`.

Of the rest, take the oldest, recorded with `kind:"agy"`.

The attribution kinds become `claude`, `codex` and `agy`. Every other herdr kind stays unanchored.

### 1.2 Measured chains and the walk
**Chains** [m G2, G3]:
- **Hooks:** `hook → agy`, a direct child with no shell or backend process in between, for the
  whole session.
- **Shell commands from `run_command`:** `peer → agy` or `peer → sh → agy`. A shell may exec its
  final command, which accounts for the direct cases in the measurements.

**The walk:** `nested_agent` also matches a hop whose `argv0` or exe basename is `agy` or
`antigravity`. An ordinary shell between the peer and its anchor is allowed.

### 1.3 The sandbox
**What was measured** [m G3]: under `--sandbox`, the following happen.
- The command sees an empty `XDG_RUNTIME_DIR`.
- `connect` to the socket's real path fails with `ENOENT`.
- The command's ancestry is `peer → exe (argv0 agy) → agy --sandbox`. The `exe` hop is PID 1 inside
  the sandbox.

**Mode detection:** the coordinator looks for `--sandbox` or `--sandbox=<bool>` before `--`.
It reads `enableTerminalSandbox` from the inline JSON or file passed to `--settings`, then from the
anchor's `$HOME/.gemini/antigravity-cli/settings.json` [m Y6] when the session setting is absent.
An enabled sandbox flag takes precedence. A false flag leaves the settings in effect. An unreadable
or invalid session override leaves the mode unknown. An absent global file or a valid file with the
setting off gives `"plain"`. An unreadable process environment, missing HOME, or unreadable or invalid settings
leaves the mode unknown (`""`). Hooks are refused at hello and sends are refused with
`agy_mode_unknown` (retryable, exit 75) while mode is unknown. Stop auto-replies require a confirmed
plain recipient. Whether `~/.gemini/config/projects/` can override this key is unverified. If a
project override enables the sandbox, the hooks may ring while commands still fail with the hint.

**What sandbox mode refuses:**
- Hooks are refused at `hello`: exit 0, no output.
- Sends to the agent are refused with `sandbox_blocked`.
- `Agent.chat` reports the reason `sandbox_blocked` once A2 is lifted.

**The CLI:** the sandbox init has `comm=exe` and `argv0` basename `agy` or `antigravity` [m G3, Y6].
The CLI checks `/proc/1/comm` and `/proc/1/cmdline`, including from a nested shell. When
it can't find the socket there, it exits 3 with `sandbox_blocked: the Antigravity terminal sandbox
hides the noclip socket; start agy without --sandbox and with enableTerminalSandbox off`, and
doesn't retry.
Elsewhere, a missing socket keeps its current error.

**Hooks** run outside the terminal sandbox [m Y6]. The hook can reach the coordinator, where
the attributed sandbox mode causes the hello refusal.

## 2. Hooks

`<L> hook agy <Event>` handles SessionStart, PreInvocation and Stop under channel.md §6.2's rules:
- exit at once without `HERDR_PANE_ID`;
- read stdin up to 1 MiB, within the event's budget;
- on any problem, exit 0 without output.

The frame is `hello{client:"hook", v:2, agent:"agy"}`. The hub refuses it with `bad_request` unless
the attributed kind is `agy`.

### 2.1 Input
agy's hook stdin is camelCase [m G2].
- **The session id** is `conversationId`. It equals `ANTIGRAVITY_CONVERSATION_ID` and the basename
  of the conversation's `.db` file [m G4].
- **Forwarded:** `conversationId`, `invocationNum`, `executionNum`, `fullyIdle`,
  `terminationReason`, and `compact`.
  - `compact` is a boolean the hook client computes as `lastUserInput == "/compact"` on
    PreInvocation.
- **Never forwarded:** `lastUserInput`, `cwd`, `workspacePaths`, `transcriptPath`,
  `artifactDirectoryPath`, `toolCall`, or the model name.

### 2.2 Events
- **SessionStart** runs with the first turn, not at launch, and carries no `source` field [m G2,
  G4].
  - It binds `{session, agentPid, agentStart}` as in v1.
  - `/new` and `/clear` each start a new conversation in the same TUI process. The next prompt
    fires SessionStart, PreInvocation (invocation zero), and Stop with a new conversation ID
    [m G11].
  - It prints the channel.md §6.2 context lines, plus the doorbell when unread messages exist, as
    `{"injectSteps":[{"systemMessage":{"systemMessage":"<text>"}}]}` [m G6].
  - Budget: 2 s.
- **PreInvocation** runs before every model call [m G2].
  - `invocationNum: 0` starts a turn. Later values follow tool results in the same turn.
  - It binds the session too if the agent has none. This covers a hub restart and a conversation
    that resumes without SessionStart. The test with `--conversation` found no SessionStart on
    TUI resume [m Resume], as with print mode [m G4]. TUI resume with `--continue` is unverified.
  - At invocation zero it also binds a changed conversation ID from the same process if
    SessionStart missed delivery.
  - It rings with the same `injectSteps` output.
    - On the first call, the text is a separate user-role item after the prompt [m G6].
    - On a later call, it is appended to the preceding tool result [m G10].
  - With `compact:true` it clears the last rung set and prints nothing (§3).
  - Budget: 2 s at invocation zero and 500 ms later. Stdin is read within the first 500 ms.
    The connection budget is 200 ms.
- **Stop** rings with `{"decision":"continue","reason":"<doorbell>"}` [m G5].
  - A **fresh Stop** is one with `executionNum: 0`.
  - It binds the session if the agent has no binding.
  - Budget: 2 s.

**What the model sees:** agy wraps both outputs in "The following is a <SYSTEM_MESSAGE> not
actually sent by the user…" and stores them as system steps (type 101). The TUI doesn't show them
[m G5, G6]. The doorbell text is unchanged.

**Not used:**
- **PostToolUse:** it can't add context [m G6].
- **PostInvocation:** PreInvocation covers the same point.
- **PreToolUse:** it belongs to later approvals work (§7).
- **`injectSteps` `userMessage`:** it renders in the TUI as if the owner typed it [m G6], which
  breaks N6 (doorbells are notices, not prompts).

## 3. Ring rules

channel-v2 §1.4 applies, with these agy readings:
- **The turn** advances at a PreInvocation with `invocationNum: 0`.
- **The cap:** `stop_rings_per_turn` (4) counts Stops per session, and a Stop with
  `executionNum: 0` resets it.
  - agy's `continuationActive` stayed false across continuations [m G5], so it can't play the role
    of `stop_hook_active`.
  - agy's own cap of 10 continuations [m G5] lies above ours.
- **SessionStart and PreInvocation in one first turn:** both run before the first model call [m
  G2]. Whichever writes its frame first records the ring, and the other sees the same set and stays
  silent.
- **Compaction:**
  - **`/compact`:** its PreInvocation has `compact:true` [m G8]. It clears the last rung set.
    PreInvocation and Stop are silent for the compact command, and the set rings again at the next
    turn's PreInvocation [m Y8]. Stop clears the compaction marker and also recognizes compaction
    from `terminationReason: "TERMINAL_CUSTOM_HOOK"` [m G8] if PreInvocation did not reach the hub.
  - **Automatic compaction** has no dedicated hook or hook marker [m G8, Y8]. A model response
    reporting 1,010,000 input tokens triggered a summary on the next turn. The high-usage turn
    reported `initialNumSteps:14`, the automatic compaction turn reported `16` in both invocation
    hooks, and the next turn reported `19`. There was no drop to use as a signal. The fresh-Stop
    re-ring rule bounds delivery of an already rung set to one extra turn.
- **`fullyIdle: false`:** this Stop comes while a backgrounded command runs [m G10]. It uses the same
  ring rules (unverified with an actual Continue from Stop).

### Delivery points

| When | agy |
|---|---|
| Session start | SessionStart `injectSteps`, with the context lines |
| Turn start | PreInvocation (`invocationNum: 0`) `injectSteps` |
| After tool results | PreInvocation (`invocationNum > 0`) `injectSteps` |
| Turn end (the backstop) | Stop `decision:"continue"` |
| Idle | **none** (§4) |

## 4. Idle agents and long commands

**Idle:** nothing local starts a turn in an idle agy TUI [m G7].
- `--remote-control` is unavailable with an API key, and it is a remote service anyway.
- `agy acp` can load the TUI's conversation in a separate process and run a prompt on it. On 1.5.13
  the TUI never showed that prompt. On 1.5.23 the idle TUI shows the prompt and the reply live
  (probe, 2026-12-05), but whether the TUI's own process runs the turn, or a second writer does, isn't
  known yet. Until it is, it is never used.
- `Agent.chat.idleWake` is false. A message waits for the next turn's PreInvocation, as for idle
  embedded Codex (channel-v2 §1.5).

**Long commands:** `run_command` moves a command to the background after about 10 s, and the model
call that follows rings at PreInvocation while the command still runs [m G10]. Unlike Claude and
Codex, a long command therefore doesn't hold messages back until it finishes.

## 5. Installation

`noclip integrations install --agy`, with `uninstall --agy` and `status`. channel.md §7's rules
hold: preview, backups, the lock, checksums, and the manifest.

**The file:** `~/.gemini/config/hooks.json`. The user settings file ignores `hooks`, and
`--settings` rejects it [m G2].
- We own the top-level key `noclip` and leave every other key unchanged.
- A UTF-8 BOM is accepted on read, and we write without one.
- Writes are atomic.

```json
{"noclip":{
 "SessionStart":[{"command":"<L> hook agy SessionStart","timeout":5}],
 "PreInvocation":[{"command":"<L> hook agy PreInvocation","timeout":2}],
 "Stop":[{"command":"<L> hook agy Stop","timeout":10}]}}
```

- **No trust record:** agy showed no hook trust prompt in a trusted folder [m G2].
- **Running sessions pick up the change** at their next prompt [m G2], so an install takes effect
  without restarting agy.
- **`<L>`** must match `^[A-Za-z0-9/._-]+$`, as for Codex (channel-v2 §8).
- **`status`:**
  - reports the file as absent, current or modified;
  - compares the version of `agy` or `antigravity` with 1.5.13. A different version produces a warning.
- **`uninstall`** restores the recorded original bytes if the installed file is intact, including an
  empty object or a pre-existing `noclip` key. Without a pre-existing file it removes the file. On a
  modified file it removes the owned key and keeps other keys.
- **Untouched:** the installer leaves agy's settings, sandbox rules and plugins alone.

## 6. The hub and the client
- **Agent fields:** `kind:"agy"` agents carry `agyMode` (§1.3), and `Agent.chat` is
  `{state:"unavailable", reason:"agy_chat"}`.
- **The copy:** "Not available for Antigravity agents yet."
- **Hold approvals:** `approvals.set` refuses agy with reason `agy_approvals`. The client does not
  offer the switch.
- **Agent-to-agent sends:** sends to an idle agy are queued like sends to idle embedded Codex, and
  the sender's output and waits behave the same. agy's Stop lacks the assistant's reply text, so
  a `send --wait` to agy needs an explicit `noclip msg reply`. SessionStart tells the agent to use it.
- **Unchanged:** managed agents (`noclip agents manage`) and the headless hub (channel-v2 §3).

## 7. Measured for later work
- **Transcript** [m G4]: hooks carry `transcriptPath`, which points to
  `brain/<id>/.system_generated/logs/transcript_full.jsonl`.
  - Rows have `step_index`, `source`, `type`, `status`, `created_at` and the content or tool calls.
  - The conversation `.db` (WAL; protobuf steps) updates live.
  - The JSONL's lifecycle across resume and compaction is unmeasured.
- **The permission dialog text and keys** [m G9]: "Run this command?", followed by four options. 3
  persists an allow rule to settings, and option 4 or Esc interrupts the turn.
- **PreToolUse decisions:** `allow`, `deny`, `auto_approve` and `force_ask`. A held PreToolUse
  delays the dialog [m G9].
- **Stop doesn't carry the last assistant text.** Owner auto-replies (channel-v2 §6.7) would need
  it from the transcript.
- **Outbound traffic:** agy contacted `play.googleapis.com` (`/log`) and `www.gstatic.com` (plugin
  manifests), even with telemetry off in settings [m G1]. Tests stay loopback-only.

## 8. Scenarios
These are real-agent tests: pinned agy, a stub Gemini API, testherdr and a temporary home. Each must
pass 10/10 with `--runs_per_test=10 --nocache_test_results --local_test_jobs=1`.

| # | Scenario | Pass criteria |
|---|---|---|
| Y1 | A Claude agent messages an idle `agy` | not delivered while idle; the harness prompts agy; one ring at turn start; agy reads it and replies with `noclip msg reply`; Claude receives the reply |
| Y2 | A message arrives during an agy tool loop | the next PreInvocation (`invocationNum > 0`) rings once; no second ring for the same set in the turn |
| Y3 | A message arrives during agy's last model call; a flood from one sender | Stop continues with the doorbell; at most 4 continuations per turn, then `stop_cap` and the 60 s cooldown |
| Y4 | agy runs `send --wait` to Claude, and a third agent messages agy | the wait exits 5, naming the sender, with the resume command |
| Y5 | The hub restarts between turns | the next PreInvocation rebinds the session; unread messages ring once |
| Y6 | `agy --sandbox` | `agyMode:"sandbox"`; `noclip whoami` exits 3 `sandbox_blocked` with the hint; sends to it are refused `sandbox_blocked`. Also record whether hooks run in the sandbox and whether a settings key enables it |
| Y7 | agy is started from a Claude agent's shell; an `agy acp` process is running in a pane | `nested_agent`; the `acp` process is not an anchor |
| Y8 | `/compact`, then a new turn; then a forced automatic compaction | the unread set rings at the next turn start after `/compact`; record `initialNumSteps` across the automatic compaction |
| Y9 | install, status and uninstall on a temporary home whose `hooks.json` has another key and a BOM | the other key is kept; a running agy picks up our hooks at its next prompt; uninstall restores the file |
| Y10 | headless hub | Y1 passes without the HTTP listener |
