# External integrations and verified behaviour

How the hub and coordinator interact with herdr, Claude Code, Codex, and browser/deployment
surfaces, together with the verified external behaviours, size budgets, performance measurements,
test harness architecture, and known limitations that shape the implementation.

Related design documents:
- Hub↔client and hub↔coordinator protocols, send pipeline, auth, push: [api.md](api.md)
- Transcript event model, mapping rules, cursors, redaction: [transcript-events.md](transcript-events.md)
- Phone/desktop UX and dialog confirmation behaviour: [ux.md](ux.md), [ui/design.md](ui/design.md)
- Frontend DOM, mock transport, and input-emptiness contract: [frontend-contract.md](frontend-contract.md)
- Agent message channel (hooks, attribution, wake): [channel.md](channel.md)
- Build targets, pins, and Tailscale Serve deployment: [build.md](../build.md)

## Verified external versions and boundaries

| Dependency | Verified version | Role and integration boundary |
|---|---|---|
| herdr TUI | `0.9.5` (protocol `22`) | Local PTY pane manager, status events, ANSI screen reads, text/key injection; isolated in `internal/herdrsock`. |
| Claude Code | `2.1.330` (transcripts also checked on `2.1.316`; dialog notes from `2.1.299`) | TUI agent running inside herdr panes; PID session files, JSONL transcripts, interactive dialogs, ghost suggestions. |
| Codex CLI | `0.167.0` (rollouts also checked on `0.162.1`, `0.163.0` fixtures) | TUI agent running inside herdr panes; embedded or shared app-server daemon mode, JSONL rollouts, Code Mode items, paste bursts, `/plan` questions. |
| Tailscale Serve | `1.104.5` | HTTPS termination and identity headers in front of the hub's private Unix socket ([build.md](../build.md#deploy-behind-tailscale-serve), [api.md §3.4](api.md#34-what-tailscale-serve-gives-and-what-we-still-own)). |
| Chromium / Playwright | `158.0.8127.18` / `1.65.0` (rev `1254`) | Browser acceptance, real-hub E2E, service-worker push and scroll verification. |

The hub never imports `internal/herdrsock` directly (only `herdr machine list --json` runs on the
hub host). Every machine — including `local` — runs the stateless coordinator binary
(`cmd/coord --stdio`) pushed over the command prefix (`ssh <target>` or local `sh -c`) and cached
by SHA-256 at `~/.cache/noclip/coord-<sha>` as a static `linux/amd64` or `linux/arm64` binary. All
mutating terminal I/O goes through `input.send`; legacy v1 passthrough methods (`herdr.call`,
`herdr.watch`, `file.tail`) require `--debug` and return `forbidden` in production.

## herdr 0.9.x integration

### Socket protocol and API quirks (0.9.5, protocol 22)

- **One request per connection.** The herdr Unix socket takes newline-delimited JSON
  (`{"id":"1","method":…,"params":…}`) and allows one request per connection; a second request on
  the same socket resets it. `events.subscribe` returns `{"type":"subscription_started"}` and then
  streams events on that connection until closed.
- **No `--socket` CLI flag.** `herdr 0.9.5` rejects `--socket` (`unknown option: --socket`).
  Named sessions resolve to `$XDG_CONFIG_HOME/herdr/sessions/<name>/herdr.sock`, and unnamed
  sessions resolve to `$HERDR_SOCKET_PATH` if set or `$XDG_CONFIG_HOME/herdr/herdr.sock`. The
  coordinator also accepts `--herdr-socket PATH` for direct socket selection. Because Linux
  `sun_path` is 108 bytes including NUL, all Unix sockets (`herdr.sock`, `noclip.sock`, `admin.sock`,
  `agent.sock`) must stay at or below 107 bytes.
- **No output-change events; `revision` stays 0.** Although referenced in older schema notes,
  `events.subscribe` rejects `pane.output_changed` with `invalid_request: unknown variant` (the
  accepted pane events are `pane.created`, `pane.closed`, `pane.updated`, `pane.focused`,
  `pane.moved`, `pane.exited`, `pane.agent_detected`, `pane.output_matched`,
  `pane.agent_status_changed`, `pane.scroll_changed`). `events.wait` supports pane agent status
  matches only. Both `pane.list` and `pane.read` continue reporting `revision: 0` after visible
  output changes. Consequence: screen updates rely on content hashing (polled only while viewed at
  1 s normal / 3 s slow, or every 1 s while `blocked`), and all input aims bind to content hashes
  rather than revisions.
- **Per-pane status subscriptions and envelope naming.** `pane.agent_status_changed` requires an
  explicit `pane_id` (omitting it fails with `missing field pane_id`); there is no wildcard.
  Lifecycle subscriptions emit `event: pane_created` / `data.type: pane_created`, whereas status
  subscriptions emit `event: pane.agent_status_changed`. Status events omit sequence numbers, so
  each event triggers `agent.list` enrichment. A 10 s `pane.list` + `agent.list` reconciliation
  catches missed events and re-subscribes when `pane.moved` changes a pane's ID. All coordinator v2
  RPCs address the stable `terminal_id`, resolving `terminal_id → pane_id` via `agent.list` at the
  start of each operation.
- **Scrolled panes.** `pane.read` with `source: "visible"` tracks the operator's scrollback
  position. Whenever `PaneInfo.scroll.offset_from_bottom > 0`, `screen.Read` switches to
  `source: "recent"` with `lines = viewport_rows` so screen analysis and input verification always
  inspect the live bottom viewport.
- **Foreground-only process info and optional `agent_session`.** `pane.process_info` returns only
  `foreground_processes` (`pid`, `name`, `argv`/`argv0`, `cwd`). `agent_session` is absent unless
  optional herdr agent integrations are installed, so discovery never depends on it.
