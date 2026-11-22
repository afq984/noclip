# UI design: one scale, little chrome, select then Send

**Direction**

1. **One type scale.** Six sizes from 12 to 22 px, nothing below 12. Seven spacing steps on a 4 px
   grid. Four radii.
2. **Less chrome.** The phone conversation spends 13 % of its height on chrome. At 390 × 844, a waiting
   prompt leaves 373 px of transcript and 655 px once collapsed.
3. **Neutral surfaces.** Radix slate with one indigo accent. Amber appears only where an agent needs
   you, red only for harm.
4. **The dialog is a form.** Choose an option, then press Send. Nothing is pre-selected. A typed
   answer is just another option.
5. **Same components everywhere.** The phone shows one pane, the desktop list plus conversation.
   Screen replaces the transcript at every width.

## Tokens (`mockups/tokens.css`)

**Type.** System fonts, sized in rem.

| Token | px / line height | Use |
|---|---|---|
| `--text-xs` | 12/16 | keycaps, counters, chips |
| `--text-sm` | 13/20 (16 in tight meta) | meta, tool rows, code, notices |
| `--text-md` | 15/24 prose, 15/20 labels | transcript, names, buttons, options |
| `--text-input` | 16/24 | every field (iOS zooms below 16) |
| `--text-lg` | 17/24 | conversation title |
| `--text-xl` | 22/28 | page title |

- Weights are 400, 500 and 600.
- Prose is capped at `--measure: 68ch`, which is 80 characters per line at 1440 px. The
  conversation column is wider: `--measure-conversation: 768px`.

**Space** (`--space-0…6`): 2, 4, 8, 12, 16, 24, 32.

**Radius:** `xs` 4 (inline code, keycaps), `sm` 6 (code panels), `md` 10 (buttons, fields, blocks,
options), `full` (pills).

**Size:** `--target` 44 (minimum target), `--target-lg` 48 (Ask options), `--row-fine` 32 (tool rows
under `pointer: fine`), `--header-h` 52, `--list-w` 320 (desktop list column), `--answer-max-lines`
4 (typed answer).

**Colour.** The primitives are Radix Colors 3.0.0 (MIT): slate, indigo, amber, red and green, 12 steps
each. Semantic tokens point at steps only:

| Semantic | Step | Use |
|---|---|---|
| `--bg-app` / `--bg-content` / `--bg-subtle` | slate-2 / white / slate-3 | page and dock / transcript and cards / prompts and code |
| `--bg-hover` / `--bg-active` / `--bg-selected` | slate-4 / 5 / indigo-3 | |
| `--border-subtle` / `--border` / `--border-strong` | slate-4 / 6 / 8 | |
| `--text` / `--text-muted` / `--text-faint` | slate-12 / 11 / 9 | faint is for disabled text only (3.3:1) |
| `--accent` / `--accent-text` / `--accent-border` | indigo-9 / 11 / 8 | Send, links, the chosen outline |
| `--attention` / `--attention-text` / `-bg` / `-border` | amber-11 / **12** / 2 / 7 | needs you; amber-11 text fails 4.5:1 |
| `--danger` / `-bg` / `-border` | red-11 / 3 / 7 | exit ≠ 0, refused, error |
| `--diff-add-bg` / `-sign` / `-text` | green-3 / 11 / 12 | |
| `--diff-del-bg` / `-sign` / `-text` | red-3 / 11 / 12 | |
| `--focus-ring` | indigo-9 | 2 px ring at a 2 px offset |

**Dark mode.** The dark block swaps the five scales for Radix's `*-dark` twins and sets `--white` to
slate-dark-1. No semantic token changes, so a component that uses only semantic tokens is dark-safe.
It applies under `prefers-color-scheme: dark` unless `data-theme="light"`, and always under
`data-theme="dark"`.

## Layouts

**Phone (< 900 px), Agents.** A 52 px header holds "Agents", the health word, History and
Settings; below it *Needs you*, then the machine groups. All ten fixture rows fit on a 390 × 844 screen.

**Phone, Conversation.**

- **Header (52 px):** Back; the name above a meta line; a 44 px **Screen** icon toggle
  (`aria-pressed`); ⋯. In the meta line "mark + word" never shrinks and "· machine · kind · folder"
  ends in an ellipsis.
- **Transcript:** fills the rest.
- **Dock:** the Ask card (Transcript or Screen view) *or* the key pad (Screen view only), then the
  one-row composer, which is always there. The Ask card collapses to a 44 px bar (see Ask card).
- **Screen** replaces the transcript; inverse video uses selected background, accent text and weight 600.
  Custom/256 foregrounds are neutral; dim is muted. Fit selects the largest type token that fits the
  widest line, or 12 px with sideways scroll; desktop opens at Fit and phones at 13 px. A footer holds "rev · age", −, +, Fit, refresh and **Keys**
  (all 44 px). Keys opens the key pad in the dock; leaving Screen closes it.
