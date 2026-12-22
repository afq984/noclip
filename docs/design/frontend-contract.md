# Frontend contract

The Lit app uses `web/package.json` and its pinned lockfile. Source entry: `lit/main.ts`; HTML:
`lit/index.html` with `<!-- APP -->` for the esbuild output tags. Import CSS from
TypeScript. `lit/tsconfig.json` extends `../tsconfig.json`. The shared TS7 typecheck covers
the app, shared types, and tests. `bazel test //web:typecheck_test` enforces `strict:true`
and also runs strict lit-analyzer and the formatting check.
App unit tests are erasable TypeScript `.test.ts` or `.test.mjs` files. Run
`bazel test //web:unit_test //web/lit:unit_test` to cover shared, client and Lit code.
Static PWA assets in `<app>/public/` are copied to dist after bundling.

## Transport and deterministic controls

With `?mock=1`, call `createMockTransport()` from `shared/mockhub.ts`; otherwise
supply a real `Transport` with exactly the same message subscription/send path.
Subscribe before `connect()`. Use `Session` with `mockAuth` for the mock and `realAuth` over `RealTransport` otherwise;
Session owns hello/auth and welcome/resume. Open conversations with `conv.open`. The mock skips
signature verification; the app uses its usual connection and send stores.
Serve `/fixtures/*.json` unchanged; the shared build copies them to dist. They
are fetched only in mock mode. `?scenario=long&mock=1` on `/a/local/claude` opens
`claude/long`, all 2,000 events, for scroll and rendering tests.

The shared factory exposes `window.__mockHub` in mock mode, with `online(bool)`,
`advance()`, `tick(ms)`, `stalePrompt()`, `replaceAsk()`, `raceAsk()`, `inspect()`.
Tests invoke these controls, and the app renders the resulting state.
`advance` drives `local/live`: working → blocked → done (three calls).
`stalePrompt` inserts a foreign prompt before its watch notification is published,
simulating a send racing unseen state. The current aim is refused; recovery
creates a fresh rid and aim from the refusal detail or a refreshed conversation.
`raceAsk` answers on a second device sharing the hub.
`typedAnswerFailure(reason?)` injects a typed-answer refusal or clears it;
`answer_not_cleared`, `answer_not_echoed` and `answer_not_settled` model an unconfirmed/spent
episode. Mock typed-field geometry is 60 columns; unreadable text refuses before spending.
Mock question wizards with `multi:[i,n]` advance to the next step on delivery.
`holdAskResults(true/false)` holds/releases final Ask results to test out-of-order
wizard updates without changing the normal transport or component state path.
Offline holds stay in the client until reconnect; preserve the original rid/aim.
`inspect().sends` includes device, request and latest server state;
`inspect().viewingScreens` exposes active server subscriptions.
The test suite creates a fresh page/hub per test; it never relies on test order.

## Boxes