- **Status model and `herdr-core` boundary.** herdr TUI 0.9.5 exposes five statuses: `idle`,
  `working`, `blocked`, `done`, and `unknown` (there is no `error` status). `completion_seq`
  advances when work finishes; `blocked` never releases queued text ([api.md §5.7](api.md#57-turn-end)).
  `herdr-core` (`hc` 0.1.16) is a separate product without ANSI reads, revisions, session IDs, or
  Enter-free typing; keeping the herdr wire protocol inside `internal/herdrsock` preserves backend
  portability.

### Coordinator bootstrap and lifecycle

The transport probes `uname -sm` (`Linux x86_64` or `Linux aarch64`), checks `~/.cache/noclip/coord-<sha>`,
uploads atomically (`cat > tmp && chmod +x && mv`) on a cache miss, and execs the coordinator. The
`hello` barrier checks `build_id`, `protocol == 2`, `arch`, and `herdr.protocol == 22`: a missing
herdr server marks the machine `down`, whereas an unsupported architecture or wrong herdr protocol
marks it `incompatible`. The coordinator ignores `SIGPIPE` and `SIGHUP`, and `transport.Close`
closes stdin and waits up to 12 s before `SIGKILL` so an `input.send` past its first typed byte can
finish safely ([api.md §5.1](api.md#51-versioning-and-process-rules)).

## Process and transcript discovery

Fallback rules, liveness states, and `realpath` root containment are specified in
[transcript-events.md §3.6–3.7](transcript-events.md#36-discovery-from-a-pane-to-a-file). Below are
the verified OS-level mechanics for each agent.

### Claude Code (2.1.330)

1. For each foreground PID from `pane.process_info`, read `~/.claude/sessions/<pid>.json` (verified
   keys: `pid`, `sessionId`, `procStart`, `status`, `cwd`, `startedAt`, `updatedAt`, `version`,
   `kind`).
2. Accept only when `sessionId` is a canonical UUID and field 22 of `/proc/<pid>/stat` equals
   `procStart` (preventing stale PID-file reuse).
3. Scan `~/.claude/projects/*/<sessionId>.jsonl` under root containment (`live` if present,
   `pending` before first write).
4. Subagent logs live at `<projectDir>/<sessionId>/subagents/agent-<agentId>.jsonl` beside
   `agent-<agentId>.meta.json` (`agentType`, `description`, `toolUseId`, `parentAgentId`,
   `spawnDepth`, capped at 1 MiB). Nested subagents share the same flat folder.

### Codex CLI (0.167.0): embedded vs daemon mode

Codex 0.167.0 has two execution modes with different file-descriptor ownership:

| Mode | Trigger flags / config | Who holds rollout FDs | Discovery mechanism |
|---|---|---|---|
| Embedded | `--no-daemon`, `-c`, `--profile`, `--oss` | The TUI process in the pane | Direct `/proc/<pid>/fd/*` scan inside `~/.codex/sessions` for `rollout-*-<uuid>(_segment)?.jsonl` (greatest filename wins). |
| Shared app-server daemon **(0.167.0 default)** | Plain `codex`, or with `-s`, `-a`, `--add-dir` | Shared daemon PID in `~/.codex/app-server-daemon/{daemon.pid,app-server.pid}` | Verified Unix-peer check + unique styled-prompt match + sibling-pane ambiguity check (`internal/transcript/codex/daemon.go`, `conv/locate.go`). |

Because the shared daemon exposes no mapping from a Unix peer connection to a foreground thread,
daemon-mode discovery uses five strict checks and fails closed (`pending` / unattributed) on any
ambiguity:

1. **Socket-inode peer verification:** read `socket:[<inode>]` symlinks from `/proc/<tui-pid>/fd`
   and `/proc/<daemon-pid>/fd`, then query the Linux kernel via `AF_NETLINK` `NETLINK_SOCK_DIAG`
   (`SOCK_DIAG_BY_FAMILY`, `AF_UNIX`, `UDIAG_SHOW_PEER`, 25 ms receive timeout) to prove the TUI
   holds a live Unix socket connected to that daemon (anonymous client sockets have no peer path in
   procfs).
2. **Daemon rollout candidates:** inspect `/proc/<daemon-pid>/fd/*` for regular files contained in
   `~/.codex/sessions` matching the rollout pattern.
3. **Latest submitted TUI prompt (`Grid.CodexPrompt`):** read the recent 300 rows of the pane and
   find the latest `› ` row after `>_ OpenAI Codex (v` whose marker cell is **dim + bold on a
   filled background** (`BG != ""`, matching the text cell's `BG`), joining contiguous same-BG wrap
   rows. Editable composers and numbered menus do not share this style.
4. **Unique rollout match:** scan each daemon-held rollout backward (capped at 1 MiB per row, 16 MiB
   total; skips files with trailing partial bytes) for its latest `user/prompt` event, and require
   exactly one rollout whose whitespace-normalized prompt equals the pane's prompt.
5. **Sibling-pane disambiguation:** read every other live Codex pane's latest prompt; if any
   sibling renders the same prompt, return empty (covering the race where a sibling TUI painted a
   prompt before its rollout append flushed).

**Security boundary:** heuristic prompt matching is suitable for transcript display only, never for
security attribution or agent-channel identity ([channel.md §3.1](channel.md#31-algorithm-coordinator-at-accept),
[§9 L6](channel.md#9-later-phases-sketches-not-specs)).

### Fallbacks and live rebinding

When primary discovery finds no live process, fallback checks herdr's `agent_session` ref (matching
`pane.agent`, accepting either `value` or `id`, walking `YYYY/MM/DD` descending for the latest Codex
segment) or the hub's last sighting key (`exited`). `transcript.watch` re-runs primary discovery
every 2 s and emits `moved` on `/clear`, resume, or a Codex rewind segment; the watch terminates so
the caller opens the new stream key.

## Transcript formats, quirks, and redaction

Full row-to-event mapping tables live in [transcript-events.md §1.4 and §2](transcript-events.md#2-mapping).
The quirks below were verified against real logs and pinned CLIs and must stay intact across parser
updates.

### Claude Code JSONL (2.1.316–2.1.330)

- **Assistant provenance:** Claude Code 2.1.330 adds `madeBy: "model"` to assistant rows. The
  long-turn fixture still yields 122 events over four pages, including all 60 calls and results.
- **Bookkeeping dominance:** `api-request`, `api-request-blob`, `api-request-shape`,
  `bridge-session`, `tools-used`, `session-owner`, `prompt_snapshot` attachments, and thinking
  signatures account for the vast majority of raw bytes (in sampled logs, thinking signatures were
  212 KB against 431 B of readable thinking text). All known bookkeeping rows drop silently.
- **`tool_result` and `toolUseResult`:** `toolUseResult` duplicates stdout and omits `exitCode` /
  `exit_code` / `returnCode` on 2.1.316+ Bash results (so `Exit` is usually `nil`). `tool_result`
  content arrays may include `tool_reference` blocks, which are skipped when flattening text.
- **User string envelopes and paste unwrapping:** string `user` rows carry XML-like envelopes
  (`<system-reminder>`, `<local-command-caveat>`, `<command-name>`, `<local-command-stdout>`,
  `<task-notification>`) and `<pasted_content id="...">` wrappers. `PromptShas` unwraps pastes in
  exact mode (preserving indentation, without redaction) so sent-prompt SHA checks match
  `coordapi.Normalize(text)`.
- **Mid-turn prompts and sidechains:** human messages absorbed mid-turn appear as `attachment` rows
  with `attachment.type: "queued_command"`. `isSidechain: true` rows are dropped in main files and
  allowed in subagent files.

### Codex JSONL and version drift (0.156–0.167.0)

- **Rapid schema drift across minor versions:** 0.156 emitted `exec` preambles/trailers; 0.162.1
  added `event_msg/item_completed` structured items; 0.163.0 fixtures include `ordinal` and
  `history_base` rewind segments (`_<segment>.jsonl`, surfaced as `boundary{rewound}`); 0.167.0
  added `response_item/additional_tools` harness manifests (dropped). `session_meta.history_mode`
  (`"paginated"` vs `"legacy"`) still writes plain append-only JSONL.
- **Code Mode (`custom_tool_call` named `exec`):** tool invocations are JavaScript scripts calling
  `tools.exec_command`, `tools.write_stdin`, and `tools.apply_patch`. Structured outcomes arrive in
  `event_msg/item_completed` (`CommandExecution`, `FileChange`, `Extension/web.search`,
  `SubAgentActivity`) whose item IDs do **not** match `call_id` (0 of 46 matched in sampled logs,
  and 11 of 46 fell outside the `exec` call/output window). Consequently, `exec` calls are marked
  `quiet: true`, nameless `custom_tool_call_output` rows stay behind a `More` handle (a stateless
  row parser cannot inspect earlier call names), and `CommandExecution` / `FileChange` items emit
  self-contained call+result pairs.
- **Double-booking and inter-agent records:** `item_completed` for `UserMessage`, `AgentMessage`,
  and `Reasoning` duplicates `response_item` and drops silently. `SubAgentActivity` lifecycle rows
  use distinct item IDs per step, so they pair on `codex-agent:<agent_thread_id>` (`interacted`
  stays nonterminal; `completed` finishes the card). `response_item/agent_message` maps readable
  blocks to assistant text (no sender field in the event model); encrypted blocks and
  `inter_agent_communication_metadata` drop. `<environment_context>` user messages drop.

### Framing, redaction, and drift detection

- **Byte-exact reader:** raw `\n` framing, byte offsets, `bufio.Reader` (never `bufio.Scanner`),
  `MaxRow` 64 MiB, JSON decoder nesting depth capped at 256. Trailing partial rows are never parsed
  in `tail`, `before`, or `since`. Rows exceeding `MaxRow` emit `notice{row-too-large}` and are
  skipped without halting `PromptShas`, `Scan`, or `Follower` scans.
- **Redact before mapping:** `internal/redact` (ported from Collie, MIT) masks every non-exempt
  string leaf (including object keys in `answers` and `changes`) once after ordered JSON decoding,
  before classification, title cutting, diffing, or clipping. Masks preserve rune and line counts
  and cross ANSI SGR boundaries without treating transcript newlines as soft wraps; wire byte
  offsets and `More.Bytes` refer to the redacted UTF-8 text. `fetch` rounds mid-rune offsets forward
  and errors if `limit` cannot fit the next rune.
- **Format-drift test:** `NOCLIP_DRIFT_TEST=1 go test -tags drift -run TestDrift -v ./internal/transcript/...`
  audits local transcripts read-only through the production parsers, printing only counts and
  sanitized type names (`^[A-Za-z0-9_.:<>\[\] -]{1,64}$`). `DRIFT_STRICT=1` fails on any `unknown`
  record. Run it after upgrading Claude Code or Codex before changing mappings.

## Screen analysis, TUI behaviour, and safe input

Protocol shapes and refusal codes are defined in [api.md §2.5, §5.3–5.5](api.md#53-agentswatch-and-ask-detection)
and [ux.md §6](ux.md#6-dialog-buttons-ask). The behaviours below were verified against captured and
live TUIs and dictate how `internal/screen` and `internal/input` stay safe.

### ANSI snapshots, hashes, and wrapped-secret redaction

- **Snapshot parsing (`internal/screen/ansi.go`):** `pane.read` returns a screen snapshot, not a
  live PTY stream, so `screen.Parse` keeps only SGR escapes (16-color, 256-color, truecolor, bold,
  dim, italic, underline, reverse, strike) and discards all other CSI, OSC, and DCS sequences so
  cursor-movement codes are never replayed. Trailing default-styled spaces are canonicalized while
  painted backgrounds are preserved.
- **Hash scope:** full frame and per-row hashes include styles (detecting colour-only updates while
  staying insensitive to SGR spelling); stable and dialog hashes cover unredacted text.
- **Volatile rows vs mode footer:** the stable hash blanks spinner/working rows and input-box rows,
  but **retains the mode/footer row**. Blanking the footer would let a `shift+tab` key press land
  after the footer changed modes (for example from plan mode into bypass permissions).
- **Wrapped-secret redaction (`internal/screen/redact.go`):** joining only full-width rows misses
  secrets wrapped inside indented dialogs (narrower than the widest row). After masking joined
  max-width rows, any mask reaching a row's last non-blank cell propagates across the next row's
  first non-space token after indentation without shifting display columns.

### Ghost suggestions, cursor rendering, and input emptiness

- **Style-based detection:** `Profile.Analyze` takes the parsed `screen.Grid` directly (removing
  fragile hardcoded placeholder string lists). Claude Code 2.1.319 and 2.1.330 and Codex 0.167.0 paint
  generated suggestions and empty-composer placeholders in dim (`SGR 2`).
- **Claude reverse-video cursor quirk (verified 2.1.319 and 2.1.330):** Claude renders its cursor on the first
  character of a dim generated suggestion as an **undimmed reverse-video cell** (`SGR 7`, not
  `SGR 2`), with the remaining characters in `SGR 2`. `Grid.InputText()` excludes that reverse cell
  immediately after the prompt glyph's space **only when** the following cell is dim and non-space.
  - *Accepted edge case:* a single typed character under that reverse cursor followed by a dim
    completion reads as empty. Post-typing echo verification catches the combined draft mismatch
    (`unconfirmed/not_echoed`) and refuses to send `Enter`.
- **Paste markers:** Claude `[Pasted text #N (+M lines)]` and Codex `[Pasted Content N chars]`
  markers always count as occupied input even when styled dim. `Input.Text` and paste fragments
  strip dim cells so typed prefixes still trigger `input_busy` while completion suffixes cannot
  break echo matching.
- **Uniform guards:** `text`, `keys`, `raw`, and idle `interrupt` all enforce the same emptiness
  check (an idle `ctrl+c` clears a Claude composer draft; `interrupt` bypasses the box check only
  while `status == "working"`).

### Paste modes, pre-Enter checks, and Codex paste bursts

- **Atomic bracketed paste:** `ESC[200~` + text + `ESC[201~` is sent in one `pane.send_text` call
  (never chunked) whenever the payload contains `\n` or `\t`, or exceeds the profile threshold
  (Claude: 800 B; Codex: 1,000 B). Including `\t` — even for `raw` typing — prevents a bare Tab from
  submitting on an idle Codex box.
- **Double check before `Enter`:** after polling up to 1.5 s for echo (normalised text or paste
  marker match), `input.send` re-resolves the terminal and re-reads the screen immediately before
  sending `Enter`. If a dialog appeared, status became `blocked`, or the draft/pane/session changed,
  it stops and returns `unconfirmed/not_submitted` (preserving the invariant that `refused` means
  zero bytes typed).
- **Codex 0.167.0 paste bursts (`submitCodex`):** Codex can absorb `Enter` into a paste burst for
  **120 ms**. For Codex `text` and `raw` submits, the coordinator waits for echo, sends `Enter`,
  polls 250 ms for the composer to clear, and retries `Enter` at most once (two attempts total) only
  if the exact same echoed draft, pane, status, and `state_change_seq` remain intact and not
  `working` or `blocked`. (In test harnesses that type via raw `SendText` + `SendKeys(["Enter"])`,
  a 200 ms pause lets TUI paste detection settle.)

### Dialog parsing, approval safety, and typed answers

| Area | Verified behaviour and invariant |
|---|---|
| Classification order | Widget shape and footer cues precede body keywords (a Claude question whose text asks "Do you want to…" stays `question`, not `permission`). |
| Approval widening | **Fail closed.** Only allowlisted one-shot labels (`yes`, `yes, proceed`, `yes, manually approve edits`, after stripping Codex `(y)`-style shortcut suffixes) map to `approve_once` (phone `approve`). Every other non-reject approval maps to `approve_always`. |
| Claude question digits | Pressing an option digit in Claude `AskUserQuestion` selects **and advances immediately** (verified 2.1.299, 2.1.319, and 2.1.330). The coordinator sends the digit alone — never `digit + Enter`, which would answer step 2 or confirm Submit. |
| Claude free-text traps | While the pointer sits on a free-text row (`Type something.` or plan feedback), Claude types digits as text, and desk text replaces the placeholder label. Fields are therefore located **by position** (above the ruled `Chat about this` separator, or the last option on plan/unseparated questions). Ordinary Ask sends refuse when `FieldFocused` is true or `ctrl+g to edit` is in the footer. `DialogReceipt` collapses editable rows/continuations and strips `ctrl+g to edit…` hints so editing a field never registers as answering; a blocked unparseable screen without a composer is never treated as delivery. |
| Claude typed `AskUserQuestion` | Verified recipe (`internal/input/answer.go`, Collie ADR 0113): bind dialog id/hash/`blockSeq`; empty unmarked field → digit; filled or empty `✔`-marked field → single verified `Up`/`Down` arrows (≤ 12); clear exact seen desk text with `ctrl+u ctrl+k` proving deletion-only progress (≤ 26 rounds); paste once; verify exact reconstructed text + second fresh read before `Enter`. Every step requires two consecutive identical frames within 1.5 s (allowing partial paste prefixes to finish drawing). Pre-byte `answerVisible` refuses unreadable or grammar-like inputs (`answer_not_visible`: words > `cols - 10`, `[ ]`/`[✔]`, `N. `, `Enter to`, `Esc to`, `press enter`, `tab to add notes`, `ctrl+g`, `shift+tab`, `──` rules, double spaces, trailing `✔`, > 20 rows); redacted or clipped desk values refuse with `answer_field_busy`. |
| Codex 0.167.0 approvals & questions | Exec (`Would you like to run the following command?`) and patch (`Would you like to make the following edits?`) approvals print digit or letter shortcuts (`(y)`, `(p)`, `(n)`, `(esc)`). `request_user_input` (reached via `/plan`, header `Question i/n (k unanswered)`, footer `tab to add notes \| enter to submit`) submits immediately on digits. Typed notes attach to `None of the above` (`Optionally, add details in notes (tab)`): `fillCodexAnswer` moves the highlight with arrows (never a digit), presses `Tab` to open the separate unnumbered `› ` notes editor (footer `tab or esc to clear notes \| enter to submit`), refuses pre-filled notes (`answer_field_busy`), bracket-pastes, verifies exact echo + fresh read, and sends `Enter`. |
| Fallback dialogs & exact aims | Multi-select (`[ ]`/`[✔]`/`space to select`), preview-select, Claude plan feedback, permission amend notes, and unrecognised blocked layouts stay on Screen + Keys. Shared `screen.EffectiveDialog` ensures every blocked fallback exposes `dialogExact = Frame.Hash` so aimed key-pad presses work on fallback screens. |
| Coordinator → phone mapping | Coordinator option fields (`isDefault`, roles `approve_once`/`reject`/`choose`, string palette indices, long style booleans) translate in the hub to phone wire fields (`def`, `approve`/`deny`/`answer`/`submit`, numeric palette indices, compact `b`/`d`/`i`/`u`/`r`/`s`), stripping `rowHashes`, `analysis`, and machine-only pointer flags. |

### Terminal locking and disconnect verification

Both `input.send` and `input.verify` lock the same machine-wide per-terminal `flock` file
(`$XDG_RUNTIME_DIR/noclip/locks/term-<sha256(socket+terminal)[:16]>.lock`, fallback `~/.cache/noclip/locks`).
`input.send` polls non-blocking for up to 3 s, checks the aim within 5 s, and after typing the first
byte completes within 10 s regardless of channel cancellation. `input.verify` attempts a single
non-blocking `flock` (`LOCK_NB`): if an orphaned coordinator is still echoing or confirming, it
returns protocol error `in_progress` rather than a false `found: false` that would permit duplicate
typing. The hub retries asynchronously (0.5, 1, 2, 4, 4, 4 s; 25 s bound) while keeping the send
`unknown` and blocking duplicate resends (`verification_pending` / `verification_required`)
([api.md §2.6.1](api.md#261-verification-and-explicit-resend)). `input.verify` resolves
streams by conversation key so reconciliation still works if the pane closed.

## Protocol and size budgets

Full wire tables live in [api.md §1.4, §2.3, §2.8, §4.2](api.md#28-bandwidth-budgets) and
[transcript-events.md §4.2](transcript-events.md#42-trimming-uxmd-7273). Several hard limits exist
specifically to close failure modes observed in real or stress workloads:

| Surface | Hard budget | Why it exists and how it is enforced |
|---|---|---|
| `conv.page` / `conv.events` | 64 KiB complete marshalled JSON | Soft turn-boundary limits overflowed (`too_large`) on single turns with 60–300 tool calls because per-event clipping did not bound event sums, full-session agent maps, JSON escaping (up to 6× per byte), or hub routing fields. The hub now passes its exact measured `EnvelopeBytes` (direct callers reserve 1 KiB); the coordinator measures the full marshalled reply (reserving worst-case `reset` overhead) before accepting each row. Bytes override prompt boundaries (pages may start mid-turn) while preserving 1-row progress. Agent maps include only calls referenced on that page (`type ≤ 80`, `desc ≤ 160` chars) and merge client-side. |
| Single transcript row preview | 40 KiB (events + referenced agents) | Keeps previews deterministic across paging directions and leaves room for page metadata. Oversized rows shrink body previews `512 → 128 → 0` B and replace diff hunks with `More` handles; if row structure alone still exceeds 40 KiB, one `row-overflow` notice exposes the complete redacted JSON row via a `/row` handle. |
| `conv.text` (`transcript.fetch`) | 20 KiB complete marshalled JSON | Measures escaped JSON output after subtracting `EnvelopeBytes` (halving slice length until it fits). Oversized structured diffs fall back to paginated JSON text. |
| `Ask` dialog payload | 3 KiB (with 128 B episode-metadata reserve) | A 200-char question cap silently cut a real 643-byte wrapped question mid-word without ellipsis, and unbounded option hints previously halved option labels to `""`. Questions and Subjects now start at 1,024 chars (Subject also ≤ 1,024 B); Title, Labels, and Hints start at 200 chars. Every cut ends with `…` (minimum 1 rune). Shrink order is **hints → Subject → Title → Question → labels**, and any cut option sets `Clipped: true` so typed sends refuse clearing partial desk text (`answer_field_busy`). |
| Web Push plaintext / `ask` copy | 3,800 B plaintext / 2,048 B `ask` / 24-char `Topic` | RFC 8291 `aes128gcm` (`rs=4096`) leaves 3,993 B after header (86 B), tag (16 B), and delimiter (1 B). Apple rejects `Topic` > 32 chars or length ≡ 1 mod 4. `ask` fills in priority order and drops cleanly on overflow or HTTP 413. |
| `send.state` / WS outbound / framing | 300 B `send.state`; 4 MiB WS queue (close `4408`); 8 MiB coord frame; 16 MiB `since` raw cap | On `send.state`, optional `detail` and routing fields yield before `verification` status so resend gates survive tight frames. |

Additional compatibility and browser constraints:
- **Production CSP:** `style-src 'self'` and `img-src 'self' data:` forbid inline `style=""`
  attributes and `blob:` image URLs; screen runs, transcript virtualization spacers, and future
  attachments must use classes/stylesheets or same-origin URLs ([channel.md §9 L4](channel.md#9-later-phases-sketches-not-specs)).
- **Secure context:** `crypto.subtle` and `crypto.randomUUID()` require a secure context (HTTPS or
  loopback). The Lit app checks `isSecureContext` before opening storage, transport, or a service
  worker, including in mock mode.
- **Metadata and headers.** `GET /v1/meta` `version` may be numeric or string (`readMeta` accepts
  either). Pairing responses omit `tries_left` and `Retry-After`. The Go immutable-asset regex (`[.-][0-9a-fA-F]{8,}[.-]`) expects hex hashes unlike
  esbuild's alphanumeric hashes (the service worker caches from the emitted build manifest instead).

## Performance

All latency and CPU benchmarks below were measured on local `linux/amd64` setups (not WAN).

### herdr, transport, and end-to-end input latency

Measured against herdr 0.9.5 (protocol 22) with local shell and local inetd `sshd` (`ProxyCommand`):

| Transport | Cold connect | Cached connect | RPC RTT median / p95 (`agent.list`, n=30) | Status latency median / p95 (`pane.report_agent`, n=5) |
|---|---:|---:|---:|---:|
| Isolated local shell | 16.1 ms | 13.3 ms | 0.157 / 0.244 ms | 100.1 / 100.5 ms |
| SSH, no `ControlMaster` | 150.4 ms | 87.6 ms | 0.143 / 0.281 ms | 100.1 / 100.2 ms |
| SSH, existing `ControlMaster` (+40.4 ms setup) | 60.8 ms | 29.7 ms | 0.114 / 0.268 ms | 100.0 / 102.2 ms |

Additional local integration measurements (herdr 0.9.5, nearest-rank percentiles):
- Coordinator aim check → `pane.send_text` ack (n=12, excluding lock/read/echo/Enter/confirm):
  **0.490 ms** median, **0.770 ms** p95.
- End-to-end phone send → typed bytes observed in PTY (n=10, 2 ms poll): **4.76 ms** median,
  **6.56 ms** p95.
- End-to-end status report → phone event (n=23): **99.70 ms** median, **194.81 ms** p95; turn-end
  report → queued text typed: **102.92 ms**.

**Design impact:** the ~100 ms status delay occurs inside herdr itself, not SSH. `ControlMaster`
materially speeds up connect/bootstrap (~3× cached), while steady-state RPC latency over one
long-lived stdio channel is sub-millisecond either way.

### Coordinator CPU and I/O scaling

Measured with 8 isolated panes and a synthetic 33 MiB Claude transcript over 30 s warm runs
(`/proc/<pid>/stat` ticks and `/proc/<pid>/io` `rchar`):

| Workload (30 s warm) | CPU / reads |
|---|---:|
| Idle watches (agents + transcript + 250 ms debug poll) | 0.533% / 15.5 KiB/s |
| Same watches + 30 `transcript.summaries` calls (≤ 1 Hz) | 0.467% / 15.7 KiB/s |

**Design impact.** The channel-owned `SummaryCache` holds up to 128 entries. Incremental
`conv.Follower` reducers validate inode, generation, and anchor. `SameSnapshot` compares size,
mtime, and ctime to skip idle reads (0 transcript bytes read across 120 half-second polls).
Sequential reads reuse the read-ahead buffer. Files over 64 MiB still use first-prompt plus tail
summaries (`prompts: -1`).

### Transcript wire reduction

Aggregate-only measurements on real logs (trimmed compact JSON + gzip, [transcript-events.md §4.1](transcript-events.md#41-measured-size)):

| Log class | Raw → Trimmed | Trimmed → gzip |
|---|---|---|
| Claude main sessions | 7.8–8.4% of raw | 2.5–2.6% of raw |
| Claude subagent files | 9.7–10.2% of raw | 3.0% of raw |
| Codex rollouts | 11.5–13.4% of raw | 2.8–3.0% of raw |

Filtering bookkeeping and trimming on the coordinator cuts ~90% of raw bytes, and gzip shrinks the
remaining JSON ~3.3× (a 64 KiB page is ~20 KiB on the wire), justifying WebSocket
`permessage-deflate` with context takeover.

### Frontend rendering, scrolling, and tooling

- **Long transcript performance:** on a synthetic 2,000-event conversation at `390×844` (Chromium
  158), Lit with measured whole-turn virtualization rendered in ~53 ms median, scrolled 120 frames
  vsync-bound (~1,996 ms, p95 16.7 ms, 0 frames > 32 ms, ~30 ms scroll JS), using ~2.9 MB post-GC JS
  heap and a ~35.6 KB gzip shell.
- **Scroll anchoring.** Turn heights use renderer-aligned estimates because CSS
  `content-visibility` estimates drift. Estimates count folded step groups once and exclude
  paired results and hidden `<details>` descendants. Anchoring on the first visible event ID and
  top offset across `ResizeObserver`, window, prepend, append, and reset updates produced 0 px
  wheel deviation across 315 desktop and 482 phone wheel steps.
- **Static template checking:** TypeScript 7 checks expressions inside `${…}` but not Lit template
  bindings (`.prop`, `?attr`, `@event`). Running `lit-analyzer@2.0.3` with
  `--strict --rules.no-unknown-event error --maxWarnings 0` (~0.77 s) catches misspelled properties,
  unknown events, and boolean-attribute mistakes statically (missing required properties still rely
  on runtime/test checks). Because `lit-analyzer` is incompatible with TS 7 native-preview, it
  depends on TypeScript 5.2.2 in an isolated per-package pnpm/rules_js store ([build.md](../build.md#web-checks)).
- **Browser and Go test runtime quirks:** Chromium `headless-shell` crashes on `BadgeService` during
  push tests, so browser targets launch full `chrome`. CDP `ServiceWorker.deliverPushMessage`
  acknowledges enqueueing rather than completion, so push tests must await the worker's `waitUntil`
  promise before inspecting notifications. Go's `http.Server.Shutdown` can stall past its 5 s grace
  on speculative `StateNew` connections unless test clients call `CloseIdleConnections()` before
  `SIGTERM`.

## Real-agent test harness

`//cmd/noclip:real_agent_test` exercises the production hub, embedded coordinator, herdr 0.9.5, and
pinned Claude Code and Codex CLIs end to end ([build.md](../build.md#real-claude-code-regression)).

### Pinned binaries and isolation

- **Pins (`MODULE.bazel`):** herdr `0.9.5` (`http_file`), Claude Code `2.1.330` (`@anthropic-ai/claude-code-linux-x64`,
  167.3 MiB archive / 363.5 MiB binary), and Codex `0.167.0` (`codex-package-x86_64-unknown-linux-musl.tar.gz`,
  including sibling `codex-code-mode-host`, `codex-exec-server`, `codex-package.json`, `rg`, and
  `bwrap`). Plain `go test` skips these tests; they never fall back to host binaries or credentials.
- **Namespace sandbox (`realAgentNamespace` in `cmd/noclip/real_agent_test.go`):** the test re-execs
  itself inside `/usr/bin/bwrap` with `--die-with-parent --unshare-user --unshare-pid --unshare-net
  --unshare-ipc --unshare-uts --new-session`, read-only `/usr`, `/lib`, `/lib64`, and pinned
  binaries, private `/proc`, `/dev`, `/tmp`, and empty `/home`, `/etc`, `/run`, `/opt`. Missing
  `bwrap` or `strace` fails closed.
- **Environment and config:** herdr panes run `env -i` with an explicit allowlist, fresh `testherdr`
  HOME/XDG/short `/tmp` sockets, port-0 listeners, dummy API keys, preseeded onboarding/trust, and
  telemetry, error reporting, analytics, OTel, and auto-updaters disabled. No `HERDR_*`,
  `ANTHROPIC_*`, `CLAUDE_*`, or host credentials are inherited.
- **Network enforcement:** `--unshare-net` leaves only loopback. `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`
  point to the local stub, which returns HTTP 501 for unexpected requests (tolerating observed
  startup `CONNECT downloads.claude.ai:443` and `CONNECT github.com:443` marketplace/update probes).
  `/usr/bin/strace -D -f -e trace=connect,sendto,sendmsg,sendmmsg` writes `/evidence/network.log`,
  which is verified to exist and checked for non-loopback IPs.
- **Status-reporting caveat:** optional user-installed herdr hooks are deliberately absent inside
  the fresh sandbox, so tests send `pane.report_agent` (`idle`/`working`/`blocked`) **only after
  observing** the real TUI screen, dialog, stream, or interruption. All screen reads, transcripts,
  parsers, and input paths run production code unchanged.
- **Evidence:** each scenario saves `network.log`, `screen.txt`, `frames.jsonl`, `stub.jsonl`
  (request shapes and bounded excerpts only, never headers or full bodies), `hub.log`, and CLI
  debug/daemon logs under `TEST_UNDECLARED_OUTPUTS_DIR`.

### Local API stubs

- **Claude Messages stub (`cmd/noclip/real_agent_test.go`, `real_agent_scenarios_test.go`):** serves
  `POST /v1/messages` (JSON and SSE `message_start`, `content_block_start/delta/stop`,
  `message_delta`, `message_stop`) and approximate `POST /v1/messages/count_tokens`. Supports
  `tool_use` + `input_json_delta`, cancellable 350 ms paced streams (for Stop and Queue tests), and
  prompt suggestions (`CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=true`, warm-cache usage stats, matching
  `[SUGGESTION MODE:` — Claude requires two assistant turns before requesting its first suggestion).
- **Codex Responses stub (`cmd/noclip/real_agent_responses_test.go`):** serves `POST /v1/responses`
  SSE (`response.created`, `response.output_item.added/done`, `response.output_text.delta`,
  `response.completed`) with text, `function_call` (`request_user_input`), `custom_tool_call`
  (`exec` JS calling `tools.exec_command` / `tools.apply_patch`), and cancellable slow streams.
  Crucially, Codex starts a separate ephemeral structured-JSON turn (`text.format.type: "json_schema"`,
  single `title` property, prompt `"Generate a concise, single-line task title …"`) to name the
  thread; the stub intercepts `threadTitle()` so it does not consume scripted conversation turns.

### Regressions the harness covers

| Agent | Defect surfaced only against the pinned CLI | Production fix |
|---|---|---|
| Claude Code `2.1.319` | First character of a dim generated suggestion is drawn with an undimmed reverse-video cursor (`SGR 7`), tripping `input_busy` on empty composers. | Style-aware cursor exemption in `Grid.InputText()` guarded by post-typing echo verification. |
| Claude Code `2.1.319` | A 643-byte wrapped `AskUserQuestion` was silently truncated mid-word at 200 bytes with no ellipsis. | Raised Question budget to 1,024 chars, added `…` on every cut, ordered 5-stage 3 KiB shrink loop. |
| Codex CLI `0.167.0` | Default app-server daemon holds rollout FDs instead of the pane TUI, leaving conversations undiscovered. | `AF_NETLINK` `SOCK_DIAG` Unix-peer check + styled `Grid.CodexPrompt()` match + sibling-pane ambiguity guard (tested with two daemon panes + one `--no-daemon` pane). |
| Codex CLI `0.167.0` | Paste-burst window (120 ms) can swallow `Enter` after typing text into the composer. | `submitCodex` confirmation poll with one guarded `Enter` retry only when draft, pane, status, and `state_change_seq` are unchanged. |
| Codex CLI `0.167.0` | `/plan` `request_user_input` puts free-text answers in a separate `› ` notes editor opened by `Tab` on `None of the above`, not an inline field. | `codexNotes` parser + `fillCodexAnswer` arrow walk, `Tab` focus, empty check, bracketed paste, and echo verification. |
| Both CLIs | Large 60-call turns (122 Claude events; 120 Codex Code Mode call/result pairs) stress 64 KiB backward paging. | Verified contiguous cursor reassembly across bounded pages with zero `too_large` errors, gaps, or duplicates. |

### Agent channel CLI probes

`//cmd/noclip:real_agent_cli_probe_test` uses the same isolation and the pinned Claude Code
2.1.330 and Codex 0.167.0 binaries. See [channel-v2.md](channel-v2.md#10-probes).

- **V1 passed — Codex Stop assistant text.** In embedded mode the direct child hook received
  `{"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"First Stop fixture.\n\nSecond line."}`
  (selected fields). The next call, 30.1 ms later in the same `session_id` and `turn_id`, carried
  `stop_hook_active:true` and `last_assistant_message:"Continued Stop fixture."`. Both values
  matched the corresponding stub reply byte for byte after JSON decoding. The other input keys
  were `session_id`, `turn_id`, `transcript_path`, `cwd`, `model` and `permission_mode`.
- **V2 passed — silent PermissionRequest release.** In each case the hook was a direct child of
  the TUI and exited 0 with empty stdout and stderr after a fixture-controlled hold of about 2 s.
  - Claude `Bash` first showed “Do you want to proceed?” at +578 ms. At +2.04 s the hook was still
    alive and the dialog showed “1. Yes”. The dialog persisted after release at +2.05 s. Enter
    yielded `tool_result` with `is_error:false` and `content` starting with `claude-fixture`.
    Hook input included `session_id`, `transcript_path`,
    `cwd`, `prompt_id`, `permission_mode`, `effort:{level:"high"}`,
    `hook_event_name:"PermissionRequest"`, `tool_name:"Bash"`, `tool_input:{command,description}`
    and `permission_suggestions:[{type:"addDirectories",directories:[…],destination:"session"}]`.
  - Codex `Bash` and `apply_patch` showed “Would you like to run the following command?” and
    “Would you like to make the following edits?” about 56 ms after release. Enter produced the exec
    result `"output":"approved-by-fixture"` or the patch result `{}`. Hook input included
    `session_id`, `turn_id`, `transcript_path`, `cwd`, `model`, `permission_mode`,
    `hook_event_name:"PermissionRequest"` and `tool_name`. Exec sent `tool_input:{command,description}`
    and patch sent `tool_input:{command}` containing the unified patch text.
- **V3 partial — held approval screen and interruption.** During the initial hold the Claude Bash
  screen showed the command and “manual mode on · esc to interrupt”. Its dialog could surface before
  release (V2). In a separate hold, Enter on the dialog at about +1.19 s approved the command before the
  fixture released the hook. Codex showed “Working (… • esc to interrupt) · Running hook”. The
  patch preview showed “Added approved.txt (+1 -0)”. The exec command line appeared with the dialog
  on release.
  Esc and Ctrl+C each interrupted the turn and removed the hook by the first process poll 51–54 ms
  after the key, across Claude Bash and Codex exec and patch, with no tool result. Claude recorded
  SIGTERM in the hook and showed “Interrupted · What should Claude do instead?”. Codex showed
  “Conversation interrupted” and recorded `event_msg` with
  `payload:{type:"turn_aborted",reason:"interrupted",…}`. The key trials ran before the dialog
  appeared and no dialog appeared during the three-second post-release observation.
- **V5 partial — holds on other Claude permissions.** While PermissionRequest waited, Edit, Write,
  WebFetch and the MCP tool produced no result during the 400 ms observation window. Each forwarded
  the hook's custom denial to the next model request after the decision. ExitPlanMode also forwarded
  the denial in the probe and remains in observe mode by design. The NotebookEdit and MultiEdit
  fixtures produced a result without invoking PermissionRequest, so the probe supplied no hold
  evidence for those tools.
- **Held Codex denial reasons.** In embedded Codex, the next model request after rejecting an exec
  call or patch carried the message from the PermissionRequest deny decision. Observe-mode Reject
  uses Escape. In both approval menus this interrupted the turn and produced no next model request.
- **V12 partial — the call can appear after PermissionRequest.** The exact Ask can open before
  the coordinator finds the call row. The question watcher retries within the attributed session
  and uses the transcript's byte position at hook open to tell prior results from later ones.
- **V13 passed — Codex sandbox executable identity.** The socket probe did `stat` and `readlink`
  from the coordinator's UID and PID namespace while the fixture peer was still alive. From the
  peer upward, `codex-linux-sandbox → bwrap --as-pid-1 → codex-linux-sandbox → codex` had exe
  basenames `codex → bwrap → codex → codex`. Both Codex wrappers shared the same device and inode
  as the embedded TUI or, in daemon mode, the `codex app-server` executable. The daemon's parent
  was the starter TUI even when a second pane issued the command. All `stat` and `readlink` calls
  on the three wrappers succeeded in all six cases (embedded, daemon and second daemon pane,
  each with both network settings). With networking enabled, the coordinator's `SO_PEERCRED` PID
  matched the observed fixture peer in all three cases. The matrix took 12.7 s.
- **V14 passed — delivery during a foreground command.** Each `sleep 60` ran to completion at
  +60.003–60.006 s from its start marker. The stubs received no additional model request during
  the sleep. Claude showed the running Bash command and “ctrl+b to run in background”. Codex
  displayed “Working” and “1 background terminal running” while Code Mode awaited that shell session.
  - In the Claude Stop-only run, the sender received `sent msg_… in thread thr_…` at +5.432 s.
    The model got `foreground-finished` at +60.036 s and the `[hub] 1 new message` doorbell from
    Stop at +60.111 s. With Rewake, `SessionStart.wake` had rung by +5.468 s. The doorbell reached
    the model at +60.047 s in the same `tool_result` as `foreground-finished`, wrapped in a
    `<system-reminder>` with `<task-notification>` and “Stop hook feedback”.
  - In both Codex modes, `codex queue --resume` ran at +5.005–5.007 s and SQLite held a
    `UserInput` with `content:[{type:"text",text:…,text_elements:[]}]`. The `exec` result contained
    `foreground-finished` at +60.029 s. The Stop continuation reached the model at +60.057 s
    embedded and +60.060 s in daemon mode. The queued user message followed at +60.106 s and
    +60.112 s, respectively.
- **V15 partial — mid-turn context passed, question hash correlation failed.** Each turn ran three
  shell calls. The hook emitted a one-line `hookSpecificOutput.additionalContext` only on the
  second call. The next model
  request carried it on both pinned CLIs. A separate `UserPromptSubmit` notice appeared in the
  first request.
  - **Claude:** PostToolUse reached the selected user-role `tool_result` as appended text wrapped
    in `<system-reminder>`, prefixed `PostToolUse:Bash hook additional context:`. It was at
    `messages[4].content[0].content` in this fixture. UserPromptSubmit reached the first user-role
    message as a `text` block at `messages[0].content[6].text`, wrapped the same way with the
    `UserPromptSubmit hook additional context:` prefix. JSONL stored both as `type:"attachment"`
    with `attachment:{type:"hook_additional_context",content:[notice],hookName,toolUseID,hookEvent}`.
    PostToolUse also stored its stdout in `attachment/hook_success`. The `api-request-blob` rows
    carried the rendered model form. The Claude parser emitted no events for these records.
  - **Codex embedded:** the notices were standalone `role:"developer"` messages with one
    `input_text`, at `input[11].content[0].text` for PostToolUse and `input[7].content[0].text` for
    UserPromptSubmit. The complete short notice was their text. The rollout stored
    `response_item` with `payload:{type:"message",id,role:"developer",content:[{type:"input_text",text}]}`
    and `payload.internal_chat_message_metadata_passthrough` containing `turn_id`, `create_time`,
    `content_item_kinds:["hooks.additional_context"]` and
    `content_item_metadata:[{provenance:{type:"harness",hook:true}}]`. The Codex parser emitted no
    events for these rows.
  - **Size:** both events on both CLIs inlined 10,000 ASCII bytes and spilled at 10,001. Claude
    used `tool-results/hook-…-additionalContext.txt` and sent a `<persisted-output>` reminder with
    the path and first 2,000 bytes. Codex used `hook_outputs/<thread>/<id>.txt` in its temp directory
    and sent head and tail excerpts with a truncation warning and file path. The original text
    matched the saved files byte for byte in all spill samples through 2 MiB.
  - **Wall time:** 12 alternating measurements per command and agent timed the child invocation
    inside the same PostToolUse fixture hook. The installed noclip launcher versus `/bin/true`
    medians were 7.19 vs 1.53 ms on Claude and 7.71 vs 1.97 ms on Codex. Median paired increases
    were 5.48 and 5.59 ms. The installed launcher takes the current immediate-return path for
    PostToolUse, so these values measure launcher startup and exit.
  - **Terminal question:** Claude fired PostToolUse for `AskUserQuestion` with the same
    `tool_use_id` as PreToolUse. PreToolUse had `tool_input:{questions:[…]}`. PostToolUse added
    `answers:{"Which fixture color?":"Green"}` and `annotations:{}` inside `tool_input` and sent
    the answered object as `tool_response`. The canonical `{tool_name,tool_input}` hashes began
    `f3e175b1` and `7bc17011`, respectively.
- **V17 partial — daemon thread identity and idle wake.** The client upgraded the isolated daemon
  control socket to WebSocket, sent `initialize` with `capabilities:{experimentalApi:true}`, then
  `initialized` and `{"id":2,"method":"thread/start","params":{"cwd":"<project>","modelProvider":"fixture","approvalPolicy":"never","sandbox":"workspace-write"}}`.
  The reply's `result.thread` contained `id`, matching `sessionId`, `ephemeral:false`, `path`,
  `status:{type:"idle"}` and `turns:[]`. `codex resume <id>` first failed with `no rollout found`
  (`-32600`). The primer was
  `{"method":"turn/start","params":{"threadId":"<id>","input":[{"type":"text","text":"Prime the daemon thread"}]}}`
  (request ID omitted). After it completed, the same resume command attached. A prompt submitted
  in that pane appeared in the API-created thread's rollout.
  - **Hooks:** SessionStart, UserPromptSubmit, PreToolUse, PostToolUse and Stop were direct children
    of `codex app-server`. Each hook's `session_id` equaled `thread.id` across the API primer, the
    resumed pane's turn and the wake trials.
  - **Processes:** the app-server owned the sandbox process ancestry. `/proc/<pid>/environ` on the
    command contained `CODEX_SESSION_ID` and `CODEX_THREAD_ID` equal to `thread.id` and
    `CODEX_TOOL_CALL_ID` equal to the daemon `commandExecution` item ID. The shell and its wrappers
    shared the project cwd and the daemon's cgroup. Neither wrapper's argv carried the thread ID.
    A same-UID process can reproduce the environment strings, cwd and argv, and can share this
    cgroup. Kernel parentage and cgroup membership identify processes and groups, with no
    thread-level identity in either observation.
  - **API:** `thread/read`, `thread/items/list` and `item/started` expose thread and command item
    state. With `experimentalApi`, `thread/backgroundTerminals/list {threadId}` returned
    `{data:[{itemId,processId,command,cwd,osPid:null,cpuPercent:null,rssKb:null}],nextCursor:null}`
    for both pipe and PTY commands while live and `data:[]` after exit. The daemon's `itemId`
    matched `CODEX_TOOL_CALL_ID` and `processId` was a session handle. The generated protocol's
    `command/exec.processId` and `process/spawn.processHandle` are client-supplied and scoped to
    their connection. The probe found no daemon-provided PID mapping for the observed commands.
  - **Wake:** with `thread.status.type:"idle"` before each action, `codex queue --thread <id>
    --message …`, the same command with `--resume`, and `turn/start` reached the stub at
    99, 103 and 60 ms, respectively. Their replies were visible in the attached pane at the
    111, 119 and 121 ms polls, respectively. No screen matching was used for thread identity.

- **V18 passed — Claude records phone answers.** After the hook supplied `updatedInput.answers`,
  the transcript result carried the two answers in `toolUseResult.answers`. The exact Ask uses
  this result for its receipt. A terminal answer also produced a result and released the hook
  before a blocked status was needed.

## Known limitations

- **herdr 0.9.5:**
  - No `pane.output_changed` subscription and `revision` stays 0; polling misses transient and
    colour-only flashes between intervals.
  - No `error` agent status; `agent_session` is absent without optional hooks; ~100 ms internal
    status event delay; `pane.process_info` exposes foreground processes only.
- **Claude Code:**
  - Single-character ambiguity under the reverse-video suggestion cursor followed by a dim
    completion reads as empty (mitigated by post-typing echo check refusing `Enter`).
  - `toolUseResult` omits Bash exit codes in 2.1.316+.
  - Multi-select, preview-select, plan feedback, and permission amend notes stay on Screen + Keys
    (their commit mechanics are unverified). The `ctrl+g to edit` guard can conservatively hold
    plan buttons when a persistent editor footer is shown. Real MCP permission screen captures are
    unverified. Synthetic cases cover the shared permission grammar.
  - Double-Esc timing opening Claude's rewind menu is unverified.
  - `continued-in` chains, in-file `parentUuid` rewinds, and tool-result spill files are not yet
    implemented ([transcript-events.md §7](transcript-events.md#7-future-work)).
  - The 86,400 s `asyncRewake` timeout ceiling and socket allowlisting for Claude's Bash sandbox
    remain unverified. v1 uses Rewake, and the MCP channel path remains unimplemented. See
    [wake paths](channel.md#63-wake-path-for-an-idle-recipient) and
    [platform checks](channel.md#81-platform-checks).
- **Codex 0.167.0:**
  - Daemon mode provides no peer-to-thread API: two concurrent daemon panes sharing an identical
    latest prompt stay unattributed until their prompts diverge, and heuristic prompt matching is
    unsuitable for security attribution. Whether hooks and MCP servers descend from the daemon
    rather than the pane is unverified ([channel.md §9 L6](channel.md#9-later-phases-sketches-not-specs)).
  - Pre-filled Codex question notes refuse (`answer_field_busy`; no clear loop is implemented);
    multi-select and non-notes free-text prompts remain on Screen + Keys.
  - `history_base` rewind chains emit `boundary{rewound}` without serving earlier retained segments;
    Codex child-thread stream discovery and inter-agent sender attribution are unimplemented.
  - Rollout schemas drift across minor versions and depend on running the drift test on upgrades.
- **Screen, redaction, and input:**
  - An operator typing directly at the terminal is outside the coordinator's `flock`, leaving a
    narrow race between the final pre-Enter screen read and the keystroke.
  - Redaction matches structured secret patterns only (not arbitrary unshaped passwords or secrets
    split across separate JSON leaves), and wrapped-secret propagation can mask one adjacent token.
  - Embedded Unicode 16 width tables do not perform full grapheme-cluster shaping.
  - Multi-root `CLAUDE_CONFIG_DIR` / `CODEX_HOME` discovery from `/proc/<pid>/environ` is not yet
    implemented.
- **Client, platform, and security:**
  - Physical mobile PWA behaviour — real APNs/FCM delivery, iOS Home Screen keyboard `dvh` overlay,
    iOS Safari button focus, `field-sizing: content` on iOS, background resume, and network
    transitions — is unverified.
  - Automated browser tests cover Chromium only (Firefox profile and WebKit host library closures
    are not wired).
  - Linux x86_64 test fixtures and Chromium's host shared libraries remain host assumptions
    ([build.md](../build.md#chromium-host-requirements)); the static `linux/arm64` coordinator is
    cross-built and ELF-checked. Runtime tests cover amd64.
  - Same-UID processes share host trust boundaries (herdr socket, config files, `hub.db`, `ptrace`)
    until per-agent sandboxing or separate UIDs are introduced ([channel.md §3.4](channel.md#34-residual-risks)).

### Codex daemon configuration (V16)

Codex 0.167.0 warned that it ignored top-level `daemon_auto_start = false` in `config.toml`.
With that file setting and no launch flags it still connected to the shared daemon, and
`noclip whoami` returned exit 3 `codex_daemon`. Launch with `codex --no-daemon` for embedded mode.


### Codex compaction hooks (V20)

In an embedded Codex 0.167.0 session, manual `/compact` sent a streaming
`POST /v1/responses` with request kind `compaction` to the loopback stub and
wrote a `compacted` rollout row. When the next user prompt was submitted,
Codex fired SessionStart with `source:"compact"`, then UserPromptSubmit.
SessionStart additional context reached that model request. The channel
uses the same compaction rule for both CLIs.

The manual `//cmd/noclip:real_agent_cli_probe_test` target includes
`TestRealCodexCompaction`.
