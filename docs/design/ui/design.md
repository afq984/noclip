# UI design: one scale, little chrome, select then Send

**Direction**

1. **One type scale.** T3 Code's sizes from 11 to 18 px. Seven spacing steps on a 4 px
   grid. Five radii.
2. **Less chrome.** The phone conversation spends 13 % of its height on chrome. At 390 × 844, a waiting
   prompt leaves 373 px of transcript and 655 px once collapsed.
3. **Neutral surfaces.** T3 Code's zinc surfaces with one blue accent. Amber appears only where an
   agent needs you, red only for harm.
4. **The dialog is a form.** Choose an option, then press Send. Nothing is pre-selected. A typed
   answer is just another option.
5. **Same components everywhere.** The phone shows one pane, the desktop list plus conversation.
   Screen replaces the transcript at every width.

## Tokens

The Lit app's tokens ([web/lit/tokens.css](../../../web/lit/tokens.css)) take T3 Code's design
tokens and measurements as their base (`docs/decisions.md`, Look and feel), re-implemented in
noclip's own CSS. T3 Code builds on Tailwind CSS v4's palette, type scale and 4 px spacing.

- **Colour:** T3 Code's zinc light theme and true-black dark theme. The canvas is zinc-25 (black),
  the sidebar zinc-50 (raised neutral-950), cards and the composer white (raised neutral-950), and
  the user's messages sit on a zinc-200/100 mix. One blue primary marks Send, links and focus.
  Amber still appears only where an agent needs you, red only for harm.
- **On a card:** buttons, fields and code on a sheet, a card or the message field stand on
  `--bg-raised`, in the dark a step lighter than the card; the page's black would look like a hole. A
  field there has `--border-raised`, which can be seen in both themes.
- **Dark mode:** each semantic colour holds both values in `light-dark()`. It follows the system
  unless `data-theme` is set on the root.
- **Type:** T3 Code's stacks, led by Inter (Inter Variable), self-hosted in the app's assets and
  cached by the service worker with the shell, so it works offline and needs no CDN. A one-time
  download such as the shell and its fonts matters less than the hub's live traffic (owner, review
  comment C11, 2026-12-18); the fonts have their own budget (ux.md §8.1). Inter matches T3 Code, but
  the font is noclip's choice. Text is 14 px for
  prose and labels and 12 px for meta, and 16 px in fields on touch screens, since iOS zooms below
  16 px.
- **Radius:** T3 Code's 0.5 rem base: 4, 6 and 8 px for controls, 12 px for cards and 16 px for the
  composer and user messages.
- **Measurements:** a 52 px header, a sidebar of 256 px (288 in a window from 1100 px), a 736 px conversation column, 32 px rows with a
  mouse and 44 px targets on touch.

The mockups ([tokens.css](mockups/tokens.css)) keep the earlier Radix-based tokens; they predate
this base.

## Layouts

**Phone (< 900 px), Agents.** A 52 px header holds "Agents", the health word, History and
Settings; below it *Needs you*, then the machine groups. All ten fixture rows fit on a 390 × 844 screen.

**Phone, Conversation.**

- **Header (52 px):** Back; the name above a meta line; a 44 px **Screen** icon toggle
  (`aria-pressed`); ⋯. In the meta line "mark + word" never shrinks and "· machine · kind · folder"
  ends in an ellipsis.
- **Transcript:** fills the rest.
- **Dock:** the Ask card (Transcript or Screen view) *or* the key pad (Screen view only), then the
  composer card, which is always there. The Ask card collapses to a 44 px bar (see Ask card). When
  the conversation runs short, only the Ask card gives way: the composer keeps its actual height,
  and with Screen open the footer and one terminal line stay whole. The card's actions are always
  pinned to its bottom edge; in a card too short to pin its head as well, the head scrolls with the
  body. A small down chevron on the line over the actions says that more is below. If even the key pad and the composer
  can't fit, the dock itself scrolls, so Type, Send and every key stay reachable.
- **Screen** replaces the transcript; inverse video uses selected background, accent text and weight 600.
  Custom/256 foregrounds are neutral; dim is muted. Fit selects the largest of Screen's own six sizes
  (11, 12, 13, 14, 16 and 18 px) that fits the widest line, or 11 px with sideways scroll; desktop opens at Fit and phones at 12 px. A footer holds "rev · age", −, +, Fit, refresh and **Keys**
  (all 44 px). Keys opens the key pad in the dock; leaving Screen closes it.