- **Settings** is a page reached from Agents.
- **Connection** is a word on the Agents header. A standing condition floats as a 44 px strip under
  the header without pushing text; in Screen view it pushes the terminal down instead.

**Desktop (≥ 900 px).**

- Two columns: list (320 px) and conversation.
- The header has a **Transcript | Screen** segmented control. Screen replaces the transcript in the
  conversation pane at every width, as on the phone (`desktop.html`); there is no third column.
- Transcript, Ask card and composer share one centred `--measure-conversation` (768 px) column, so
  reading and answering line up.
- Settings is a 560 px dialog. The health word sits in the list header, and strips span the
  conversation column.
- With nothing open, the conversation pane says "Pick an agent", with Alt+N for the next one
  needing you (`agents.html` at 1440).

## Components

**Agent list row (`.row`).** A 56 px two-line grid, padding 8, radius 10. Line 1: a 12 px CSS-shape
mark, the name (15/20, 600) and "Word · age" (13 px) on the right. Line 2: 13/16 muted with an
ellipsis; in *Needs you* it starts with the machine and is full-contrast. Marks: ▲ blocked, ✕ error,
● done, half disc working, ring idle, dashed ring unknown, bar ended; flags ■ unseen, ✎ draft. A
blocked agent keeps a 44 px one-line slot in its machine group, so the group never moves; only the
*Needs you* row carries `aria-current`. Machine headers: 13 px semibold, sentence case, 44 px.

**Transcript blocks.** Blocks sit 16 px apart, paragraphs 12, turns 24.

- **User message:** a full-width `--bg-subtle` block, padding 8/12, radius 10, 15/24, no "YOU" label.
  **Assistant markdown:** unboxed 15/24 prose.
- **Tool steps:** consecutive steps share one bordered group with hairlines. Each row: chevron, tool
  word (13 px muted), target (13 px mono, ellipsis), a chip on the right ("✕ exit 1" in danger,
  "+4 −1", "212 lines", "waiting for you"); 44 px on touch, 32 px under `pointer: fine`. Three or
  more fold to "3 steps · 2 commands, 1 read · 1 failed". Expanded: a description, a 13/20 mono panel
  with "⋯ 1,164 lines ⋯" where elided, and **Show all · 212 lines · 9 KB** (44 px).
- **Diff:** old number, new number, sign, code (13/20 mono); added rows green-3, removed red-3; the
  hunk header spans the width; lines wrap; no file header when the step names the file.
- **Thinking:** a step row with an italic first line and the duration, or "(hidden)".
- **Working row:** "◐ Working · 1m 12s · ‹activity›" (ellipsis) with a quiet **■ Stop** at its right
  end, 44 px tall, only while the agent works and the hub is reachable. Stop sends Esc (loose aim),
  with no confirm; it reads "Stopping…" until the status changes.

**Ask card (`.ask`).**

- **Collapsible.** The head row is the toggle in both states: a 44 px full-width button
  (`aria-expanded`) with ▲, the kind, "waiting 3m" and a chevron (down = hide, up = show), pinned
  while the card scrolls. Collapsed, the card is only that row as an amber-tinted bar: ▲, the short
  kind ("Permission"), the question (ellipsis), "3m" and the up chevron; its right side reads
  Sending…, Held, Changed or Not sent in those states. A dialog arrives expanded, except collapsed
  when the composer holds a draft or (touch only) has focus; focusing the composer on touch also
  collapses it. State is per dialog id; a follow-on dialog keeps it, opening the conversation resets
  it to expanded. Expanded height is capped at 55 dvh.
- **Layout, top to bottom:**
  - the head row;
  - the question (15/24, weight 600);
  - the subject, in a mono panel capped at 30 dvh;
  - a **radiogroup** of options;
  - the actions.
- **Options:** each is a 48 px `<label>` holding a radio, the TUI's own key as a keycap (1/2/3, or
  y/p/n), the label, and "Enter" on the TUI default. All options look alike, and *No* is never red.
- **Selection:**
  - **Nothing is pre-selected.** Send stays disabled until a choice is made.
  - The chosen row gets `--bg-selected` and an accent outline.
  - `approve_always` adds "Widens permissions: Claude stops asking for this command".
  - `deny_feedback` explains its two steps.
- **Typed answer:** the `needsText` row holds the radio, the keycap and a real field: a 44 px
  bordered box (`--border-strong`, white, radius 6) whose placeholder is the option label, "Type an
  answer…". The row is 54 px and grows by wrapping to 4 lines, then scrolls. Pointerdown or input selects the row; Tab/focus alone preserves selection; Send becomes **Send answer**, disabled until the field holds text. The answer is
  one line: Enter sends and pasted line breaks become spaces.
