# Transcript formats and browser measurements

## Transcript formats and quirks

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
  `<task-notification>`) and `<pasted_content id="...">` wrappers.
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

### Framing and drift detection

- **Byte-exact reader:** raw `\n` framing, byte offsets, `bufio.Reader` (never `bufio.Scanner`),
  `MaxRow` 64 MiB, JSON decoder nesting depth capped at 256. Trailing partial rows are never parsed
  in `tail`, `before`, or `since`. Rows exceeding `MaxRow` emit `notice{row-too-large}` and are
  skipped without halting a scan.
- **Text is not altered:** string leaves, including object keys in `answers` and `changes`, reach
  classification, title cutting, diffing, and clipping as decoded. Wire byte offsets and
  `More.Bytes` refer to the original UTF-8 text. `fetch` rounds mid-rune offsets forward and errors
  if `limit` cannot fit the next rune.
- **Format-drift test:** `bazel test //internal/transcript:drift_test --test_env=NOCLIP_DRIFT_TEST=1 --test_output=all`
  audits local transcripts read-only through the production parsers, printing only counts and
  type-shaped names (`^[A-Za-z0-9_.:-]{1,64}$`). `--test_env=DRIFT_STRICT=1` fails on unknown
  record types or names. Run it after upgrading Claude Code or Codex before changing mappings.

### Transcript wire reduction

Aggregate-only measurements on real logs (trimmed compact JSON + gzip, [transcript-events.md §4.1](transcript-events.md#41-measured-size)):

| Log class | Raw → Trimmed | Trimmed → gzip |
|---|---|---|
| Claude main sessions | 7.8–8.4% of raw | 2.5–2.6% of raw |
| Claude subagent files | 9.7–10.2% of raw | 3.0% of raw |
| Codex rollouts | 11.5–13.4% of raw | 2.8–3.0% of raw |

Filtering bookkeeping and trimming in the hub cuts ~90% of raw bytes, and gzip shrinks the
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