- **Settings** is a page reached from Agents.
- **Connection** is a word on the Agents header. A standing condition floats as a 44 px strip under
  the header without pushing text; in Screen view it pushes the terminal down instead.

**Desktop (≥ 900 px).**

- Two columns: list (256 px, 288 from 1100 px) and conversation.
- The header has a **Transcript | Screen** segmented control. Screen replaces the transcript in the
  conversation pane at every width, as on the phone (`desktop.html`); there is no third column.
- A file opens beside the conversation it was opened from, whose message field stays in use. Under
  1400 px the list makes way: the conversation is 400 px and the file the rest, and the
  conversation's header has **‹**, which does what the file's × does, with the number of other
  agents that need the user in amber (the one on screen has its question in sight). From 1400 px all three stand side by side, the conversation 400 to 440 px.
  A cursor that's in the field stays there as a file opens. Escape closes the file after whatever
  is in front of it: a menu, a sheet, a picture, an open
  comment. The conversation's text wraps anew; the link that was pressed stays where it is.
- A step that presented a change has a card below it: the title, then the number of files and the
  counts. It ends its group of steps, so the card is never folded away, and stands 8 px from the
  rows around it. While its change is open the frame is blue. Once a later revision has a card, the
  earlier one is a grey line, "‹title› · Revision 1", which still opens; a deleted change's cards are
  grey lines, "‹title› · Deleted", that don't. A long title is cut, never what stands behind it.
  Where nothing was added or removed there are no counts, here or in the view.
- A change an agent presented (api.md, "Presented changes") stands where a file does, over the
  screen on a phone. Its head has the title, the revision, the number of files, which lists them to
  jump to one, and the counts. All files are on one page, each under a grey head that stays at the
  top while one is in the file, and folds it. Old and new lines are in one column at every width,
  with both numbers at a desk and one on a phone, where the `@@` lines are left out too. Lines wrap,
  the rest two characters further in. Neither numbers nor the `+` and `−` are part of a selection.
  Where there are more, the head's revision lists them all. One presented while an earlier one is
  read leaves it as it is, with "Revision 2 is here" and **Show** in the head.
- Its lines and selected words take comments as a file's do, removed ones too, which count in the old file: "Removed
  line 37", "Line 36 to removed line 38", with selected text its column, "Removed line 32:21". Away
  from the change, in the list and in the message, the place names it too, "keys.go:50 · ‹title› ·
  revision 1", with any words on a line of their own; a message that has no title to go by says
  "revision 1 of a change". A range stays in its file. The comments are of the
  revision they were made on, and wait in the same chip as those on files, whose line says
  "Revision 2" while all are of one. Once sent they stay at their lines on that revision, with no
  frame and a grey line at the side, "Sent 14:20".
- **Sheets** with one thing to do have its button at the end, 24 px below the words: at the right at a
  desk, across the sheet on a phone. Explanations are muted; what one loses or risks is in the text
  colour. A second thing to do ("Delete box…") is a row under a line at the foot, as in "⋯".
  Cancel stands beside what it cancels, to its left.
- **Marks among words** are drawn (`marked` in icons.ts), as each device draws characters such as ◷ and
  ✕ in its own way. The Chat view still writes them as characters.
- **New agent**, at a desk: places and message stand near the middle of a high window, and grow upwards.
  "Where", the places' icons, the notes and what's typed have one left edge.
- **More (⋯)**, at a desk: a menu 320 px wide, 4 px under its button and right-aligned with it, over
  nothing dimmed. Rows are 32 px, words in the text colour with a small grey icon where they lead
  away, and a grey ground under the mouse. ↑ and ↓ go through them. Escape and a press beside it close
  it, without a ×; the button has the focus again, also after a sheet that a row opened. On a phone it
  is a sheet with the same rows and words, 44 px high.
- What it lists is settled as it opens: a row whose time is over is disabled, a new prompt isn't added,
  so nothing moves under a finger. The prompts scroll by themselves and open at the newest; a row grows
  with its prompt up to two lines, three on a phone. The rows below them are always in reach.
