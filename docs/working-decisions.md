# Working decisions

Decisions that the owner hasn't confirmed. [decisions.md](decisions.md) holds the ones the owner has confirmed
(see [how that file works](decisions.md#how-this-file-works)). Most of this file predates them. Where it conflicts with
[decisions.md](decisions.md), decisions.md wins, and the entry here should be updated or removed.

Most of what follows was written when noclip only watched agents in herdr panes, and holds for that part. Agents that
noclip runs itself, on Host and in boxes, are in [boxes.md](design/boxes.md) and [api.md](design/api.md) §2.9.

Key product and architecture decisions. The details live in `docs/design/`.

## Goal

A phone hub for TUI coding agents (Claude Code, Codex) running under herdr. It has to be usable on a
phone, or from a laptop on a slow link:

- The agent list across machines, with status (blocked first).
- A transcript view built for phones: the main view.
- A terminal screen snapshot: the fallback, mainly for approval and question dialogs.
- A composer with local echo (a text field plus Send), a key pad, and buttons parsed from dialogs.
- Push notifications on blocked and done.

Inspiration: collie (https://github.com/AltanS/collie, MIT). We are **not** forking it.

## Topology

- The hub runs on an always-on box that also runs herdr. **The slow link is client (phone or laptop)
  to hub.** Links from the hub to machines are usually fast, but slow ones should work too.
- **Machines.** A machine is anything the operator's ssh config reaches: another Unix user on the
  same host, a sandbox behind `ProxyCommand`, or a real remote host. The machine list merges Local,
  herdr profiles (`herdr machine list --json`), and configured profiles in `noclip.toml`.
- **Test boundary:** "ssh gives us a shell". The transport is just a command prefix (`ssh <target>`).
  Most tests swap it for a local shell with its own HOME. One smoke test uses a real sshd that we
  start ourselves.
- **Backend: herdr TUI 0.9.5**. herdr-core (`hc` 0.1.16) is a separate
  product, and the TUI doesn't run on it. Its socket is machine-aware, but it lacks colour reads,
  revisions, session ids and typing without Enter. 0.9.5 has `ansi` reads, `send_text`,
  `agent_session` (null unless herdr's agent integrations are installed) and `pane.process_info`.
  Keep the herdr client in one narrow Go package so a core backend could be added if the TUI ever
  moves onto core.
- **Output-change events are in the 0.9.5 schema but not implemented** (verified live). Subscribing
  is rejected, `events.wait` answers "currently supports pane agent status matches", and
  `revision` stays 0. Screen changes therefore come from **hashing the visible text**, polled only
  for panes a client is viewing and on status changes. Inputs are tied to content hashes, never
  revisions. Upstream ask: implement `pane_output_changed`.
- Status events take about 100 ms inside herdr itself; ssh adds nothing measurable.

## Components

- **Coordinator (Go).** Started per machine as `ssh <target> coord --stdio`. One long-lived channel
  carries many requests and streams.
  - It lives only as long as the channel: no daemon, no listening port, ssh is the only auth.
  - It keeps no state.
  - It talks to the local herdr socket, finds and tails transcripts, and **parses transcripts on the
    machine**.
  - The hub pushes it to each machine, named by content hash (`~/.cache/<proj>/coord-<sha>`), as a
    static binary for linux amd64 and arm64. Local runs the same binary without ssh.
- **Hub (Go).** Serves the PWA, pairs devices, sends Web Push and keeps the hub's state. It shares
  Go packages with the coordinator, so where parsing runs is a deployment choice.
- **Client (TypeScript in the browser only).**
  - Built with Lit and `@lit-labs/signals`.
  - The client does little logic. The server turns terminal colour codes into styled runs, computes
    diff hunks and detects dialogs. The client renders, turns markdown into display, caches
    transcripts in IndexedDB keyed by position, keeps drafts and runs a service worker.
  - Agent text only ever becomes **text nodes**, never innerHTML.
  - The dependency-free Markdown parser in `web/lit/markdown.ts` produces a syntax tree.
    It is adapted from Collie’s `web/src/lib/markdown.ts` under the MIT license.
    See [COLLIE-LICENSE](../web/lit/public/COLLIE-LICENSE).

## Transcripts

- **Claude Code and Codex first.** Port only the parts we display to Go.
- Collie's `bridge/journal/` (MIT) is the reference. Its fixtures become our golden tests, with
  attribution.
- The tagged test in `internal/transcript/drift_test.go` parses real transcripts and counts
  unknown record types to detect format drift.
- A transcript is located through the agent's session id or path, which herdr reports. Ignore a
  session whose agent doesn't match the pane's agent.
- **Positions:** file identity plus a byte offset. Event ids come from the offset. A shrunk file
  means truncation.

## Data model

Rule: **the hub stores only what has no other home.** herdr owns live state and the transcript
files own conversations. The coordinator stores nothing.

- **Identity.**
  - Machine: the herdr machine profile id, or `local`. Not the label.
  - Live agent: machine plus terminal id.
  - Conversation: machine plus agent kind plus session id.
- **Hub SQLite** (pure-Go driver):
  - Devices.
  - Push subscriptions and notification rules.
  - **Send log.** Each input carries a request id the client made, so retries are safe. Each input
    is tied to the screen revision or hash it was aimed at, and the hub refuses it if the screen
    changed. It is also the audit trail.
  - Session sightings: herdr forgets closed panes.
  - Notification dedup.
- **Hub secrets** (push signing keys, session key) go in a separate file with tight permissions.
- **Settings** are a hand-edited TOML file.
- **Client IndexedDB:** the device credential, the transcript cache with positions, drafts, read
  markers and preferences. The cache has a size limit, and unpairing clears it.
- **Not stored:** copies of herdr state, transcript text on the hub, screen text.

## Design ideas taken from Collie

- **"Ask" protocol.** Each answerable dialog gets an id tied to a hash of its content and the
  screen it was read from. The screen is re-read before any key is sent. For arrow-key menus: walk,
  read back, commit.
- Composer with offline and held states, drafts, a key pad, connection-health
  indicators, push notification text.

## UX decisions

See `docs/design/ux.md` §13.

1. **Each input is tied to what the user saw:** accepted. The hub owns a screen profile per agent,
   including which rows a stable screen hash ignores (spinners, timers, token counters). Profiles
   are Go code tested against captured screens.
2. **Text sent while the agent works** is held by the hub (it's the send log) and delivered when the
   turn ends. We don't use the agent's own queue: it behaves differently per agent and we can't see
   inside it.
3. **Turn end on herdr 0.9.5:** the agent leaves `working` for `idle` or `done`, and
   `completion_seq` counts turns. **`blocked` does not release queued text,** so queued text never
   lands in a dialog (api.md §5.7).
4. **Typed answers to question dialogs:** ship Claude Code
   AskUserQuestion's Type something row on single-choice questions and wizard steps, using
   Collie ADR 0113's measured empty-digit / filled-field walk / verified clear / exact echo recipe.
   Multi-select, plan feedback, permission amend notes and Codex free text remain Screen fallbacks;
   those fields have different or unmeasured commit semantics.
5. **Read markers per device:** yes, on the client.
6. **Clients may report which conversation is on screen**, so pushes for it are skipped. The hub
   keeps this in memory only, and it expires when the connection drops.
7. **History search:** don't store prompts on the hub. Sightings store herdr's terminal title (the
   agent sets it, e.g. Claude's session title) as the label. Full-text search is later, on demand
   through the coordinators.

## API decisions

See `docs/design/api.md`.

1. **Unsent text in the agent's own input box** (typed at the laptop) blocks phone sends. Refuse
   and keep the phone's text; never clear the box.
2. **Queue limits:** at most 8 per agent and 4 MiB per hub. The configurable expiry defaults to
   **24 h** because a blocked agent can sit unanswered overnight. On expiry the phone shows
   the text as expired, and the client still has it.
3. **One "needs you" push per blocked period**, not one per dialog. This supersedes ux.md §9.
4. **The "Errors" notification switch is hidden on herdr 0.9.5:** herdr 0.9.5 has no error status.

## Known gaps

- **Codex child streams are not discoverable yet.** Web extensions, subagent lifecycle events,
  inter-agent text and bookkeeping now map to the transcript model; child-stream navigation
  and sender attribution remain future work. Strict drift checks guard newly introduced types.

## Build

- `bazel test //...` is the one way to verify. herdr and the agent CLIs used by tests are pinned.
- The shipped hub binary embeds the coordinator binaries. It serves the separately built Lit
  assets from the `--assets` directory and uses external herdr and OpenSSH installations.
- Unix socket paths are limited to 108 bytes, so test sockets live under a short `/tmp` dir.
- Collie (MIT) is credited where code or fixtures were ported in `internal/transcript/`,
  `web/lit/markdown.ts`, and `testdata/collie/`.

## Ask confirmation

Every Ask option now selects first and Send confirms it, including `approve_always`.
This was chosen over a four-second second-tap arming gesture.

## HTTPS through Tailscale Serve

Deploy the hub behind `tailscale serve` using an absolute Unix socket, created 0600
under a parent that is not group- or world-writable. This blocks direct connections
from other local accounts. A non-empty `tailscale_logins` list requires that socket
and an HTTPS public URL, and checks Serve's verified `Tailscale-User-Login` on every
request using ASCII case-insensitive comparison without normalization. It blocks
other accounts through the HTTPS name; same-machine and tagged-device requests lack
identity and receive 403. Pairing, signatures, Host and Origin checks still apply.
The Lit app requires a secure context before starting, including in mock mode, and
uses `crypto.randomUUID()` directly. See [deployment](build.md#deploy-behind-tailscale-serve).

## Hard transcript frame budgets

Transcript byte limits take precedence over turn boundaries: pages may begin mid-turn.
Count the full marshalled page plus the hub's measured routing envelope, with 64 KiB
for pages/watches and 20 KiB for fetched text. Always consume at least one row. Keep
oversized body previews fetchable with `More`; if row structure alone is too large,
use one notice with a handle for the entire JSON row. Scope agent metadata
to each page's calls and merge it in the client. Large diff fetches use paginated JSON
text. Read failures use shared recovery sentences and a connected app offers Dismiss.

## Composer suggestions are not input

Pass the parsed styled grid into screen profile analysis. A composer's input is
empty when the region after its glyph through its continuation rows has no
non-space, non-dim cells. Paste placeholders always count as input, including
dim placeholders. Input text and paste fragments exclude dim suggestions, so a
typed prefix still blocks sends and its completion suffix cannot affect echo
matching. Every input analysis receives a grid. Codex input emptiness depends on cell style
independently of the suggestion wording.

- Treat the undimmed reverse cell immediately after the prompt's following space as placeholder only when its next cell is dim and non-space; accept the single-character ambiguity, with post-typing echo verification preventing submission of a mismatched draft.
