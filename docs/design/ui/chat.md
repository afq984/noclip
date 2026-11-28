# Chat mode and exact approvals: UI design

These proposed features extend the [UI design](design.md).

- **A. Chat mode.** An opt-in, per-agent channel between the owner and an agent, with
  attachments. It is built on the agent channel (`../channel.md`, phases L3 and L4).
- **B. Exact approvals and questions.** Approvals and questions read from hooks (`../channel.md`
  L1) instead of the terminal screen, so commands, diffs and options arrive whole.

Mockups are in `mockups/` (`chat*.html`, `agents-chat.html`, `approval-bash.html`,
`approval-edit.html`, `question-rich.html`, `exact-states.html`). They use only `tokens.css` and
`components.css`; the new rules are the section "chat mode and exact approvals" at the end of
`components.css`.

**Where chat lives: a first experiment.** §1 A2 specifies a **single scrollback with filters**
(All · Chat · Log). All merges a transcript with its conversation’s messages and uses exact slots
where known. The **separate Chat view** (§6.1) is the alternative to
try next; §6 also keeps the plain mixed layout. The filter's mockups are `chat-filter-*.html`;
`chat.html`, `chat-question.html` and `chat-attach.html` show the All filter's content without the
filter row.

## 1. Decisions

### A. Chat mode

**A1. The switch lives in the conversation's ⋯ sheet, per agent.**
- ⋯ opens the existing conversation sheet. A **Chat with ‹name›** switch row now sits above
  *Jump to prompt*.
- The explanation under the label: "‹name› reads your messages between turns and can message you
  back. To type into the terminal, pick Log or use Screen."
- Why: chat is per agent and rare to change, so it belongs with the conversation's settings, not
  on every screen. A second way in appears where it matters: an agent that tried to message the
  owner while chat is off shows **Turn on chat** on that row (A8).
- While chat is on, the composer's hint line always starts with **Chat** or **Terminal**, so the
  state is visible without opening ⋯.

**A2. One scrollback with a filter: All · Chat · Log (first experiment).**
- **All** merges one transcript with the messages the hub associates with that conversation.
  The transcript supplies the order of its own events and the slots for chat elements (A2b).
  With no readable transcript, All uses the Chat layout.
- **Chat** pages the hub's owner chat history for this agent using `chat.history`. It includes
  messages both ways, tagged replies (A2c), questions, delivery states and attachments across
  the agent's transcript sessions. It includes a “New conversation” divider when a message
  belongs to a different transcript session.
  - A message with a known slot has a quiet **Show in context** action that opens All at that slot.
  - While the first page loads, the edge shows “Loading chat…”. Older pages load through
    **Load earlier messages**, with “Loading earlier messages…” during the request. The edge
    reads “Start of chat” when there are no earlier pages.
- **Log:** the raw transcript. A2b and A2c are not applied: `noclip msg` calls show as Bash
  steps with their output, a tagged reply is plain prose, and pending cards are hidden.
- **The filter row:**
  - Shown only while chat is on, and only in the Transcript view (never in Screen).
  - Placement: a tab row pinned between the header and the transcript, 44 px tall (36 under
    `pointer: fine`), with a 2 px `--accent` underline on the chosen tab and an unread count on
    "Chat" while the filter is Log.
    - Not in the header, which is full on a phone.
    - Not in ⋯: the filter also picks where Send goes (A3), so it must always be visible.
  - "Log", not "Transcript", so it doesn't clash with the Transcript | Screen view control.
  - It is remembered per agent on this device, default All. Opening a message from a push or the
    list while the agent's filter is Log switches it to All.
- **Scroll anchoring on a switch.**
  - **Anchor:** the topmost element at least half visible. Find the nearest element visible in
    both filters and keep it at the same distance from the top.
  - **Counterparts:** a chat element and its raw call (or, for a tagged reply, its prose) are the
    same element in Log.
  - **Hidden going to Chat:** a non-chat element maps to the next chat element in the stream, else
    the previous one.
  - **Pending cards** have no Log counterpart; anchoring on one in Log goes to the bottom.
  - Within 48 px of the bottom, the view stays at the bottom. There is no animation.
- **Chat off:** no filter row, and nothing changes from the design without chat.
- **Why this is the experiment:** it keeps messages next to the work they refer to in All, offers a
  messages-only view in Chat, and keeps a raw log that types into the terminal.

**A2b. Slots: where each chat element sits.** Each message renders once. A message at a known
slot replaces its matching transcript row.

| Element | Slot |
|---|---|
| agent → owner (`send`, `ask`) | at its `noclip msg` call, in place of the tool row (`.chat--in`, or the question card) |
| owner → agent | at the `inbox`/`show`/`wait` call where the agent read it (`.chat--out`); several messages read by one call share the slot, in output order |
| the agent's reply | an explicit `send`/`reply` to the owner at its call; otherwise the final assistant text of the turn that read the owner's message, tagged as the reply (A2c) |
| owner messages without a read position that are still unread | at the bottom, after the working row, with their delivery state and controls (§2.3) |
| bodies, images and files the transcript only references (piped bodies, `--attach`) | joined from the hub's store by message id; transcript text is never parsed for bodies |
| agent messages in the same output, and `send`/`reply` to an agent | one **Message** row each (A7); All and Log only |
| `send --to owner` refused with `chat_off` | a **Message** row with the chip "Chat off" (A8); All and Log only |
| doorbell text and the SessionStart context | nothing, in every filter |
| any other refusal or failed CLI call | a normal Bash step |

A chat element breaks a step group in two, with steps before and after the element. A recorded
position or a loaded transcript reference anchors its message. All places the remaining read
owner messages and agent messages by time between anchors. Placement can change as earlier
transcript pages load.

**A2c. The reply tag.** When the turn that read an owner message ends without an explicit
`noclip msg send`/`reply` to the owner after the read, that turn's final assistant text is
**tagged as the reply**.
- In All and Chat it renders once, in place, as an agent card (`.chat--in.chat--reply`): the chat
  icon, **‹name›**, "· reply", the time, then the text as `.prose`. An explicit `reply` uses the
  same "· reply" head; a new `send` reads "· to you".
- In Log it is plain prose, as the transcript has it.
- The tag arrives when the turn ends (Stop). Until then the text is ordinary prose, and in the
  Chat filter it appears only once tagged. Restyling it doesn't move it.
- A turn whose last item is a tool call has no final text and no tag. The owner message then shows
  only "✓✓ Read".

**A3. The filter decides where Send goes** (Transcript view). With chat on:
- **All** and **Chat** send through the channel.
- **Log** types into the terminal, as the composer does without chat.
- **Screen** always types into the terminal.
- One rule covers it: *Send goes to chat whenever messages are on screen; hide them (Log, Screen)
  and it types into the terminal.* There is no separate route toggle: that would be a second
  three-way control for the same decision.
- Three signals make the route obvious:
  - **The hint line is always shown with chat on.** It starts with **Chat**, **Terminal**,
    **Queue**, **Hold** or **Type** (§2.2).
  - **The placeholder:** "Chat with ‹name›…" (All, Chat) or "Type into ‹name›'s terminal…" (Log,
    Screen).
  - **The attach button** appears only on the chat route.