- **The model picker** at a desk: 340 px wide, 4 px above the button that names the model and starting
  where it does, over nothing dimmed and without a ×, as ⋯. ↑ and ↓ go through models and levels,
  from the chosen model on, and ← and → through the levels. Escape and a press beside it give the
  cursor back to the message. On a phone it is a sheet. In both it keeps the height it had with its
  first list, so no model moves as the levels of effort go and come; what doesn't fit scrolls.
- **Under the mouse and chosen** look different: a row under the mouse has a grey ground; the chosen one
  has `--bg-selected` and a tick (a filled circle in questions). Neither has a frame of its own, and
  the tick's room is there before it is, so no word moves.
- A host agent's ⋯ has **Changes**: a sheet with its presented changes, the newest first, each with
  its title, latest revision, time, size and how many comments on it aren't sent, and **Delete…**,
  which asks first and says that those go too. Its last line says how much of the agent's room is
  used.
- Transcript, Ask card and composer share one centred `--measure-conversation` (736 px) column, so
  reading and answering line up.
- Settings is a 560 px dialog. The health word sits in the list header, and strips span the
  conversation column.
- With nothing open, the conversation pane says "Pick an agent", with Alt+N for the next one
  needing you (`agents.html` at 1440).

## Components

**Agent list row (`.row`).** T3 Code's sidebar row: a two-line grid with 6/10 px padding and an 8 px
radius; a one-line row is 32 px with a mouse and 44 px on touch. Hover tints the row
grey, 6 % of zinc-900 (9 % of white in dark): T3 Code's own can hardly be seen. The selected row is a
white card (15 % in dark) with a hairline ring, so the two differ. Line 1: a 12 px
CSS-shape mark, the name (14/20, 500) and "Word · age" (12 px) on the right; the name gives way
first. Line 2: 12 px muted with an ellipsis; in *Needs you* it starts with the box or machine and is
full-contrast. Marks: ▲ blocked, ✕ error,
● done, half disc working, ring idle, dashed ring unknown, bar ended; flags ■ unseen, a pencil for a draft. A
blocked agent keeps a one-line slot in its group, so the group never moves. Group headers: T3 Code's
section labels, 12 px medium muted, 32 px with a mouse and 44 px on touch; their arrow is a drawn
14 px mark, never a letter, which a font places as it likes. The sidebar's icon buttons are 28 px with
a mouse, their marks 16 px; the first mark and the last stand where the rows' content begins and ends.

**The conversation's column.** Text, field, cards, strips and filter stand between the same two lines
at every width, with a scroll bar or without. The margin is 12 px up to a room of 400 px, grows evenly
to 48 px at 832, and from there the column keeps its 736 px and stands in the middle.

Text fades out over 12 px under the header and above the field, clear of the scroll bar. "↓ Latest"
lies over it on `--bg-over`, in the dark lighter than the text's ground and the user's messages.

**Transcript blocks.** Blocks sit 16 px apart, 12 with a mouse; paragraphs, lists, code and tables
12; turns 24. Rows of the agent's work that follow each other touch, and their arrows stand where the
text starts.