- **Actions:** Screen (named "Show screen"; hidden in Screen view) and Esc (only when the footer
  allows it) on the left, **Send** on the right. Send's right edge never moves.
- **States** (`states.html`):

  | State | What shows |
  |---|---|
  | Sending | spinner; every option locked; no left actions |
  | Held | "Offline · held on this device · expires in 5 min"; Cancel is the only left action |
  | Prompt changed | attention outline; "The prompt changed, nothing was pressed. Choose again."; choice cleared; inert 600 ms |
  | Refused | danger note with the hub's reason |
  | Answered | folds to "✓ You chose Yes · 14:03 · this phone" or "✓ You typed an answer" |
  | Unparsable | "Can't show this prompt as buttons." with Screen, Esc and Keys (opens Screen with the key pad) |

**Composer.**

- **One row, always shown:** a 16/24 field that grows from 44 px to six lines, and a 44 × 44 Send
  button. Send shows one icon per state: arrow (Send), clock (Queue),
  tray (Hold), terminal (Type); the word is hidden text inside it. For every state but Send, a
  one-line hint names it: "**Queue** · sends when the turn ends".
- **While an Ask card is up** the composer stays under it, as Queue, with "**Queue** · answer the
  prompt first; sends when done". After "No, tell Claude why" it is focused with "Tell Claude what to
  do instead".
- **Pending local echo:** the user block with a dashed border at full contrast.
  A 13 px caption sits under it: "◷ Queued · sends when the turn ends" with Cancel, "Sending…" or
  "✓ Sent 14:03".
- **Refusals:** a danger note with Review, Queue and Edit.
- **Key pad:** Screen view only. Five 44 px columns, with Enter away from the arrows. It takes the
  Ask card's place in the dock while open.

**Health, empty and error states.** Health is a word and a shape: Live (green dot), Slow (amber
dot), Reconnecting (amber ring), Offline (red square); it opens the connection sheet. Strips are for
standing conditions only ("Reconnecting… showing 14:02" with Retry). Empty states are centred: a
17 px title, a 13 px line, at most one button. Errors are danger notices ("Can't reach the hub.
Check the URL and your network.").

## Interaction (desktop keyboard)

| Keys | Where | Effect |
|---|---|---|
| 1–9 or y/p/n | Ask card visible, focus not in a field | select that option (does not send) |
| ↑ / ↓ | radiogroup | move the selection |
| Enter | Ask card with a choice | Send; with no choice it announces "Choose an option" |
| Enter | typed-answer field | Send answer (Shift+Enter does nothing: one line) |
| Esc | Ask card, focus not in the typed field | collapse it; focus goes to its head row (the **Esc button** sends Escape to the agent) |
| Ctrl/⌘+Enter | composer | Send or Queue |
| / · Alt+↑/↓ · Alt+N · Ctrl/⌘+. | anywhere | focus composer · previous/next agent · next needing you · Transcript/Screen |

Keycaps and ↵ hints appear only under `pointer: fine`.

## Accessibility

- **Targets:** 44 px or more on touch (options 48, the typed row 54). Under `pointer: fine` only
  tool rows and the segmented control drop to 32 px, above WCAG 2.2's 24. Measured: 0 targets under
  44 px on every phone screen, keyboard-up included.
- **Focus:** `:focus-visible` draws a 2 px indigo-9 ring at a 2 px offset; fields use an inset ring.
- **Contrast:** nothing below 4.5:1; the lowest run is 4.6:1, the terminal frame.
- **Roles:** transcript `role="log"`; tool rows and the Ask head are buttons with `aria-expanded`;
  the Ask card is a `group` named by its question, holding a `radiogroup`; strips are
  `role="status"`, refusals and "prompt changed" `role="alert"`; ux.md's live regions stay.
- **Reduced motion:** nothing turns, and folds are instant.

## What stays from ux.md and collie, and why

**Kept, for safety:** nothing moves under a thumb (settle-then-move and the inert windows, now
also on Stop); no red for No; shape plus word; Enter away from the arrows; Back goes up one level.

## Where the pieces live

The mockups use [tokens.css](mockups/tokens.css). The Lit app uses
[web/lit/tokens.css](../../../web/lit/tokens.css).

| Component | Lit source |
|---|---|
| Agent rows (`.row`) | [agents.ts](../../../web/lit/agents.ts) |
| Conversation header, dock, composer, keypad | [app.ts](../../../web/lit/app.ts) |
| Working row and Stop | [transcript.ts](../../../web/lit/transcript.ts) |
| Message text, tool steps, diffs | [event.ts](../../../web/lit/event.ts) and [transcript.ts](../../../web/lit/transcript.ts) |
| Ask card and options | [ask.ts](../../../web/lit/ask.ts) |
| Screen, footer, and Keys | [screen.ts](../../../web/lit/screen.ts) |