- Chat sends never wait for the turn on the client (no Queue state); offline, they are Held on the
  device like terminal sends. The hub takes them even during an open dialog. Send keeps the arrow
  icon in every chat state except offline (Hold).
- A draft starting with "/" in All or Chat warns: "**Chat** · slash commands need the terminal:
  pick Log". It is not rerouted.

**A3b. Delivery states** sit on the owner's message: Sending… → ◷ Queued → ✓ Delivered (the
doorbell rang at the agent's stop, or a wake) → ✓✓ Read ‹time› (the agent pulled it). Held, Not
sent, Not delivered and Expired cover the failures (§2.3). Sending, Held, Queued and Delivered
use a dashed border. A message without a read position remains at the bottom until read. All
then uses its slot or places it by time (A2b).

**A4. Agent→owner messages** are a bordered card:
- a head row: the chat icon, **‹name›**, "· to you", and the time;
- the markdown body, using the transcript's own renderer and `.prose`;
- then images, then files.
- **Images:** one image keeps its aspect ratio, at most 240 px tall. Two or more make a two-column
  grid of 120 px crops: at most 4 cells, and the 4th shows "+N" over a scrim. Tap (click) opens
  the full-size viewer, which has the file name, size, sender and time, Download and Close, plus
  ‹ › and "2 of 3" when there are several (keys ← → Esc).
- **Files:** one 52 px row each, with an extension tile, the name (ellipsis), "48 KB · text" and a
  44 px Download.
- **Questions to the owner** render inline as a card with an amber border, built from the Ask
  card's options: select, then Send, a typed "Type an answer…" row, and the same keyboard rules.
  - Why inline rather than in the dock: the dock belongs to the terminal's dialog, which can be
    open at the same time. A chat question doesn't block the terminal, and inline it keeps its
    place in the conversation.
  - When it scrolls out of view, a 44 px pill "▲ ‹name› asked you · Show" floats above the dock.
  - A message with `awaitsReply` but no options renders as the same card with only the typed row.

**A5. Owner attachments.**
- **The button:** a 44 px paperclip on the left of the composer row. It is shown only on the chat
  route and opens `<input type="file" multiple>`. On a phone the system sheet offers camera,
  photos and files, so no custom sheet is needed.
- **Desktop:** the same picker, plus paste (an image from the clipboard becomes
  "Pasted image 14:03.png") and drop onto the conversation pane, which shows a drop target.
- **Pre-send chips** sit in a tray above the field, each 44 px tall and at most 176 px wide (two
  fit at 390 px). The tray scrolls sideways.
- **Errors:** a chip that can't be sent turns red with the reason ("Too large · max 10 MB",
  "Can't send .zip files"). Send stays disabled, and the hint says why, until the chip is removed.
- **Phone photos** are re-encoded by the hub, so EXIF is stripped (channel L4).

**A6. Notifications and the list.**
- **Plain chat messages:**
  - They push: title "‹name› sent you a message", body the first line with markdown stripped,
    "· N images" or "· N files", then "· machine", cut at 120 characters.
  - Bursts share the agent's tag, so the newer push replaces the older one: "‹name› sent you 3
    messages", with the newest first line as the body.
  - They do not count as **Needs you**. Instead the row gets an indigo count badge, and line 2
    reads "**New message:** ‹first line›" at full contrast.
- **Questions** (options, or `awaitsReply`) do count as Needs you. Their state word is
  "Has a question" and line 2 is "‹machine› · Asks in chat: ‹question›". They push like
  questions: "‹name› has a question".
- Why: Needs you means "the agent can't go on without you". A report is not that, and counting
  it would make the Needs-you count unreliable.
- **Presence rules** are unchanged: no push for a conversation in use; Show message text off gives
  "‹machine› · Claude Code".
- **Settings** gets a "Chat messages" switch (default on) under Notifications.

**A7. Agent↔agent traffic is shown, compactly, inside each agent's transcript.** One tool-style
row per message:
- the content: "Message", "→ builder" or "← planner", the first line, and a chip ("read",
  "replied", "waiting", "queued" or "✕ ‹refusal›");
- expanded: the body, plus the reply and an "auto-reply" note when there is one.
- The transcript supplies the message text. Hub records supply the labels, chip, and
  auto-reply note. A row with no record omits those facts.
- A hub-wide thread view is **deferred**. The rows already show what each agent sent and got,
  where it happened. A combined view needs thread data the UI doesn't have, and it only pays off
  with many managed agents.

**A8. An agent that messaged the owner while chat is off** shows one **Message** row with the
chip "Chat off", expanded by default:
- the text it tried to send;
- the note "‹name› tried to message you, but chat is off for ‹name›. It was told chat is off and
  carried on.";
- a **Turn on chat** button, which opens the ⋯ sheet scrolled to the switch.
- There is no push, no badge and no Needs you: the owner chose chat off.

### B. Exact approvals and questions

**B1. The Ask card shows the full input**, structured by tool, using the card, dock, and
collapse rules in [design.md](design.md).

| Tool | Question line (`.ask-q`) | Subject |
|---|---|---|
| Bash | the call's `description`, else "Run this command?" | the command in a mono panel, clamped; a row with **Show all · N lines** on the left and "in ‹cwd› · timeout ‹n› min" (plus "· background") on the right |
| Edit | "Make this edit to `path`?" | the diff with its file header (path, +a −r), clamped; "replace all" adds "· every match" to the header chip |
| MultiEdit | "Make N edits to `path`?" | one diff; each edit starts with a hunk row "Edit 2 of 3 · line 77" |
| Write | "Create `path`?" or "Replace `path`?" | new file: line-numbered content with the header chip "New file · 18 lines"; replacing: a diff against the current file when the hub has it, else the content with "Replaces the file · 18 lines" |
| WebFetch | "Fetch from `host`?" | the URL (mono, host in 600, wraps anywhere), a "Prompt" label, then the prompt as a quote |
| MCP | "Use `server › tool`?" | "Server `x` · Tool `y`", then the input as pretty-printed JSON (2-space indent; keys in `--accent-text`, punctuation in `--text-muted`), clamped |
| Codex exec | the `reason`, else "Run this command?" | the argv joined with shell quoting; "in ‹cwd› · sandbox: ‹policy›" |
| Codex apply-patch | "Apply these changes to N files?" | one step row per file ("Update", "Add", "Delete", "Move"; path; +a −r), the first expanded with its diff clamped; "Also allows writes under `root`" when `grantRoot` is set |
| any other tool | "Use ‹tool›?" | the input as JSON, as MCP |

**Clamping is by visual lines.**
- Commands show 4 lines on a phone and 8 from 900 px (`--cmd-lines`). Diffs, JSON and file
  content show 8 and 12 (`--code-lines`).
- **Show all · N lines** appears only when the content overflows. N counts logical lines.
- Expanded, the subject shows everything, the card scrolls (still capped at 55 dvh), and the
  button reads **Show less**.

**B1b. Send is always visible.** The action row (Screen, Esc, the count, Send) is pinned to the
bottom of the card's scroll area, with a hairline on top and the card's background, and the body
scrolls under it.
- This applies to every expanded Ask card, including screen-read cards, and to the inline chat question
  card (pinned to the bottom of the transcript while the card is partly in view).