- **User message:** T3 Code's bubble: right-aligned, at most 80 % wide, `--bg-subtle`, padding 12,
  radius 16, 14/23, no "YOU" label. Its lines that begin with `> `, or are `>`, outside ``` fences,
  are drawn as a quote: a 2 px `--border-focus` line, muted words, no mark, 4 px to the words below
  it and 12 px to the next quote; one blank line beside it isn't drawn. Copy gives what was typed.
  **Assistant markdown:** unboxed 14/23 prose, every line 23 high, with code or a link
  in it too. Headings are 18, 16 and 14 px, 24 above and 8 below. Lists keep their levels, 4 between
  points; code, tables and paragraphs under a point stand in it. A task shows its box, which isn't
  pressed. A table breaks only between words, scrolls by itself, and from four columns is up to 640 px
  wide on a phone; a column holds 224 px at most there, 384 at a desk. A long line of code goes on
  two characters further in than it begins, at most 16; a tab is 4 wide, 2 on a phone.
  A code block has a thin border and no bar: its language and Copy stand in it, not to be selected, in
  grey. Comments are grey, keywords `--code-keyword`, strings `--code-string` (`code-colours.ts`, no
  library); an unknown language stays plain.
- **Tool steps:** T3 Code's quiet work-log rows: muted, no box or hairlines, an 8 px radius on hover.
  Each row: a 16 px outline picture of its kind (`stepIcon` in icons.ts, drawn for noclip, all with one
  stroke and in the row's own colour), tool word, target (mono 12 px on the word's baseline, ellipsis), a chip on the right ("exit
  1" in danger with a drawn cross, "+4 −1", "212 lines", "waiting for you"), and the arrow, always drawn at the end; 44 px
  on touch, 32 px under `pointer: fine`. Three or more fold to "3 steps 2 commands, 1 read" under a
  picture of layers, with "1 failed" as a grey chip. Expanded: the row has the whole path or command,
  on several lines if needed, to be selected and copied, and stays where it was pressed. Below it one
  panel from the column's left edge to its right, its parts set apart by a thin line: a 13/20 mono
  text with "⋯ 1,164 lines ⋯" where elided, and **Show all · 212 lines · 9 KB** (44 px). Nothing in
  it repeats the row.
- **Diff:** old number, new number, sign, code (13/20 mono); the number columns are as wide as the
  change's highest line number, and a number never breaks; added rows green-3, removed red-3; the
  hunk header spans the width; lines wrap, two characters further in than they begin, and tabs are
  4 wide, 2 on a phone, as in the file view; no file header when the step names the file.
- **Links:** underlined, in the link colour. A web link ends in a small "↗", since it opens outside
  noclip; a file link has none. A path in code marks keeps its code font and ground.
- **Pictures from an agent:** up to 240 px high and 480 wide, radius 6, with a 1 px edge drawn over the
  picture, so that a white one ends in light colours and a black one in dark. Several in a paragraph
  stand 8 px apart, two in a row or more where they are narrow. One taller than 2.4 times its width
  shows its top and fades at the bottom. "Changed since this message" is a small label in its lower
  left corner, or only "Changed" where that takes more than a line.
- **File view:** 13/20 mono from edge to edge, tabs 4 wide. The line numbers are muted and stay at the
  left when the text scrolls sideways. The line a link names has the subtle grey ground and a 3 px
  blue bar at its left; not amber, which means "waits for you".
- **Comments on lines:** picked lines look like the line a link names, which goes quiet while they do.
  At a desk a blue 20 px "+" covers the end of the number under the mouse. The comment stands under its
  lines from where the code starts, up to 560 px wide, in the text's font: with a solid frame and a
  small shadow while it is written, with a dashed one a step darker than a waiting message's until it is
  sent. Each says what it's on, small and grey above its words. On a phone long lines wrap two
  characters further in, tabs are 2 wide, and the bar below the text has 52 px of its own.
  Away from the file, in the list and in the message, a comment is its place, small and grey, above its
  words, with a thin line between two. The list shows two lines of each, the message all.
- **Comments in Markdown:** a picked paragraph, heading, point, table row or code block has the same
  grey ground and blue bar, the bar 12 px left of the text or of a point's dot. The "+" stands left of
  the words, 4 px clear of them and centred on their first line; over a list it covers the dot. A
  table's rows start where the text does. The comment starts where the part's words do. In a table it
  is as wide as what shows of the table, 360 to 560 px, and stays there when the table scrolls.
- **What a comment covers:** a 1.5 px grey line runs from 3 px below the top of its first line down
  into the left edge of its box, at the height of what it's on, for as long as there is the comment.
  Lines that run beside each other stand 5 px apart left of the code, in a gap of 20 px between
  numbers and code that's there wherever one can comment; in Markdown 4.5 px apart left of the text's
  column. The later a box comes, the further left its line, so that none cross; of two that end at
  the same line the shorter one's box comes first. A fourth shares the outermost. The one that
  stands out (being written, else under the mouse or with the keyboard's focus) has a 3 px blue
  line, and its lines the subtle grey ground and dark numbers; the open field's lines have no bar.
  The "+" lies left of the lines.
- **Selected text:** text selected in a file, or in its Markdown, can have a comment. At a desk a 32
  px **Comment** with a speech bubble, grey under the mouse, stands 6 px below the end of the
  selection once the button is let go, above its start when selected upwards or where there's no room
  below; a click elsewhere or Escape undoes it. On a phone nothing floats over the system's menu: the
  bar shows the words in quotes, cut to one line, with **Comment**. A comment's words are underlined,
  dashed 1.5 px while it waits and solid blue 2 px while it stands out, when only they have the grey
  ground; no underline where the text there isn't those words any more. Selecting all the text of
  lines makes an ordinary comment on them.
- **What it's called:** the line with the column, counted from 1: "Line 29:11 “until”" on the card,
  "notes.md:29:11 · “until”" in the list and the message; over lines "42:5–44:12". In Markdown the
  card has the words alone. A Markdown column is the source's, and said only where the words can be
  nowhere else in it (`source-place.ts`); without one, words that repeat get "(2nd of 3)".
- **Thinking:** a step row with an italic first line and the duration, or "(hidden)".
- **Working row:** "◐ Working · 1m 12s · ‹activity›" (ellipsis) with a quiet **■ Stop** at its right
  end, 44 px tall, only while the agent works and the hub is reachable. Stop sends Esc (loose aim),
  with no confirm; it reads "Stopping…" until the status changes. For a box's or the host's agent
  it says only "◐ Working · 1m 12s".

**Ask card (`.ask`).**

- **A card like the composer's:** the same ground, line, 16 px corners and soft shadow, 8 px above it.
  Everything in it starts 16 px in, where a message's words start: ▲, the header, the question, the
  subject, the radios and the first action's word. Send stands 8 px from the right and bottom, over
  the composer's own Send. A question, a permission and a plan look alike.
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
  - an exact question's header ("Generator"), muted, on a line of its own;
  - the question (14/23, weight 600);
  - the subject, in a mono panel capped at 30 dvh;
  - a **radiogroup** of options;
  - the actions.
- **Options:** T3 Code's question rows, with no box of their own: a 16 px radio (18 px on touch), the
  label at 14 px medium in the full text colour, a description at 11 px muted, "Default" on the TUI default, and the TUI's own key as
  a keycap at the right edge (1/2/3, or y/p/n). Rows are 32 px with a mouse and 44 px on touch. All
  options look alike, and *No* is never red.
- **Selection:**
  - **Nothing is pre-selected.** Send stays disabled until a choice is made.
  - The chosen row gets a light `--bg-selected` fill and a filled radio (an accent disc with a
    white centre).
  - `approve_always` adds "Widens permissions: Claude stops asking for this command".
  - `deny_feedback` explains its two steps.
- **Typed answer:** the `needsText` row holds the radio, the keycap and a real field: a 44 px
  bordered box (`--border-strong`, white, radius 6) whose placeholder is the option label, "Type an
  answer…". The row is 52 px and grows by wrapping to 4 lines, then scrolls. Typing, pasting or editing in the field, or the row's own radio, selects the row; a click or tap in the field, a selection, a swipe and Tab don't. Send becomes **Send answer**, disabled until the field holds text. The answer is
  one line, and pasted line breaks become spaces.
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

- **A card, always shown:** T3 Code's composer, 16 px radius with a soft shadow. A borderless field
  on top grows from 44 px to six lines (16/24 on touch, 14/24 with a mouse); attach and a round Send
  sit below it, 32 px with a mouse and 44 px on touch. With the cursor in the field the card's
  line is darker. The card shares the transcript's 736 px column. Send keeps the arrow for Send and Queue,
  and shows a tray (Hold) or terminal (Type); the word is hidden text inside it. For every state
  but Send, a quiet 12 px line in the card's bottom row, between attach and Send, says what will
  happen: "Sends when the turn ends".
- **Quote** is there while text of the conversation is selected: the word alone, 32 px high with a
  mouse and 44 on touch, `--border-strong` on `--bg-card`, at the left of the row under the field. It
  covers the line about sending, which keeps its room, so nothing moves; in a narrow row the model's
  name is cut, not Quote. Nothing lies at the selection: the system's menu and Copy stay as they are.
- **While an Ask card is up** the composer stays under it, as Queue, with "Sends after you answer
  the prompt". After "No, tell Claude why" it is focused with "Tell Claude what to
  do instead".
- **Pending local echo:** the user block with a dashed border at full contrast.
  A 13 px caption sits under it: "Queued · sends when the turn ends" after a drawn clock, with Cancel, "Sending…" or
  "✓ Sent 14:03".
- **Refusals:** a danger note with Review, Queue and Edit.
- **Key pad:** Screen view only. Five 44 px columns, with Enter away from the arrows. It takes the
  Ask card's place in the dock while open.

**Health, empty and error states.** Health is a word and a shape: Live (green dot), Slow (grey
dot), Reconnecting (grey ring), Offline (red square); it opens the connection sheet. Strips are for
standing conditions only ("Reconnecting… showing 14:02" with Retry), on a neutral ground: amber says
that something waits for the user, and being offline doesn't. Empty states are centred: a
17 px title, a 13 px line, at most one button. Errors are danger notices ("Can't reach the hub.
Check the URL and your network.").

## Interaction (desktop keyboard)

| Keys | Where | Effect |
|---|---|---|
| a printed keycap (1–9, y/p/n) | Ask card visible, focus not in a field | select that option (does not send); exact cards print none |
| ↑ ← / ↓ → | a pick-one radiogroup | move the selection, past an option that cannot be chosen |
| Enter | a pick-one option already chosen, with Send enabled | "Press Send to answer", in the count's place; drawn under `pointer: fine`, otherwise only announced |
| Enter, Space | an option | choose or toggle it; never sends |
| Enter | Send | send |
| Enter, Space held | anywhere on the card | a repeating Enter does nothing; a Space release counts only where the press began |
| pointer press | any control of the approval card, or of the transcript's question card | counts only if it began on that control, usable, with the same card and answer, and it has stayed usable and in place; not as the second half of a double tap on something else |
| Enter | typed-answer field | send, only when the typed answer is checked, has text and the card is complete; otherwise a line under the field says what is missing (Shift+Enter does nothing: one line) |
| Enter | deny-reason field | send No with the reason, on a complete card (Shift+Enter: new line) |
| Esc | Ask card, any option or button | collapse it; focus goes to its head row (the **Esc button** sends Escape to the agent) |
| Esc | a card's text field | focus that field's option (a second press collapses) |
| Ctrl/⌘+Enter | composer | Send or Queue |
| / · Alt+↑/↓ · Alt+N · Ctrl/⌘+. | anywhere | focus composer · previous/next agent · next needing you · Transcript/Screen |

Keycaps appear only under `pointer: fine`.

## Accessibility

- **Targets:** 44 px or more on touch (options 44, the typed row 52). Under `pointer: fine` controls
  and rows drop to T3 Code's 32 px, the sidebar's and the segmented control's buttons to 28, above
  WCAG 2.2's 24; a link in a text is as high as its line. Measured: 0 targets under
  44 px on every phone screen, keyboard-up included.
- **Focus:** whoever uses the keyboard sees a 2 px primary ring just inside the control (outside one
  that has the primary colour itself). A press with a mouse or finger takes it away until the next
  key, also where a dialog then takes the focus. A text field shows its cursor and a darker line
  instead, however the focus came.
- **Hover** shows on everything that can be pressed, by one tint that works on every surface, and a
  stronger one while pressed. Touch has none, so nothing stays marked after a tap.
- **Scroll bars** with a mouse are 6 px, with no arrows and no track, as T3 Code's; the mouse takes
  hold of 10 px, and under it they are drawn that wide. They lie in the margin, so rows keep their
  place. Nothing but code, tables and the Screen scrolls sideways.
- **Contrast:** text keeps 4.5:1 on every surface, tinted ones included, in both themes
  (`tokens.spec.ts`); light muted text is a step darker than T3 Code's zinc-500 for that.
- **Roles:** transcript `role="log"`; tool rows and the Ask head are buttons with `aria-expanded`;
  the Ask card is a `group` named by its question, holding a `radiogroup`; strips are
  `role="status"`, refusals and "prompt changed" `role="alert"`; ux.md's live regions stay.
- **Opening:** a sheet with its ground, the command menu and a question's card fade in (120 ms), and
  a phone's sheet rises 8 px (150 ms). Everything stands where it will stay from the start: only the
  phone's sheet moves, and a press that begins while it does counts for nothing. Keys count at once.
  A sheet that opens from another is there at once, and closing is immediate. A tint comes at once
  under a pointer or press and goes in 120 ms.
- **Reduced motion:** nothing turns, rises or fades, and folds are instant.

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
| A presented change | [change-view.ts](../../../web/lit/change-view.ts) |
| Its card in the conversation | [change-card.ts](../../../web/lit/change-card.ts) |
| Comments on its lines | [change-comments.ts](../../../web/lit/change-comments.ts) |
| The list of changes | [changes-sheet.ts](../../../web/lit/changes-sheet.ts) |
| Ask card and options | [ask.ts](../../../web/lit/ask.ts) |
| Screen, footer, and Keys | [screen.ts](../../../web/lit/screen.ts) |