Messages and states: [api.md §2.9](api.md#29-boxes). Show a box's status and its sentence from `boxStatus` in
`shared/box-status.ts`. Apply `boxUpsert` from each delta by box ID, a new box last. Offer box actions only when
`welcome.boxes` is present, and harnesses only from its list.

A box agent's `m` is `box:<box ID>`. What the app keeps about boxes has its own storage, apart from the terminal keys
an earlier shell reads (`pending`, `agents`, `page:`), so a rolled-back shell never queries or reposts a box send:

- box prompts until started, cancelled or dismissed, each saved whole before it is posted, the box message cursor,
  saved creation and start keys, and cached box agents and pages;
- each scoped to the hub's ID and the paired device. After pairing again, never resend a creation or start saved for
  another device: it would make a second box or agent.
- Without `welcome.boxes`, keep them and send nothing.

`?mock=1&scenario=box-<name>` adds one box in the state `<name>` of `boxScenarios` (`shared/mock-box-hub.ts`); an
`agent-` name adds an agent in that state too. `box-old-hub` is a hub without boxes, `box-off` one with them off. `failNextBox(failure)` on
`window.__mockHub` makes the next box request end as an incomplete or pending creation, a failed or unconfirmed
start or stop, missing logins, or a refused resume. `restartHub()` restarts the mock hub and `recoverBoxes()` ends
the recovery that follows. The mock runs nothing: its transitions are immediate.

### What the mock doesn't model

The app can't be proven against these on the mock. Each names the hub part whose tests must cover it.

| Not modelled | Hub part that tests it |
|---|---|
| Requests for one box running in turn, and a Stop cancelling a start that waits or runs | box lifecycle |
| A check finding a running box's process gone, and starting it again | box lifecycle |
| New protected paths taken at the next start; moved hub folders failing `setup` | box lifecycle |
| A Resume without `key` and `run` is refused. The mock takes one with neither, as the preview app still sends it | box lifecycle |
| A queued send expiring, the rate limit, a revoked device's holds, the limit on encoded input | box sends |
| Which folders a box can use: `failNextBox("folder")` stages the refusal | start admission |
| Pages of machines and boxes, deltas held behind a snapshot's pages, a delta split in several | hub API publisher |
| Hard limits on records other than questions, and the outbound queue's size | hub API publisher |
| `since` moving with each change of status | box observations |
| The bound on send versions, a store already past it, and a hub reporting less than the app's cursor | store |


Use `data-testid` below exactly. IDs are repeatable where rows are repeated.
All must be discoverable with Playwright locators (open shadow roots are fine).
Agent/event text is rendered via text bindings, never HTML insertion.

| Test ID | Element / required attributes and behavior |
|---|---|
| app-ready | Visible after transport and route setup (including direct URLs) |
| agents-list | Root of list route `/` |
| needs-you | Unmanaged blocked rows, oldest `since` first; separate from machine rows |
| machine-group | One per fixture machine, fixture order; `data-machine=m` |
| managed-group | One section after machine groups when any Agent has `managed`; same heading/rows, `Managed · n`, note `k working` or empty; folded by default via reserved `folded.managed` |
| machine-heading | Heading in group; `data-machine=m` |
| agent-row | Clickable; `data-agent=m/term`; pane order within group; name shown |
| conversation | Root; `data-agent=m/term` |
| back-agents | Returns to `/?mock=1`, including from direct notification URLs |
| transcript | Scroll container, `role=log`, `data-event-count` counts loaded events, including virtualized ones |
| event | Displayed record; `data-event-id`, `data-kind`; append-only ID order |
| tool-toggle | Disclosure button inside its call event; `aria-expanded=true/false` |
| tool-body | In the same call event; visible only when expanded |
| diff, subagent, thinking | Rendered surfaces for those fields/types; may be collapsed |
| jump-latest | Visible when >48px from end; click jumps within 48px and follows |
| composer-input | Textarea, always rendered for a live agent; send clears only after local outbox accepts text |
| composer-send | 44 px icon button; text content is the visually hidden word Send / Queue / Hold / Type |
| pending-message | Retained text, `data-rid`, `data-state=held/sending/queued/done`; echo reconciles to one event |
| send-refusal | In pending message; `data-reason`; plain wording starting “Not sent” |
| send-anyway | Fresh user action after conversation_moved; new rid and latest aim |
| ask-card | Current dialog; `data-dialog=id`, `data-collapsed=true/false`, `data-state`; options in terminal order |
| ask-option | Radio button in a named radiogroup; needsText label is visually hidden in its radio; option label and full wrapped hint; `data-option=n`, `aria-checked=true/false`; `clipped` fields explain that the full desk value could not be shown |
| ask-text | Always rendered bordered textarea in the needsText row; only typing, pasting or editing, or its own radio, selects the option; focus, click, text selection, swipe and Tab never do, and the last explicit choice wins (choosing another option leaves the text in the field, unchosen); single-line answer; `enterkeyhint=send`; Enter sends only while this option is checked and has text, otherwise nothing is sent and the field's `.why` line (`role=status`) says "Select this answer first" or "Enter an answer"; a modified Enter (Shift, Ctrl, Alt, Meta) never chooses or sends on any card control, and adds no line here; the same keys and rule apply to each question of a multi-question card (`.why` under that field); text retained on refusal |
| ask-send | Send button; disabled without a selection or while checking, sending, held or prompt-change inert |
| ask-receipt | Outcome/choice; typed receipts say “You typed an answer” or “<device> typed an answer” and retain no answer text |
| connection-state | Includes Offline while disconnected |
| view-screen | Phone icon toggle; aria-pressed; desktop uses view-screen-desktop and view-transcript-desktop |
| ask-toggle | 44 px Ask head row, aria-expanded; toggles expanded/collapsed |
| ask-bar-status | Collapsed bar status: age, Sending…, Held, Changed, Not sent |
| screen-keys | Screen footer toggle, aria-pressed; opens keypad in dock |
| stop | Working and online only; inert 600 ms; not as the second half of a double tap on something else; sends Esc, pending Stopping… |
| screen | Visible only in Screen; `data-hash`; styled runs, no persisted frames |
| screen-run | One per run with text and style applied from the frame's table |

Use the actual protocol discriminants; never infer widening from label text.
Every option selects first; Send confirms it, including `approve_always`.
An unmodified number or letter selects/focuses only the row that prints it, while expanded inside the card
and outside text fields (exact cards print none). All four arrows move and select within one pick-one
question. Esc collapses the card from any option or button; from a text field it first focuses the field's
option. Focus stays on the chosen option when its row is redrawn. Enter on an option already chosen, with
Send ready, shows "Press Send to answer" (a persistent `role=status`, in the place of the answer count,
drawn for a mouse pointer and only announced on touch). After a
choice, the hint or the reason field, the chosen row is scrolled whole between the head and the actions, in the card
only. The actions are always pinned to the card's bottom edge and Send's size does not depend on the choice.
The card has `data-more="true"` while something is below what shows, which draws `.ask-more` (decorative, no
pointer events) over the actions. Enter and Space
on an option only choose or toggle it; activating Send, or a fresh plain Enter in the selected answer's
text field on a complete card, sends. Enter on other controls performs their own action. A repeating
Enter does nothing; a Space release counts only on the control where the press began, in the same card;
a repeating Space, digit, letter, Backspace or Delete only writes, in the field where the press began.
A pointer click counts only if its press began on the same control, enabled, with the same dialog and
answer, and until the click the control stayed enabled and in place. Clicks with `detail` 0 (keyboard,
scripts) are not checked; Chromium's accessibility action sends a press and a click with `detail` 1. A press
that begins within 500 ms and 32 px of the last one on another control or field is not counted; positions
are taken less the visual viewport's offset, so a pan under a held finger voids the press as a scroll does. `lit/press-guard.ts` holds the rule for the
approval card and the transcript's question card, and applies the double tap part alone to buttons marked
`data-once`: what can't be undone. Answer options and Send lock while sending or held. Stale Ask answers refuse
without applying a second answer; preserve unrelated drafts. Transcript sends
local-echo, queue on the hub while working, and retain refused/held text.

The frame's `analysis.input.empty` ignores dim (SGR 2) composer suggestions. The
input region starts after the prompt glyph and includes continuation rows up to
the profile's end marker. An undimmed reverse-video cell counts as a drawn
suggestion cursor only when it is the first cell after the glyph's following
space and the next cell is dim and non-space. Input is empty when no other
non-space, non-dim cells remain, except that a Claude `[Pasted text #…]` or Codex
`[Pasted Content … chars]` marker always counts as input, whatever its style.
Input text and paste fragments exclude dim cells and that drawn cursor. Other
reverse cells and typed prefixes/suffixes still count as input. Accepted edge:
a single typed character under that cursor with a dim completion reads as empty;
post-typing echo verification rejects a mismatched draft without sending Enter.
Text, keys, raw and idle interrupt sends all use this same emptiness analysis.

## Running acceptance tests

`bazel test //web:acceptance_test` builds the Lit app and runs the whole suite with
the pinned Chromium. The static server uses an ephemeral loopback port and provides SPA fallback.

The Ask head remains usable while sending/held; state and text survive collapse. Navigation resets
expanded; new arrivals respect a draft or touch composer focus, successors inherit collapse state.
Esc collapses outside the typed field.

Ask expansion is inert for 600 ms; every dialog-id change clears typed text; arrow keys act only from option radios.
Input notices use `data-testid=input-refusal`, one per agent, Dismiss, transient and scoped to their triggering surface.

## Explicit managed agents

Agent entries optionally carry `managed: { by: { m, term }, away?: true }`.
A managed agent is quiet while `away` is unset. Quiet agents appear in the
Managed group and stay out of Needs you, its counts, the desktop empty-state
count and Alt+N/↑/↓ navigation. Agents with an away manager appear in their
machine group and count as yours. Their existing manager link returns them to
the Managed group when the manager comes back.

Opening a managed agent keeps transcript, Screen, Ask and composer available.
Header metadata appends ` · managed by {label || name}` for a known manager,
` · managed` when the manager is missing, or ` · manager away` once the hub
sets `away`.

The Conversation sheet places the 44 px **Managed by** select after the prompt
list and approval controls. It lists current agents on the same machine by
label or name in case-insensitive order, excluding the agent and its
management descendants. A missing current manager stays selected as
**Not running**. Choosing a manager sends `agent.manage {id,m,term,managed:true,by:{m,term}}`.
**Nobody (yours)** sends `managed:false` without `by`. The select is disabled
while offline, stale, or awaiting a reply. On success the sheet closes and
the changed mark arrives in the agent delta stream. On refusal the sheet
stays open with the current selection and an inline status message.