- Why: a full command or diff fills the 55 dvh cap, and an answer must never need a scroll to
  reach Send.

**B2. Answers: select, then Send. The options come from data.**
- The hook source sends `Yes` / `No` for Claude and `Approve once` / `Reject` for Codex.
  `approve_always` is never offered (channel.md L1; see question 3).
- An option with `reason: true` grows a field inside its row when selected. The hook must
  forward the reason to the model.
  - Claude's No uses the placeholder "Tell Claude what to do instead" and the note
    "Optional · Claude gets it with the No".
  - Codex's Reject uses "Tell Codex what to do instead" and the note
    "Optional · Codex gets it with the Reject".
  - 44 px tall, it grows to 4 lines; Enter sends.
  - The deny and its reason go together in one answer. That replaces today's two-step
    `deny_feedback`.

**B3. Questions with the full payload** (AskUserQuestion from the hook):
- **One question per block.** A block is a header chip (12/16, 600, pill), then the question
  (15/24, 600), then "Choose any" (13 px, muted) for multi-select.
- **Options** show a description under the label (13/20, muted). Multi-select uses checkboxes.
- **Typed answers:** "Type an answer…" is always the last option, a radio or a checkbox.
- **Previews:**
  - when any option has a `preview`, a panel "Preview · ‹label›" shows the chosen option's
    preview, or the first option's while nothing is chosen;
  - its text is monospace, 13/20, and scrolls after 16 lines;
  - the panel sits beside the options when the card is at least 600 px wide (a desktop dock) and
    below them otherwise. It's a container query, so the card's width decides, not the window's.
- **Several questions** stack in one card, divided by a hairline. Send reads **Send answers**,
  next to "1 of 2 answered", and is enabled once every question has an answer.

**B4. States.** Pending, sending, and answered follow [design.md](design.md). Exact cards add these states.
- **Answered at the terminal:** the receipt "Answered at the terminal · 14:05", from
  `answered_elsewhere`.
- **Unknown (the agent's machine was lost):**
  - the options lock, Send is disabled and only Screen stays;
  - a note: "Lost contact with ‹machine› at 14:02. This prompt may already be answered; it
    updates when ‹machine› is back.";
  - the collapsed bar turns neutral: a dashed-ring mark, `--bg-subtle`, and "Unknown" on the
    right.
- **Fallen back to the screen (the hook timed out):**
  - the card switches to the screen-read version, with the note "The hub lost its direct link to
    this prompt (the hook timed out). Answer through the screen now." and the provenance line
    (B6);
  - the choice is cleared and the card is inert for 600 ms, as for "prompt changed".

**B5. The collapsed bar** uses the 44 px layout in [design.md](design.md). Its title, by tool:

| Tool | Bar title |
|---|---|
| Bash | the description, else the first command line |
| Edit / MultiEdit / Write | "Edit `path` · +a −r" / "N edits · `path`" / "Create `path`" or "Replace `path`" |
| WebFetch | "Fetch ‹host›" |
| MCP | "‹server› › ‹tool›" |
| Codex exec / patch | the first command line / "Patch N files · +a −r" |
| Question | the first question; with several, "N questions · ‹first question›" |

**B6. Provenance: label only the screen.**
- A card read from the screen gets a 13 px line under its subject: "**From the screen** · long
  commands may be cut; check Screen."
- Exact cards carry no badge.
- Why: exact will be the normal case, and a badge on every card is noise the owner learns to
  ignore. The screen case is the one that needs care, so only it speaks.

## 2. States

### 2.1 Chat switch (`button.switch-row[role=switch]`, ⋯ sheet)

| State | Switch | Line under the explanation |
|---|---|---|
| Off | off | (none) |
| On | on | "On since 14:02 · ‹name› has read every message", or "· 2 unread" |
| Turning on / off | the target position, `aria-busy`, `aria-disabled` | 16 px spinner + "Turning on…" / "Turning off…" |
| Failed | back to the previous position | danger, `role=alert`: "Couldn't turn chat on: ‹reason›. Try again." |
| Unavailable, no hooks | off, disabled | "Needs the hub hooks: run `noclip integrations install` on ‹machine›. Codex agents connect after their first turn." |
| Unavailable, Codex daemon | off, disabled | "Not available for Codex in daemon mode: start it with `codex --no-daemon`." |
| Offline | the last known position, disabled | "Offline · needs the hub" |
| Agent ended | the row is not rendered | — |

Turning chat off needs no confirmation. Messages already sent stay deliverable, and open
questions to the owner close ("Closed · chat was turned off").

### 2.2 Composer with chat on

| Where | When | Send (word, icon) | Hint (13/20, one line) | Placeholder | Attach |
|---|---|---|---|---|---|
| All or Chat | agent idle | Send, arrow | **Chat** · ‹name› gets it now | Chat with ‹name›… | shown |
| All or Chat | working or blocked | Send, arrow | **Chat** · ‹name› gets it when its turn ends | same | shown |
| All or Chat | agent's machine unreachable | Send, arrow | **Chat** · ‹name› gets it when ‹machine› is back | same | shown |
| All or Chat | this device offline | Hold, tray | **Hold** · offline; sends when you reconnect | same | shown |
| All or Chat | draft starts with "/" | Send, arrow | **Chat** · slash commands need the terminal: pick Log (the word in `--attention-text`) | same | shown |
| All or Chat | an upload is running | Send disabled | **Chat** · waiting for N upload(s) | same | shown |
| All or Chat | a chip has an error | Send disabled | **Chat** · remove the file that can't be sent (attention) | same | shown |
| Log or Screen | idle | Send, arrow | **Terminal** · typed into ‹name›'s terminal, not chat | Type into ‹name›'s terminal… | hidden |
| Log or Screen | working | Queue, clock | **Queue** · types into the terminal when the turn ends | same | hidden |
| Log or Screen | dialog / offline / key pad | Queue, Hold or Type | as without chat | same | hidden |

With chat off, the composer follows [design.md](design.md) and [Phone UX §5.1](../ux.md#51-layout-send-and-keys).

### 2.3 The owner's message (`.chat--out`)

| State | Head, right side | Caption under the block | Border |
|---|---|---|---|
| Sending | 16 px spinner + "Sending…" | — | dashed |
| Held (device offline) | "◷ Held" | "Sends when you are back online · expires 14:32" + **Cancel** | dashed |
| Queued | "◷ Queued" | "‹name› gets it when its turn ends" + **Cancel** | dashed |
| Delivered | "✓ Delivered" | — | dashed (still pending at the bottom) |
| Read | "✓✓ Read 14:06" (`--text`) | — | none |
| Not sent (refused) | "✕ Not sent" (danger) | the reason (danger) + **Retry** | none |
| Not delivered (`agent_gone`) | "✕ Not delivered" | "‹name›'s pane closed before it read this." + **Copy text** | none |
| Not delivered (`agent_restarted`) | "✕ Not delivered" (danger) | "‹name› restarted before reading this." + **Copy text** | none |
| Cancelled | "Cancelled" | — | none |
| Expired (24 h) | "Expired" | "Not read within 24 hours." + **Send again** | none |

Cancel is offered only while the message is held or queued, never once the doorbell has rung.
Sending, Held, Queued and Delivered are pending cards at the bottom (A3b). An unread message stays
there if it expires or otherwise reaches a final delivery state. A read message uses its slot
when known and time placement between anchors otherwise.

### 2.4 The agent's question (`.chat--ask`)

| State | Look |
|---|---|
| Open | amber border; ▲, **‹name›**, "asks you" (600, `--attention-text`), time; options; Send disabled until a choice |
| Chosen | as the Ask card: `--bg-selected`, accent outline; "Send answer" for the typed row |
| Sending | options locked, Send "Sending…" with a spinner |
| Answered | border `--border`; the question stays, then the receipt "✓ You chose **Open it now** · 14:13 · this phone" or "✓ You typed an answer · …" |
| Closed | border `--border`; "Closed · ‹name› ended its session before you answered" (or "· chat was turned off") |
| Expired | border `--border`; "Expired · not answered within 24 hours" |

### 2.5 Pre-send attachment chip (`.att`)

| State | Look |
|---|---|
| Uploading | the meta reads "Uploading 64%"; a 2 px `--accent` `<progress>` along the chip's bottom; × cancels |
| Ready | the meta is the size ("212 KB") |
| Too large | danger border and fill; "Too large · max 10 MB" |
| Wrong type | the same; "Can't send .zip files" |
| Too many | the 11th file isn't added; the hint reads "**Chat** · up to 10 files per message" for 4 s |
| Upload failed | the same danger look; "Upload failed · tap to retry" (the chip body is the retry button) |

### 2.6 Ask card, exact (additions to the states in design.md)

| State | Card | Collapsed bar, right side |
|---|---|---|
| Answered at the terminal | folds to the receipt in the transcript | — |
| Unknown | options locked; note; only **Screen** on the left; Send disabled | "Unknown", neutral bar |
| Fallen back to the screen | the screen card with a note and a provenance line; choice cleared; inert 600 ms | "Changed" (as prompt changed) |

### 2.7 Filter row (`.filter-bar`, only with chat on)

| State | Look |
|---|---|
| Chat off | not rendered; the transcript starts under the header |
| All (default) | "All" 600 `--text` with the 2 px `--accent` underline; Send goes to chat |
| Chat | "Chat" chosen; hub message history across the agent’s sessions; Show in context on messages with a known slot; Send goes to chat |
| Log | "Log" chosen; raw calls; Send types into the terminal; an 18 px unread count after "Chat" when an agent message arrives |
| Screen view | not rendered |
| Loading the first page | the transcript's edge row "Loading chat…" with a 14 px spinner |
| Loading a `before` page in Chat | the transcript's edge row "Loading earlier messages…" with a 14 px spinner |

## 3. Data the UI needs

For the engineering design. Names may change. The shapes extend `web/shared/protocol.ts`.

**Agent** (adds):
- `chat: { state: "off" | "on" | "changing" | "unavailable"; reason?: "no_hooks" | "codex_daemon" | "ended" | "headless"; since?: number }`
- `unreadChat: number`: agent→owner messages not yet seen on any device. It drives the badge and
  clears when the conversation is opened.
- `line2.src` gains `"chat"`; `line2.text` is the first line of the newest unread message.
- `ask` may come from a chat question (`ask.source = "chat"`), which counts as Needs you (A6).

**Message** (owner threads only; agent↔agent bodies come from the transcript):
- `msg`, `thread`, `seq`, `dir: "in" | "out"` (relative to the owner).
- `peer: { addr, label }`: the agent.
- `createdAt`.
- `body`: markdown, ≤ 16 KiB, already redacted on the machine.
- `attachments: Attachment[]`.
- `replyTo?`, `awaitsReply`, `autoReply`.
- `question?: ChatQuestion`.
- `delivery: { state: "sending" | "held" | "queued" | "delivered" | "read" | "refused" | "failed" | "expired" | "cancelled"; rungAt?; readAt?; reason?: string; cancellable: boolean }`.
- `conversation?` is the key the hub records for the message. A send or read slot supplies the
  key when known. Other messages use the conversation current at storage, or the first one
  observed afterwards.
- The hub can record a send or read slot. In a loaded transcript a `ToolResult.channel.msgs`
  reference also locates a message at the associated call (A2b). All uses these anchors to place
  messages from the same hub history as Chat.
- **The body must stay readable after `read`** for owner threads. See §7, question 2.

**Attachment:**
- `id`, `name` (sanitized like labels, at most 120 characters), `media` (MIME), `bytes`,
  `kind: "image" | "text"`.
- `width?`, `height?` (images, for layout before load).
- `thumb?: string` and `url: string`: same-origin `/v1/blob/<id>?t=…`, never `blob:` (the CSP).
- `expiresAt?`.
- Owner uploads while composing (client state): `upload: { state: "uploading" | "ready" | "error"; progress: 0–100; error?: "too_large" | "bad_type" | "too_many" | "failed" }`.

**Limits** (from the hub, shown in errors and on the drop target):
- `attach: { imageBytes: 10 MiB, textBytes: 1 MiB, perMessage: 10, messageBytes: 20 MiB }`.
- `types: ["image/png", "image/jpeg", "image/gif", "image/webp", "image/heic", "text/*"]`, plus
  `.md .json .csv .log .diff .patch .har` and source files as text.

**ChatQuestion:**
- `question` (markdown, one paragraph);
- `options?: { label: string; description?: string }[]`, 2–4;
- `multiSelect?: boolean`;
- `allowText: boolean` (always true in v1);
- `state: "open" | "answered" | "closed" | "expired"`;
- `answer?: { labels: string[]; text?: string; by: string; at: number }`.

**Transcript call** (adds, set by the hub's parser on `noclip msg` Bash calls):
- `ToolCall.channel?: { op: "send" | "reply" | "ask" | "inbox" | "show" | "wait"; to?: { addr, label } }`
  and `ToolResult.channel?: { msgs: string[]; refused?: string }`. Message ids are in output order,
  which is the slot order when one call read several messages.
- The doorbell and SessionStart notices get `notice.code = "channel"` so the UI can hide them in
  every filter.

**Automatic reply** (a stored message):
- `autoReply` and `replyTo` identify a reply captured from the harness's final assistant output.
- The hub stores the reply body and its slot when known. All replaces the text at a known slot
  with the reply card (A2c).

**Paging**
- All and Log use transcript pages from the coordinator. All also reads the hub's
  `chat.history` pages. It fetches unread owner messages and their final delivery states first,
  then pages that conversation back to the oldest loaded transcript time. With an undated transcript
  boundary it loads one history page and the transcript's referenced messages. Reaching the start of
  the transcript loads the remaining messages of that conversation. With an unreadable transcript,
  All offers earlier pages from that conversation.
- Chat and All share cached messages. Chat starts with its own most recent page and can page across
  earlier conversations. Show in context uses the transcript key and event ID of a known slot to
  open the relevant transcript in All.
- Log renders the transcript's raw events with A2b and A2c turned off.

**Filter memory** (client, per device): `filter[agent] = "all" | "chat" | "log"` in the display
settings store. It is not synced to the hub.

**Ask, exact** (adds to `Ask`):
- `source: "hook" | "screen" | "chat"`, `inputSha`.
- `state: "pending" | "sending" | "answered" | "answered_elsewhere" | "unknown" | "fallback"`.
- `tool: { name: string; kind: "bash" | "edit" | "multiedit" | "write" | "webfetch" | "mcp" | "codex_exec" | "codex_patch" | "other" }`.
- `input`, one of:
  - Bash: `{ command, description?, cwd, timeoutMs?, background? }`;
  - Edit: `{ path, diff: FileDiff, replaceAll? }`;
  - MultiEdit: `{ path, diff: FileDiff, edits: number }` (one hunk per edit, in order);
  - Write: `{ path, exists: boolean, content: Clip, diff?: FileDiff }`;
  - WebFetch: `{ url, prompt }`;
  - MCP: `{ server, tool, json: string }` (pretty-printed by the hub);
  - Codex exec: `{ argv: string[], cwd, reason?, sandbox? }`;
  - Codex patch: `{ files: FileDiff[], reason?, grantRoot? }`;
  - other: `{ json }`.
- `options[]` as today, plus `reason?: boolean` on a deny option.
- `questions?: { header?: string; question: string; multiSelect: boolean; options: { label: string; description?: string; preview?: string }[] }[]`.
- `answered: { by, at, label, reason?, elsewhere?: boolean }`.

**Answers sent by the client:**
- an approval: `{ id, inputSha, option, reason? }`;
- a question: `{ id, answers: { question: string; labels: string[]; text?: string }[] }`;
- a chat question: `{ msg, labels: string[], text? }`.

**Push payloads** gain `kind: "chat" | "chat_question"`, with the agent, `msg`, the title and
body as in A6, and `url` = the conversation with `?msg=<id>`.

## 4. Component and token specification

“px” means CSS pixels, `--x` identifies a token in `tokens.css`, and a quiet button uses `.btn.btn-quiet`. Copy values from the mockups' CSS. Lit files: the header, composer
and sheets are in `app.ts`; the transcript in `transcript.ts`, `event.ts` and `grouping.ts`; the
Ask card in `ask.ts`; the list in `agents.ts`; settings in `settings.ts`; styles in `style.css`
and `tokens.css`.

### K1. Tokens (`tokens.css`)
- Add:
  - `--control-off: var(--slate-9)`;
  - `--viewer-bg: hsl(var(--shadow-color) / 0.94)`, `--viewer-text: var(--on-accent)`,
    `--viewer-muted: hsl(0 0% 100% / 0.72)`, `--viewer-hover: hsl(0 0% 100% / 0.14)`;
  - `--switch-w: 40px`, `--switch-h: 24px`;
  - `--thumb-cell: 120px`, `--thumb-max: 240px`, `--media-max: 480px`;
  - `--chip-thumb: 32px`, `--chip-max: 176px`;
  - `--file-row: 52px`;
  - `--cmd-lines: 4`, `--code-lines: 8`, with
    `@media (min-width: 900px) { :root { --cmd-lines: 8; --code-lines: 12; } }`;
  - `--preview-lines: 16`.
- Dark mode uses the existing colour scale swap.
- The mockups and app use `--measure-conversation` (768 px) for `.col` and `.dock-inner`.

### K2. The ⋯ sheet and the switch (`app.ts` `sheets()`, `style.css`)
- **Sheet:**
  - max-width 560; padding 0 16 max(24, safe-area-bottom) on the phone, 0 16 16 from 900 px;
    radius 10 10 0 0 on the phone, 10 from 900 px (centred), with `--shadow-2`;
  - head row 52 px: the agent name (17/24, 600, ellipsis), then a 44 px Close icon button (×
    icon, not the text "×");
  - sections are divided by a 1 px `--border-subtle` with 12 above and 12 below;
  - section headings are 32 px tall, 13/20, 600, muted ("Jump to prompt");
  - jump rows are 44 px: the text (15/20, ellipsis), then the time (13 px, muted, tabular).
- **Switch row:**
  - `button.switch-row` with `role="switch"`, `aria-checked`, and test id `chat-switch`;
  - a grid of `1fr 40px`, column gap 16, row gap 4; min-height 64; padding 12 0; no border or
    background;
  - the label "Chat with ‹name›" (15/20, 600); the explanation (13/20, muted); the status line
    spans both columns.
- **Track and thumb:**
  - track 40 × 24, radius full: `--control-off` when off, `--accent` when on, `--bg-active` when
    disabled;
  - thumb 20 × 20 at 2 px inset, `--on-accent` with `--shadow-1`; it moves 16 px in 200 ms
    `--ease`, instantly under reduced motion;
  - disabled rows use `aria-disabled="true"` and keep their focusability, so the reason is read.
- **Action:**
  - a tap sends `chat.set {agent, on}`; the row is busy until the hub's ack or 10 s, then Failed;
  - the status copy is in §2.1.

### K3. Composer with chat on (`app.ts` `composer()`)
- **Row** (`form.composer`): `button.icon-btn.attach` (chat route only), `textarea.field`,
  `button.send`. Gap 8.
  - Attach: 44 × 44, radius 10, the paperclip icon at 20 px, `--text-muted` (`--text` on hover).
  - `aria-label` and `title`: "Attach photos or files".
  - It opens a hidden `<input type="file" multiple accept="image/*,text/*,.md,.json,.csv,.log,.diff,.patch,.har">`.
  - At 390 px the field is 262 px wide.
- **Hint:** always rendered while chat is on, with copy from §2.2 (`.composer-hint`, unchanged
  look). `.composer-hint--attention b { color: --attention-text }` for the "/" and error rows.
- **Placeholders:** "Chat with ‹name›…" (All, Chat), "Type into ‹name›'s terminal…" (Log, Screen).
- **Routing:** All and Chat send `chat.send {agent, cid, body, attachments[]}`; Log and Screen
  send through today's path. Ctrl/⌘+Enter sends on both routes. Switching the filter keeps the
  draft and re-evaluates the route and hint at once.
- **The tray** (`.att-tray`) sits above the row inside the dock:
  - flex, gap 8, padding-top 8, `overflow-x: auto`, scrollbar hidden;
  - it's rendered only while there are chips.
- **A chip** (`.att`):
  - height 44, max-width 176, padding-left 5, gap 8, 1 px `--border`, radius 10,
    `--bg-content`;
  - a 32 × 32 thumbnail (radius 4, cover) or file tile;
  - the name (13/16, ellipsis), then the meta (12/16, muted, tabular);
  - Remove is a 44 × 44 `icon-btn` with a 16 px × and `margin: -1px -1px -1px 0`, labelled
    "Remove ‹name›" ("Cancel upload of ‹name›" while uploading);
  - progress is a `<progress max=100>` 2 px tall along the bottom, styled `--accent`.
- **Errors:** `.att--error` uses `--danger-border`, `--danger-bg`, and meta in `--danger`, 500.
- **Paste:** clipboard images become chips named "Pasted image HH:MM.png".
- **Drop** (pointer: fine, chat on):
  - `.drop` covers the pane below the header with `--bg-content` and 12 px padding;
  - `.drop-box` has a 2 px dashed `--accent-border`, radius 10 and `--bg-selected`, with
    "Drop to attach" (17/24, 600, `--accent-text`) and "Images and text files · up to 10 MB
    each · 10 per message" (13/20, muted);
  - with chat off, `.drop--off` reads "Chat is off for ‹name›" / "Turn on chat in ⋯ to send
    files" and refuses the drop.
  - It shows on `dragenter` with `Files` and hides on `dragleave` of the pane or on drop.

### K4. Channel blocks in the transcript (`event.ts`, `grouping.ts`, `style.css`)
- **`.chat`:**
  - flex column, gap 8, padding 8 12 12, 1 px `--border`, radius 10, `--bg-content`;
  - `.chat--out` swaps in `--bg-subtle` with the border the same colour; `.pending` is
    transparent with a 1 px dashed `--border-strong`.
- **Head** (`.chat-head`):
  - 13/20, muted, nowrap, gap 8;
  - the chat icon at 16 px in `--accent-text`; **‹name›** or **You** in 600 `--text`; then
    "· to you" or "· to ‹name›";
  - the right side (`.chat-time` / `.chat-state`) has `margin-left: auto` and tabular numbers;
    Read uses `--text`, the failures `--danger` 500.
- **Body:** `.prose` (15/24).
- **Caption** (`.chat-meta`): 13/20, muted, `margin-top: -12px` (it follows the block in the
  16 px column); a 44 px quiet button with padding 0 8; `.chat-meta--danger` for failures.
- **Images** (`.chat-media`):
  - grid, 2 columns, gap 4, max-width 480;
  - `.thumb` is a button with a 1 px `--border-subtle` border, radius 6, `--bg-subtle`,
    `cursor: zoom-in`, and `aria-label` "Open image: ‹alt›";
  - grid cells are 120 px tall with `object-fit: cover`;
  - one image (`.chat-media--one`) keeps its ratio, at most 240 px tall and 100 % wide;
  - "+N" sits on a `--scrim` overlay in the 4th cell, 17/24, 600, `--on-accent`.
- **Files** (`.file`):
  - an `<a download>`, flex, gap 12, min-height 52, padding 4 4 4 12, 1 px `--border-subtle`
    (`--border` inside `.chat--out`), radius 10;
  - the tile is 32 × 32, radius 6, `--bg-subtle` (`--bg-active` in out), with the extension in
    12/16 600 muted, at most 4 letters;
  - the name is 15/20 500 with an ellipsis; the meta is 13/16 muted ("48 KB · text");
  - the download icon is 20 px in a 44 × 44 box.
- **Message rows** (`.step.step--msg`), inside `.steps` like any tool row:
  - the word "Message" (muted), then the direction "→ ‹peer›" / "← ‹peer›" (muted, flex
    none), then the first line in sans (not mono), then a chip;
  - expanded: `.msg-quote` (15/24, 12 px left padding, 2 px `--border` left rule), the reply
    line as `.desc`, and actions in a flex row with gap 8 and margin-top 8.
- **The question card** (`.chat--ask`):
  - amber border `--attention-border`; the head starts with the 12 px ▲ mark and "asks you"
    (600, `--attention-text`);
  - the question is `.ask-q`; options use `.options` and `.opt` exactly as the Ask card
    (see [question mockup](mockups/question.html)), with `margin-top: 0` inside the card;
  - actions are right-aligned: Send `.btn-primary` min-width 120, "Send answer" for the typed
    row. The row is pinned as in K7 (**Pinned action row**), against the transcript's scroll area:
    `position: sticky; bottom: -24px; z-index: 1` (−24 px equals the transcript's bottom padding,
    so the row pins flush to the transcript's edge), `margin: 0 -12px -12px`, padding 8 12 12, a 1 px
    `--border-subtle` top border, radius 0 0 9 9, `--bg-content`;
  - digits 1–9 select only when focus is inside the card;
  - test ids: `chat-question`, `chat-option`, `chat-text`, `chat-send`.
- **The pill** (`.jump-ask`):
  - absolute, centred, 12 above the dock;
  - min-height 44, padding 0 16, radius full, 1 px `--attention-border`, `--attention-bg`,
    `--shadow-2`;
  - 13/20, 600, `--attention-text`, with the ▲ mark;
  - shown while an open chat question is outside the transcript's viewport; a tap scrolls it to
    the centre and focuses its first option.
- **Placement** follows A2b. Pending owner cards render after the working row. Chat elements are
  never folded into a "3 steps" summary.
- **The reply card** (`.chat--in.chat--reply`, test id `chat-reply`) is `.chat--in` with the head
  "· reply" and the stored reply body as `.prose`. Log shows the original transcript text.
- **Show in context** (Chat filter only): `.chat-head .ctx`, a quiet button 13 px 500, min-height
  44, `margin: -12px -8px -12px 0`, padding 0 8, after the time (4 px gap). It sits in the 20 px
  head without growing it. Test id `chat-context`.
- **The top edge** in the Chat filter (`.chat-edge`): 44 px, centred, 12/16, 600, muted; a
  14 px spinner while loading.

### K4b. The filter row (`app.ts` header area, `style.css`)
- **Bar:** `.filter-bar`, flex none, padding 0 16, a 1 px `--border-subtle` bottom border,
  `--bg-content`. It sits between `.conv-header` and the transcript, outside the scroll area. It
  is 45 px on touch and 37 px under `pointer: fine`.
- **Tabs:** `.filter-tabs`, flex, gap 4, max-width `--measure-conversation`, centred.
  - Each tab is a `button` with `aria-pressed`, in a `role="group"` labelled "Show":
    min-width 64, min-height 44 (36 under `pointer: fine`), padding 2 12 0, a transparent 2 px
    bottom border, 13/20, 500, `--text-muted` (`--text` on hover).
  - Chosen: a `--accent` bottom border, `--text`, 600.
- **Count** after "Chat" (Log only): the `.badge` at 18 px (min-width 18, padding 0 5).
- **Keys:** Alt+1, Alt+2 and Alt+3 pick All, Chat and Log when focus isn't in a field.
- **Test ids:** `filter-all`, `filter-chat`, `filter-log`.
- **The strip** (connection) sits under the filter row while the row is shown.

### K5. The viewer (new `viewer.ts` or in `app.ts`)
- **Layout:**
  - `.viewer` is fixed, inset 0, z-index 20, a grid of rows `auto 1fr auto`, with `--viewer-bg`
    and `--viewer-text`;
  - the bar is 52 px plus the top safe area: Close (44, × icon), then the title (15/20 600,
    ellipsis) over the meta ("184 KB · from you · 14:04", 13/16, `--viewer-muted`), then
    Download (44, an `<a download>`);
  - the stage has 16 px side padding and the image is fit with `object-fit: contain`, radius 4;
  - the foot (only with several images) is 60 px plus the bottom safe area: Prev (44), "2 of 2"
    (13/20 tabular), Next (44, disabled at the end).
- **Behaviour:**
  - `role="dialog"`, `aria-modal`;
  - Esc closes; ← and → move between images; focus returns to the thumbnail;
  - a phone gets the browser's pinch zoom (no custom gestures);
  - images load from `url`, never from a `blob:` URL.

### K6. The agent list (`agents.ts`)
- **Badge** (`.badge`):
  - after the name: min-width 20, height 20, padding 0 6, margin-left 8, radius full;
  - `--accent` with `--on-accent` text, 12/16, 600, tabular, `vertical-align: 1px`;
  - `aria-label` "N unread messages"; it shows 1–99, then "99+".
- **Line 2** (`.row-line2--chat`): `--text`, starting with `<b>` (500) "New message:".
- **Chat questions** use the Needs-you row rules, with "Has a question" and "‹machine› · Asks in
  chat: ‹question›".
- **Settings:** add a "Chat messages" switch (default on) under Notifications, after Finished.

### K7. Exact Ask subjects (`ask.ts`)
- **Containers:** `.xs` is a flex column with gap 8 and margin-top 8. `.ask-body` gets
  `container-type: inline-size`.
- **Code panel** (`.xs-code`):
  - padding 8 12, 1 px `--border-subtle`, radius 6, `--bg-content`;
  - 13/20 mono, `pre-wrap`, `overflow-wrap: anywhere`, `tab-size: 4`.
- **Clamp:**
  - collapsed text goes in `span.clip`, which is block-level with
    `max-height: calc(var(--cmd-lines) * 20px)` (`--code-lines` for `.xs-code--data`) and
    `overflow: hidden`;
  - diffs get `.diff.clip`: `max-height: calc(var(--code-lines) * 20px + 35px)`, or `+ 2px` with
    `.clip--bare` when there's no file header;
  - render **Show all · N lines** only when `scrollHeight > clientHeight`, and recheck on resize.
- **The more row** (`.xs-more`):
  - min-height 44, `margin: -8px 0` so it sits tight under the panel;
  - the button is quiet, 13 px, 500, padding 0;
  - the tags (`.xs-tags`, 13/20 muted, `code` in `--text`) are right-aligned with an ellipsis
    and 12 px left padding.
- **Diffs:** columns `4ch 4ch 2ch 1fr` (`.xs .dl`); for Write content, `4ch 1fr` (`.dl--code`);
  the file header chip reads "+a −r", or "New file · N lines".
- **URL:** `.xs-url` is 13/20 mono, muted, with the host in `<b>` (600, `--text`). The prompt is
  `.xs-quote` (15/24, 12 px padding, 2 px `--border` left rule), labelled `.xs-label` "Prompt"
  (13/20, 600, muted).
- **JSON:** the hub sends it pretty-printed; the client wraps keys in `.k` (`--accent-text`) and
  `{}[],:` in `.p` (`--text-muted`). Strings and numbers stay `--text`.
- **The deny reason** (`.opt .reason`):
  - spans columns 3–4, min-height 44, max 4 lines (116 px), margin-top 4, padding 9 10;
  - 1 px `--border-strong`, radius 6, `--bg-content`, 16/24;
  - the focus ring is 2 px `--focus-ring` with offset −1;
  - it's rendered only while that option is chosen, and its text is kept if the owner switches
    away and back;
  - the `.why` under it uses the agent-specific note in B2;
  - Enter sends, and the field's text goes as `reason`.
- **Question blocks** (`.qblock`):
  - the header chip `.qchip` is 20 px tall, padding 0 8, margin-right 8, radius full,
    `--bg-subtle`, muted, 12/16, 600;
  - `.qhint` is 13 px, 400, muted;
  - `.opt .desc` spans columns 3–4, 13/20, muted;
  - checkboxes are 20 × 20 with radius 4; checked, they fill with `--accent` and show a white
    check (an SVG data URI, which the CSP's `img-src data:` allows);
  - blocks after the first get a 1 px `--border-subtle` top border, margin-top 16 and padding-top
    12.
- **Preview** (`.qgrid--preview`):
  - at a container width of 600 px or more, columns `5fr 6fr` with a 12 px gap, aligned to the
    start;
  - `.preview` has a 1 px `--border-subtle` border and radius 6;
  - its head is 32 px, 13/20, muted, with the label in 600 `--text`;
  - the `pre` is 13/20 mono with padding 8 12 and scrolls after 16 lines;
  - the panel is `aria-live="polite"`.
- **Count:** `.ask-actions .count` (13/20 muted, margin-right 8) sits before Send: "1 of 2
  answered".
- **Unknown:**
  - `.ask[data-state="unknown"]`: options `--bg-app`, muted, `cursor: default`;
  - collapsed: `--border` and `--bg-subtle`, kind muted, `mark--unknown`, right side "Unknown".
- **Fallback:** an `.ask-note--muted` with `role=status`, plus `.prov` (13/20 muted, "From the
  screen" in 600 `--text`).
- **Collapsed bar titles:** see B5.
- **Pinned action row** (`.ask[data-collapsed="false"] .ask-actions`, every expanded Ask card):
  - `position: sticky; bottom: -4px; z-index: 1`. The −4 px is needed because sticky offsets
    start inside the card's 4 px padding; with it, the row sits flush with the card's bottom edge
    and nothing shows below it;
  - `margin: 8px -4px -4px` and `padding: 8px 4px 4px`, so it also covers the card's side and
    bottom padding;
  - a 1 px `--border-subtle` top border and the card background `--bg-app` (`--bg-content` where
    the card sits on content, as in the state galleries);
  - its height is 61 px (1 + 8 + 44 + 8), at the bottom of the 55 dvh card;
  - it stays pinned in every state (sending, held, unknown, fallback) and is test id `ask-actions`.
- **Check:** Send must be inside the viewport and the card, topmost at its centre, and clear of
  the composer at 390 × 844, 390 × 450 (keyboard up) and 1440 × 900, light and dark.

### K8. Tests and test ids
- **New test ids:**
  - `chat-switch`, `chat-attach`, `chat-tray`, `chat-chip`, `chat-message` (with
    `data-dir=in|out` and `data-delivery`);
  - `chat-question`, `chat-option`, `chat-text`, `chat-send`, `chat-jump`;
  - `viewer`, `ask-show-all`, `ask-reason`, `ask-preview`.
  - `filter-all`, `filter-chat`, `filter-log`, `chat-reply`, `chat-context`, `chat-pending`
    (pending cards at the bottom).
- **The mock hub:** fixtures for a chat-on agent (`builder`) with the stream of `chat-filter-all.html`
  (a tagged reply and a pending card) and its chat-only page; a
  hook-sourced Bash approval with 12 command lines; and a two-question AskUserQuestion with
  previews.

## 5. Mockup measurements

| Screen | Phone chrome at 390 × 844 (DPR 2) | Desktop chrome at 1440 × 900 |
|---|---|---|
| Chat off, idle | 13.4 % (61 px dock) | 12.6 % |
| Chat on, hint shown | 16.2 % (85 px dock) | 15.2 % |
| Chat on with the filter row (header 52 + row 45/37 + dock 85) | 21.6 % | 19.3 % |
| Two attachments and a three-line draft | 28.1 % (185 px dock) | 21.0 % |
| Exact Ask expanded to the 55 dvh cap | 71.2 % (549 px dock) | 70.2 % |
| Ask collapsed | 22.4 % | 21.0 % |

The 24 px hint fits on one line at 390 px. The clamp leaves Bash approval options visible,
and the pinned action row keeps Send clear of the composer. Send remained in view across 48
light and dark mockup checks at 390 × 844, 390 × 450, and 1440 × 900. The phone mockups had
no touch targets under 44 px, including at 390 × 450.

## 6. Alternatives: where chat lives

§1 A2 specifies the single scrollback with filters, as a first experiment. These alternatives stay
documented. The comparison mockups are `chat-separate-*.html` and, for plain mixed, `chat.html`,
`chat-question.html`, `chat-attach.html` and `chat-screen.html`.

### 6.1 Alternative to try next: separate Chat view

Mockups: `chat-separate-*.html`.

- **A third view, only while chat is on.**
  - Phone: a 44 px Chat icon toggle before the Screen toggle (`aria-pressed`). Its unread count is
    an 18 px `--accent` pill at its top right with a 2 px `--bg-content` ring (`.view-badge`).
    The title column narrows from 238 to 190 px; the meta line ellipsizes earlier.
  - Desktop below 1280 px: the segmented control becomes Transcript | Chat | Screen, with an 18 px
    count after "Chat". Ctrl/⌘+. cycles the three.
- **Routing by view, with no exceptions.**
  - The Transcript and Screen composers stay exactly as today (Send, Queue, Hold, Type), whatever
    the chat setting. Turning chat on changes nothing there.
  - The Chat composer always sends through the channel. It shows a hint only for timing, upload or
    offline states, because the view already names the route.
  - **Attach lives only in the Chat composer**, with the same paperclip, chips and errors as §1 A5.
    A file dropped on the Transcript view shows "Drop to send in Chat" and opens Chat with the
    file in its tray.
- **The Chat view** replaces the transcript like Screen does (`.chat-view`, `--bg-app`, the
  768 px column), with a "Today" separator.
  - **Agent bubbles** are on the left: `--bg-content` with a 1 px `--border-subtle` border and
    radius 10 10 10 4. **Your bubbles** are on the right: `--bg-selected`, radius 10 10 4 10, and
    pending ones are dashed. Both are at most `min(85%, 560px)` wide, with padding 8 12, and keep
    §1 A4's markdown, images and file rows.
  - **Under each bubble** is a 12/16 caption: "builder · 14:21", or the delivery state ("✓✓ Read
    14:06", "◷ Queued" + Cancel, …). A caption with an action is a 44 px row.
  - **The agent's question** is the §1 A4 card, left-aligned, at most 560 px wide.
  - **"Show in transcript"** is a 44 px icon button beside each bubble on its outer side. It is
    absent until a message has a transcript position: an owner message gets one only once it is
    read.
  - **New messages while scrolled up** show a 44 px pill "↓ 2 new messages" above the dock.
- **In the transcript**, each message is one chip (`.msg-chip`), 44 px tall (32 under
  `pointer: fine`): the chat icon, "To you:", "You:" or "Asks you:" (amber, with "Waiting" or
  "Answered"), the first line, the time or "Read 14:06", and ›.
  - The chip sits where the `noclip msg` call was. Tapping it opens Chat with that bubble outlined
    (2 px `--accent-border`).
  - Agent↔agent rows and the chat-off row stay as in §1 A7 and A8.
  - The slots of §1 A2b and the reply tag of A2c carry over: a chip sits at each slot, including
    one for a tagged reply.
- **Where the unread count shows** (a message is seen once its bubble has been on screen in the
  Chat view):

  | The owner is in | Count shown on |
  |---|---|
  | This agent's Transcript or Screen | the Chat toggle (phone) or segment (desktop); the chip appears in the transcript too |
  | This agent's Chat view, at the bottom | nowhere: the message is seen at once |
  | This agent's Chat view, scrolled up | the "↓ N new messages" pill |
  | Another agent, or the list | the agent row's badge and line 2 (§1 A6), plus a push |
  | Away from the app | the push; tapping it opens Chat at the message |

- **Desktop: a column from 1280 px** (the better form of this variant).
  - The Chat view becomes a 400 px column (`--chat-col`) beside the transcript, with its own
    44 px head ("Chat with builder", Hide) and its own dock (`chat-separate-column.html`).
  - The header swaps the Chat segment for a "Chat" toggle that shows or hides the column.
    Hiding it is remembered per device.
  - Below 1280 px, Chat stays the third view.
  - The Ask card stays in the transcript's dock.
  - Why:
    - at 1440 px the transcript keeps 688 px of its 768 px column, and the column uses the blank
      side space the owner flagged after round 3;
    - chips open their bubble without leaving the transcript;
    - each composer sits under what it talks to, so the route needs no explaining.
  - It reverses round 2's "no side column" for this one case. That rule was about the terminal,
    which is wide; a chat column is narrow.

### 6.2 Alternative: mixed without a filter

This is §1 without the filter row: the stream is always All.
- With chat on, the composer under the transcript always sends chat; the terminal is reached
  through Screen (Transcript = chat, Screen = terminal).
- Slots, the reply tag and pending cards are the same as in §1.
- It lacks a messages-only reading and a way to type into the terminal without leaving the
  transcript. In exchange it needs no filter state, no chat-only page and no anchoring.

### 6.3 Message history in the filter experiment

Both All and Chat read owner messages, attachments and tagged replies from the hub's
`chat.history` store. Chat pages that history directly, including when a transcript is unavailable.
All uses transcript events and recorded positions to merge it with the work. A known slot lets
**Show in context** open the transcript at the message.

### 6.4 Complexity against plain mixed (§6.2), and what to watch

| Variant | Complexity | Why |
|---|---|---|
| Mixed without a filter (§6.2) | baseline | one renderer with the A2b slots and A2c tag; the store supplies bodies; one composer whose route follows the view |
| **Single scrollback with filters (§1)** | **moderate** | a shared message renderer, chat-history and transcript paging, scroll anchoring by message or event ID, per-agent filter memory, and composer routing by filter |
| Separate Chat view (§6.1) | moderate | a third view in the view model, URL and shortcuts; a bubble list; chips at the slots; per-view seen tracking for the count; "Show in transcript" may need to fetch the page holding a slot; the desktop column adds a second dock and composer |

The reply tag (A2c), the pending cards and joining bodies by id are shared by every variant, so
they don't separate them.

**What to watch in this experiment** before trying the separate view:
- whether the owner mostly stays in Chat, which would favour the separate view or the desktop
  column;
- whether replies feel late because a tagged reply only appears at turn end;
- whether Send following the filter ever surprises, for example typing into the terminal from Log
  by habit.

The separate Chat view, as a column from 1280 px, remains my recommendation for the next
experiment.

## 7. Settled questions

1. **A tagged reply (A2c) pushes like a chat message.** When a turn's final text is tagged as a
   reply, the push reads "‹name› replied" with its first line and replaces that turn's Finished
   push, so one notification covers both.
2. **Owner chat bodies and attachments are kept** until the owner deletes them (channel-v2.md);
   agent↔agent bodies are still wiped at read.
3. **No "Yes, don't ask again" from hook approvals.** The card shows Yes and No; "always" stays a
   deliberate step in Screen. Revisit when grants exist.
4. **No attachments while chat is off.** That would be a second delivery path with its own failure
   modes, and turning chat on is one switch.
5. **Plain chat messages push by default,** with their own "Chat messages" switch. Bursts collapse
   into one notification per agent.
