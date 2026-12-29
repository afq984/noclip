# Transcript event design

Inputs:

- **`docs/working-decisions.md`**: the coordinator parses on the machine and keeps no state; positions are
  file identity plus a byte offset; a shrunk file means truncation.
- **`docs/design/ux.md`**: §2.3 (what each input aims at) and §7 (transcript rendering).
- **Backend**: herdr TUI 0.9.5.
- **Collie** (MIT, commit `9eeedd89`, 2026-10-31), `bridge/journal/`. Cited as `claude.ts:123`,
  meaning `bridge/journal/claude.ts` line 123. For ported code see [NOTICE](../../internal/transcript/NOTICE).
- **Sampled logs**, used for aggregate counts, key names, and sizes. The repository contains no
  log contents from the samples. The sample covered two main and nine subagent files from Claude
  Code 2.1.316 and one 1.0 MB, 305-row rollout from Codex CLI 0.162.1.

Terms: a **row** is one JSONL line, a **stream** is one log file served as one transcript, and an
**event** is one item the phone draws.

## 0. Key decisions

- **D1. Append-only events.** An event never changes after it is emitted. A tool result and a
  subagent report are new events that point at their call by `callId`. The client pairs them by a
  map lookup. Collie mutates turns in place and needs `changed` lists and a `gen/rev/seq` window
  (`reduce.ts:17-24`, `live.ts:4-21`). We don't: "since P" means the events after P.
- **D2. Ids are positions.** `EventID = (byte offset of the source row, index within the row)`,
  inside a stream that is identified by its file (§3.1). The same bytes always give the same ids.
- **D3. The parser is a pure function of one row.** It takes the row's bytes and offset plus the
  stream's static context (agent, main or subagent file) and returns events. Anything that depends
  on other rows or on directory state travels **beside** the events, never in them:
  - the subagent map (§3.5);
  - liveness (§3.7).

  So any byte range parses to exactly the full parse's events for that range. This is tested (§5.2).
- **D4. Collapsed content travels as a preview plus a handle.** That covers thinking, long tool
  output, subagent prompts and compaction summaries. The handle re-reads that one row.
- **D5. Text passes through unchanged.** String leaves of a decoded row reach the mapping, titles,
  diffs and clips exactly as the agent wrote them (§4.3).
- **D6. Unknown is shown and counted, never spoken.** An unknown row type becomes an `unknown{type}`
  event: ux.md §7.1 says "Unsupported record (type x)", shown, never hidden. It is counted for the
  drift test, and is never drawn as anyone's words (`reduce.ts:37-59`). Known bookkeeping is dropped
  silently. A row that panics its parser is `unknown{unreadable-row}`, so the rest of the conversation
  is still read and the hub stays up.
- **D7. Versioned output.** The stream header and the cursor carry the parser version `pv`. A
  change resets the client cache (§3.3).
- **D8. Standard library only.** `encoding/json`, `hash/crc32`, `crypto/sha256`, `bufio`, `os`,
  `syscall`. No SQLite and no diff library.

## 1. Event model

### 1.1 Envelope

```go
package transcript

type Agent string // "claude" | "codex"

// EventID: Off is the byte offset of the source row's first byte; N is the event's index among the
// events that row produced. Order: (Off, N). Wire form "off:n", e.g. "18734:1". Unique within a
// stream at one (Gen, pv).
type EventID struct { Off int64; N int }

type Kind string // one per body type:
// "user"     UserMsg     the operator's words, a slash command, or a harness-sent prompt
// "text"     Text        assistant prose (markdown source)
// "thinking" Thinking    reasoning; collapsed; a preview, or Hidden
// "call"     ToolCall    a tool call
// "result"   ToolResult  a tool result; refers to its call by CallID
// "task"     TaskUpdate  an async subagent finished or failed; refers to its call
// "notice"   Notice      shown but not speech: command output, compaction summary, background note
// "boundary" Boundary    "compaction" | "rewound"
// "unknown"  Unknown     a row type nobody has mapped yet (D6)

// Event is a tagged union: exactly one body pointer is non-nil, the one that matches Kind.
// Wire JSON is flat: {"id":"18734:1","ts":"2026-11-02T10:00:00.123Z","kind":"call", ...body}.
// ts is omitted when the row has none. Optional fields are omitted when empty, never null.
type Event struct {
	ID   EventID
	TS   time.Time
	Kind Kind
	User *UserMsg; Text *Text; Thinking *Thinking; Call *ToolCall; Result *ToolResult
	Task *TaskUpdate; Notice *Notice; Boundary *Boundary; Unknown *Unknown
}
```

### 1.2 Bodies

JSON tags are the lowerCamel field names unless shown. Optional fields use `omitempty`.

```go
// Clip: a string that may be shortened for the wire (§4.2). More is nil when Text is complete.
// A body's main text is an EMBEDDED Clip, so on the wire it is top-level "text" plus "more".
type Clip struct { Text string; More *More }
type More struct {
	Bytes  int    // full size, UTF-8 bytes
	Lines  int    // full line count
	Tail   string // last lines, for head+tail clips of tool output
	Handle string `json:"h"` // "<keyh>:<gen>:<off>:<n>/<field>" (§3.1); resolved by fetch
}
type Image struct { Media string; Bytes int } // placeholder only; image bytes stay on the coordinator

type UserMsg struct {
	Clip
	Source string // "prompt" | "command" | "system"; "system" is drawn as a note, never as "You"
	Images []Image
}
type Text struct { Clip; ToUser bool } // ToUser: to the user while it works on, so it stays in sight in a folded turn
type Thinking struct {
	Clip        // preview of at most 280 chars, plus More
	Hidden bool // the log keeps no readable text (Claude signature only, Codex encrypted)
	Ms     int  // duration, when the row names it (Claude thinkingDurationMs)
}

type ToolCall struct {
	CallID     string     // Claude tool_use.id; Codex call_id or item id
	Name       string     // the tool's own name, verbatim
	Label      string     // noclip's word for a tool of Codex or Antigravity, to show in place of Name; decides nothing
	Tool       string     // edit|exec|read|search|fetch|delete|move|task|plan|proposal|question|other
	Title      string     // one line, at most 200 chars (text.ts:42-45, 55-102)
	Path, To   string     // edit/read/delete/move
	Command    *Clip      // exec; up to 2 KiB inline
	Range      *[2]int    // read: [first, last]
	Query      string     // search
	Where      string     // search: path, glob or "web"
	URL        string     // fetch
	Diff       *Diff      // edit: proposed change from the input, or the applied one (§2.4)
	ReplaceAll bool       // Claude Edit replace_all: the proposed diff names every occurrence
	Agent      *AgentRef  // task
	Questions  []Question // question (AskUserQuestion)
	Plan       []PlanItem // plan (TodoWrite, update_plan)
	Proposal   *Proposal  // proposal (ExitPlanMode); up to 16 KiB inline
	Quiet      bool       // plumbing (Codex exec): drawn folded and dim
}
type AgentRef struct { Type, Desc string; Prompt *Clip } // Type: subagent_type, else model
type Question struct { Header, Question string; Multiple bool; Options []Option }
type Option struct { Label, Description string }
type PlanItem struct { Title, Status string } // pending|in_progress|done|blocked|dropped
type Proposal struct { Clip; Sum string } // Sum: of the whole text without the space around it

type ToolResult struct {
	CallID  string  // "" when the row names none
	Status  string  // ok|error|denied|stopped|running
	Clip            // the output
	Lines   int     // full line count of the output (ux.md §7.2 chips: "12 lines", "7 matches")
	Exit    *int    `json:"exit"`
	Diff    *Diff   // the applied change (Claude structuredPatch)
	Created bool    // a write that created the file
	Images  []Image
	Answers []QA    // AskUserQuestion: each question with the raw answer string
	AgentID string  // a subagent the result names (toolUseResult.agentId)
	Approved *Proposal // the plan the user approved, in place of the text (toolUseResult.plan)
	Said     *Clip     // what the user said as they sent a plan back from the app
}
type QA struct { Question, Answer string }
type TaskUpdate struct {
	CallID, AgentID string
	Status          string // lower-cased, verbatim: completed|failed|killed|...
	Clip                   // the report: <result>, else <summary>
}
type Notice struct { Code, Target string; Clip } // Target is optional
type Boundary struct { Type string }     // "compaction" | "rewound" (Codex: earlier turns not served)
type Unknown struct { Type string }      // e.g. "claude:foo", "codex:response_item/bar", "codex:item/baz"

type Diff struct { Files []FileDiff }
type FileDiff struct {
	Path, MoveTo   string
	Op             string // modify|add|delete|move|write ("write" = Claude Write)
	Added, Removed int
	Hunks          []Hunk
	More           *More // set when hunks were cut at the line cap
}
type Hunk struct {
	Old, New [2]int   // start, count; [0,0] when unknown
	Lines    []string // each starts with ' ', '+' or '-'
}
```

Notice codes are `command-output`, `summary`, `background`, `task-notification`,
`non-human-origin`, `row-too-large`, `row-overflow`, `failed`, `refused`, `interrupted` and, from a view of live
messages alone, `joined-late` and `cut-off`. `cut-off` stands in the row of a message that the agent never finished,
after its text: the harness doesn't keep that, so it's there only as long as the view. Of `refused`, `asked` says
what the agent asked and noclip couldn't pass on; the text is its words, which are only cut for a command.
Older hubs also sent `left-out` about folder settings. The app ignores it.
The client renders an origin notice as a collapsed **System** step. Its target is `task notification` for `task-notification` and
the origin kind for `non-human-origin`. The step body holds the notice text.

### 1.3 Client rules

1. **Tool cards.** A card is a `call` plus the latest `result` with that `callId`, plus the latest
   `task` with that `callId`.
   - A call with no result is pending. A `running` result stays running until its `task` arrives.
   - A `result` whose call isn't held is a standalone card until an older page brings the call in.
   - Under a `proposal`, `approved` tells that the user approved it, and another `Sum` than the call's that the plan was
     changed after they saw it. `denied` with `said` tells that they sent it back, and without that, or as `stopped`, it
     was stopped, or turned down in a terminal, where the text says how. Under any other call `said` and `approved` mean
     nothing: a tool can print the same words.
2. **Grouping.** Quiet calls fold into their group with no row of their own. Consecutive
   `unknown` events show as one "Unsupported records (types …)" row.
3. **Order and de-duplication.** Events are drawn in id order. Pages may overlap, so they are
   de-duplicated by id.
4. **The composer's aim** (ux.md §2.3: "last user turn seen") is the id of the newest `user` event
   with `source:"prompt"`, together with the stream key. The same event classification drives
   Jump to prompt, prompt hashes, echo matching, send attribution and prompt summaries.
5. **Cache.** IndexedDB records are keyed `(machine, stream key, event id)`. Next to them sit the
   stream header `{gen, pv}` and the cursor. Any `reset` deletes every record of that stream.

### 1.4 What we drop silently

- **Claude rows:**
  - `api-request`, `api-request-blob`, `api-request-shape`, `bridge-session`, `tools-used`;
  - `mode`, `permission-mode`, `atis-latch`, `ai-title`, `custom-title`, `agent-name`,
    `last-prompt`;
  - `cost-state`, `file-history-snapshot`, `file-history-delta`, `fork-context-ref`, `session-owner`;
  - `started`, `result`, `launched`, the old `summary`, `continued-in` (Later), `queue-operation`;
  - every `attachment` except a human `queued_command`;
  - `system` subtypes other than `local_command` and `compact_boundary`.

  Collie's known list is `claude.ts:723-751`. The first five rows above are new in 2.1.316.
- **Claude fields:**
  - thinking signatures;
  - `toolUseResult` beyond what §2.1 reads (it repeats stdout);
  - `wireToolInputs`, `permissionDecision`, `sandboxed`;
  - ids and plumbing: `requestId`, `parentUuid`, `cwd`, `gitBranch`, `version`;
  - `message.usage` (Later).
- **Codex:**
  - `session_meta`, `turn_context`, `world_state`, `token_usage_record`;
  - every `event_msg` except `item_completed`, interrupted `turn_aborted` and a failed `task_complete`.
    Completed `UserMessage`, `AgentMessage` and `Reasoning` items double-book `response_item`.
    Other unmapped items stay visible as unknowns.
  - `developer` messages, `<environment_context>` user messages and encrypted reasoning;
  - what Codex tells the model in `user` messages, piece by piece by its `content_item_kinds`: the
    AGENTS.md files, the environment, the text of a skill that a message names, the note after an
    interrupt, and the name and path around a picture. Whether the note after an interrupt is a
    `developer` or a `user` message depends on the model. A piece of any other kind stays,
    `shell.user_command` (`!` in the terminal) too, although the command has an item of its own.
    `images.resize_notice` is among them by its name; it was never seen. A
    `multi_agent.subagent_notification` is the same notice as Claude Code's `task-notification`;
  - row `metadata`, `internal_chat_message_metadata_passthrough`,
    `inter_agent_communication_metadata`, `response_item/additional_tools` (tool definitions) and
    `response_item/configuration_update` (the effort, once it has changed).

## 2. Mapping

### 2.1 Claude Code (`~/.claude/projects/<mangled-cwd>/<session>.jsonl`)

Checked in table order; the first match wins. "Collie" marks behaviour that collie measured.

| # | Row | Events |
|---|---|---|
| 1 | Not valid JSON, or not an object | none. Collie skips these without counting (`claude.ts:784-793`); we count them. |
| 2 | `isMeta:true` and `promptSource != "system"` | none (`claude.ts:795-800`) |
| 3 | `isSidechain:true` in a **main** file | none (`claude.ts:886`). Allowed in subagent files, where every row has it. |
| 4 | `attachment` with `attachment.type:"queued_command"`, operator's prompt¹ | `user{prompt}`, `ts` from `attachment.timestamp` (`claude.ts:532-553, 843-862, 908-910`) |
| 5 | `attachment` `queued_command` whose text is a `<task-notification>` | as row 9d (`claude.ts:848-849`) |
| 6 | `system`, `subtype:"local_command"` | Only when `content` opens with `<command-name>` or `<local-command-stdout>`: as 9b or 9c. `<local-command-stderr>`, a failed command's output: as 9c, in this row only. Otherwise none, never a prompt (`claude.ts:180-184, 878-884`). |
| 7 | `system`, `subtype:"compact_boundary"` | `boundary{compaction}`. Collie counted 281 and dropped them (`claude.ts:870-876`); ux.md §7.1 draws the divider. |
| 7a | `user` with an explicit `origin` whose `kind` differs from `"human"` | `origin.kind:"task-notification"` with a tool-use ID or an agent's task ID gives the `task` of row 9d; else `notice{task-notification}`, with `<result>` or `<summary>` when present. Other origins give `notice{non-human-origin, target: origin.kind}`. Both read the body from string content or joined text blocks. |
| 8 | `user` with `isCompactSummary:true` | `notice{summary}`, a 280-char preview (`claude.ts:1013-1018`) |
| 8a | `user` whose one text block is `[Request interrupted by user]` or `… for tool use]`, with `rowSource:"harness"`, an `interruptedMessageId`, or, on stream-json output, no `isReplay` | `notice{interrupted}`, text "Interrupted". The words alone are a prompt. An `assistant` row from model `<synthetic>` that only says `No response requested.` and is no API error: none. |
| 9 | `user` with string content | Classify (`claude.ts:146-173`): (a) `<system-reminder>` or `<local-command-caveat>`: none. (b) `<command-name>`: `user{command, "/name args"}`. (c) `<local-command-stdout>`: `notice{command-output}`, none if empty. (d) `<task-notification>`: `task{callId: <tool-use-id>, agentId: <task-id> if it matches `^a[0-9a-f]{6,32}$` (`claude.ts:83-89`), status, text: <result> or else <summary>}` when either id is present (`claude.ts:805-825`); else `notice{background, <summary>}`. (e) `<command-message>`, then `<command-name>/name`, then `<command-args>` if there are any, and nothing else, in a row without `promptSource`: a skill, or a command that is a prompt, such as one of the user's own. `user{prompt, "/name args"}`, as it starts a turn. Args that begin with what noclip writes under the user's words, for comments or files, stay below an empty line, as they were sent. The user's own words with these tags have a `promptSource`, or are a list on stream-json, and stay (**measured** with 2.1.332 and 2.1.358). An MCP prompt has its long name, `/mcp__server__prompt`. (f) Otherwise unwrap pastes (`claude.ts:102-127`) and emit `user{isMeta ? "system" : "prompt"}`. |
| 10 | `user` with list content | Per block, in order. `text` blocks: one `user` (consecutive ones joined with `\n`, pastes unwrapped, `claude.ts:929-933`). `image`: an `Image` on that `user`, or a new `user` with empty text. `tool_result`: one `result` each (§2.2). |
| 11 | `assistant` | Per block. `text` gives `text`. `thinking` gives `thinking` with `Ms` from the row's `thinkingDurationMs`, `Hidden` when the text is blank (`types.ts:41-46`). `tool_use` gives `call` (§2.4). |
| 12 | Any type listed in §1.4 | none |
| 13 | Any other type | `unknown{"claude:"+type}` |

¹ The operator's when `origin.kind == "human"`, or when there is no `origin` and either `humanTurn ==
true` or a well-formed `source_uuid` (a prompt queued through stream-json); and `commandMode` is absent or
`"prompt"` (`claude.ts:538-549`). A `prompt` that is a list of blocks maps as row 10, and row 5 reads only a string;
only a row without `prompt` falls back to `content`, then `text`, and a `prompt` of another type shows nothing. Collie de-duplicates by
`delivery_id` (`claude.ts:851-860`); re-reading a row gives the same id, so we don't need to.

A Claude `user` row can emit a prompt only if `origin.kind` is `"human"` or the `origin`
field is absent for an older CLI, and `isMeta` is false or absent. Visible `isMeta` text uses
`source:"system"`. The scalar wrapper mapping in row 9d also supports legacy task updates.

### 2.2 Claude `tool_result` blocks

Each block becomes `result{callId: tool_use_id}`.

- **Text.** `content` flattened (`claude.ts:187-196`), skipping `tool_reference` blocks (new in
  2.1.316), with ANSI stripped (`text.ts:24-30`). `Lines` is its line count.
- **Status**, the first that applies:
  - `running`: `toolUseResult.status == "async_launched"` or `isAsync == true`. The text is
    empty; the report arrives later as a `task` (`claude.ts:975-988`).
  - `stopped`: `is_error`, and the user's Interrupt ended the call, though nobody refused it. Claude Code gives a
    refusal's words then too. If the call was running, they go on with "this call was stopped while running" (tried with
    2.1.332 and 2.1.358). 2.1.358 also marks it, and calls that hadn't begun: `toolCallEnded` in the file,
    `tool_result_meta[].call_ended` as printed, both beginning with `stopped_`. With 2.1.332 a call that hadn't begun
    can't be told from a refused one.
  - `denied`: `is_error` and the text begins as Claude Code's own words for a call that wasn't let run. Only the
    beginning counts, for `stopped` too: a command that failed may have printed the same words.
  - `error`: `is_error`.
  - `ok`: otherwise.
- **`image` blocks** become `Images` (`claude.ts:223-239`).
- **From `toolUseResult`** (self-contained, `claude.ts:281-329`):
  - `structuredPatch[]` becomes `Diff`, one file, with `Hunk.Old = [oldStart, oldLines]` and
    `New = [newStart, newLines]`;
  - an empty or absent `originalFile` sets `Created`;
  - `agentId` (if it matches the agent-id pattern) sets `AgentID`;
  - `answers` (an object keyed by question text) become `Answers`, in document order. A pick is its label, several are
    joined by `, `, and own words stand as typed;
  - `response` beside `questions` and `answers`, one reply typed to the whole card, becomes an answer too: to the card's
    one question, or with an empty `Question` if the card has several (measured with 2.1.332 and 2.1.355);
  - `exitCode`, `exit_code` or `returnCode` set `Exit`. None of them appear in 2.1.316 Bash
    results, whose keys are `stdout, stderr, interrupted, isImage, noOutputExpected,
    returnCodeInterpretation, persisted*`, so `Exit` is usually nil.

### 2.3 Codex 0.162.1 (`~/.codex/sessions/YYYY/MM/DD/rollout-<ts>-<id>[_<segment>].jsonl`)

**Code mode, as seen in the sampled 0.162.1 rollout.**

- **Calls.** All 39 tool calls are `custom_tool_call` named `exec`. Their `input` is JavaScript
  calling `tools.exec_command` (44 times), `tools.write_stdin` (10) and `tools.apply_patch` (5).
- **Outputs.** All 38 are lists of 2–4 `input_text` blocks, with no exit-code trailer.
- **Items.** The structured facts are in `event_msg/item_completed`:
  - `CommandExecution` (40): keys `command[]`, `parsed_cmd[]`, `exit_code`, `status`,
    `aggregated_output`, `duration`, `process_id`, `source`;
  - `FileChange` (5): `changes{path: {type, unified_diff, move_path}}`, `status`, `stdout`,
    `stderr`.
- **Item ids** match no `call_id` (0 of 46). 11 of 46 items lie outside every exec call/output
  window.

So each item maps to a self-contained call and result, and `exec` itself is plumbing.

| Row (`type` / `payload.type`) | Events |
|---|---|
| `session_meta` with `history_base` set | `boundary{rewound}` (this file is a rewind segment; the retained history is Later, §7) |
| `response_item/message`, role `user` | `user{prompt}` from the `input_text` blocks; none if the text opens with `<environment_context>` (`codex.ts:308-314`) or its pieces are all Codex's own (§1.4). A subagent's report is `notice{task-notification}`. `input_image` blocks become `Images`. |
| `response_item/message`, role `assistant` | `text` from the `output_text` blocks (`codex.ts:431-444`). `phase` (`commentary`) is ignored. |
| `response_item/message`, any other role | none (`codex.ts:432-437`) |
| `response_item/agent_message` | assistant `text` from readable `content` blocks (observed `input_text`); encrypted blocks are discarded |
| `response_item/additional_tools` | none: harness tool definitions, not speech |
| `response_item/reasoning` | `thinking` from `summary[].text`, or `thinking{Hidden}` when there is none. All 41 in the sampled rollout were empty (`codex.ts:446-467`). |
| `response_item/custom_tool_call`, name `exec` | `call{tool:"other", quiet:true, title: first non-blank line of input}`. Patches are never scraped out of the JavaScript. |
| `response_item/custom_tool_call_output` (exec) | `result{status:"ok", text:"", more:{bytes, lines, h}}`. The output stays behind a handle. |
| `response_item/function_call`, `custom_tool_call` (other names) | `call` as collie: JSON-string `arguments`, raw-string `input` (`codex.ts:156-202`) |
| `response_item/function_call_output`, `custom_tool_call_output` (other) | `result`: unwrap `{"output","metadata"}` and take `Exit` from `metadata.exit_code` (`codex.ts:136-154, 264-306`) |
| `event_msg/task_complete` with an `error` | `notice{failed}` with its message: the turn failed. Codex writes no message then (measured, 0.180.0) |
| `event_msg/turn_aborted` with `reason:"interrupted"` | `notice{interrupted}`. In 0.177.3 the adjacent developer message is context. |
| `event_msg/item_completed`, `CommandExecution` | N=0 `call{callId: item.id, name:"exec_command", tool, title, command}`; N=1 `result{callId: item.id, status, exit: exit_code, text: aggregated_output}` |
| `event_msg/item_completed`, `FileChange` | N=0 `call{callId: item.id, name:"apply_patch", tool:"edit", path, diff}`; N=1 `result{status, text: stderr}` |
| `event_msg/item_completed`, `UserMessage`, `AgentMessage`, `Reasoning` | none (double-booked) |
| `event_msg/item_completed`, `AgentMessage` with `delivery:"async"` | `text{toUser}`: a message that Codex sent with `send_message_to_user_async` or `request_user_input_async` while it works on. The latter's questions have their choices as a list in the text. Its call and output, which have the item's ID as `call_id`, show nothing in a conversation (measured, 0.180.0) |
| `compacted` | `boundary{compaction}` |
| `event_msg/item_completed`, `McpToolCall`, `ImageView`, `ContextCompaction`, `Extension` of kind `clock.sleep`; `response_item/web_search_call` | none: rows of their own say the same (measured, 0.180.0) |
| `event_msg/item_completed`, `WebSearch`, or `Extension` of kind `web.search` | N=0 web search/fetch `call`; N=1 `result` containing readable titles, URLs and snippets |
| `event_msg/item_completed`, `SubAgentActivity`, kind `started` | `call{tool:"task", name:"subagent", callId:"codex-agent:"+agent_thread_id, agent:{type:model, desc:agent_path}}` |
| `event_msg/item_completed`, `SubAgentActivity`, kind `interacted` or `completed` | `task{callId:"codex-agent:"+agent_thread_id, agentId:agent_thread_id, status:kind}`; no report text is present |
| `inter_agent_communication_metadata` | none: `trigger_turn` is transport bookkeeping |
| `event_msg/item_completed`, other item type | `unknown{"codex:item/"+type}` |
| other known rows (§1.4) | none |
| any other `type` or `response_item` type | `unknown{"codex:"+type[+"/"+payload.type]}` |

**Additional mappings.** `Extension/web.search` and `WebSearch` carry completed web activity: `search` uses `action.query`, then
`action.queries`, then the item query; `openPage` (`open_page`) uses `action.url` and becomes `fetch`;
`findInPage` (`find_in_page`) uses `action.pattern` and URL (or `where:"web"` when absent). Titles are capped at
200 characters. Its result is marked `ok` because the item completed, without inferring HTTP
status; previews/fetch use normal result clipping. References and thumbnails are omitted.
Unknown extension kinds/actions and subagent activity kinds remain unknown events.

Subagent activity IDs differ between lifecycle rows, so the thread ID supplies a stable,
namespaced pairing key. `interacted` is preserved as a nonterminal status; `completed` ends the
card. A suffix parse can display an orphan task without reading earlier rows. No Codex child
stream discovery or cross-stream joins are added. `agent_message` has no user role and carries
inter-agent words, so readable blocks become assistant text; the event model has no sender field.
Encrypted blocks and `trigger_turn` do not add words. Newer 0.167.0 `additional_tools` records
are tool manifests and are dropped, as are Claude ownership-only `session-owner` rows (§1.4).

**`CommandExecution` details.**

- **Command.** `command` was always `["/usr/bin/bash","-lc",script]` (argc 3). If argv is
  `[shell, "-lc"|"-c", s]`, show `s`; otherwise show argv joined with spaces. `Title` is its
  first line.
- **Tool** from `parsed_cmd`: `read` when every entry has `type:"read"`, with `Path` from the first
  entry (7 of 44 entries were `read`, the rest `unknown`); otherwise `exec`.
- **Status:** `ok` when `status:"completed"` and `exit_code == 0`. `error` when the exit code is
  non-zero or the status is `failed` (8 of 40). Any other status is also `error`, and the drift test
  counts it.

**`FileChange` details.**

- One `FileDiff` per entry, sorted by path. `type: "update"` gives `op:modify`, or `op:move` when
  `move_path` is set. Only `update` was seen; the drift test counts other values, and `add` and
  `delete` map to themselves.
- `unified_diff` starts at `@@` (all 5 in the sample, with absolute paths). Parse
  `^@@ -a(,b)? \+c(,d)? @@` headers and the ` `/`+`/`-` lines. Skip `\ No newline` lines.

**Version drift.** Codex changes its format between versions:

- collie read 0.156 with `exec` preambles and trailers (`codex.ts:204-246`);
- the 0.163.0 fixtures carry `ordinal` and `history_base`;
- 0.162.1 adds `item_completed` items.

On a version without items, commands show only as quiet `exec` rows whose output can be fetched.
That is degraded but honest. The drift test (§5.3) is the early guard. `session_meta.history_mode`
(`"paginated"` on 0.162.1 and on collie's 0.163.0 fixtures; `state_5.sqlite` defaults to
`legacy`) is not interpreted: both observed files are plain append-only JSONL. The drift test
counts its values.

### 2.4 Tool classification and diffs

- **Classification.** Port collie's classifier: the closed kind list, the name table, question
  detection by shape, plan parsing and the field picks (`tool-call.ts:63-91, 101-167, 264-349,
  362-436`). Port the title summariser too (`text.ts:47-102`). Kinds map as
  `execute→exec`, `other→other`, and the rest by name.
- **Claude `Edit`.** The proposed diff is one hunk, `Old/New = [0,0]`: every `old_string` line as
  `-`, then every `new_string` line as `+`. With `replace_all:true`, set `ReplaceAll`; the applied
  diff in the result shows every occurrence.
- **Claude `Write`.** `op:"write"`, every line `+`. A final newline, here and in `Edit`, ends the
  last line and is no line of its own.
- **Claude `MultiEdit`.** No proposed diff; the result's `structuredPatch` still gives the applied
  diff.
- **Codex.** Diffs come only from `FileChange` (§2.3).

### 2.5 Collie edge cases

| Edge case | Collie | Supported | Handling |
|---|---|---|---|
| Plumbing carried in user strings; pastes | `claude.ts:102-173` | yes | row 9 |
| `local_command` envelopes only | `claude.ts:175-184` | yes | row 6 |
| `isMeta` dropped except system-sent | `claude.ts:795-800, 914` | yes | rows 2, 9e |
| Message absorbed mid-turn (attachment) | `claude.ts:836-862` | yes | row 4 |
| Queue tracker | `claude.ts:556-706` | no | Later |
| Async Agent, `<task-notification>` | `claude.ts:805-825, 975-988` | yes | `running` result, then `task` |
| Orphan result | `claude.ts:994-1003` | yes | client rule 1.3.1 |
| Refusal vs failure | `claude.ts:244-262`, `codex.ts:251-262` | yes | `denied` |
| `structuredPatch`, `created`, `agentId` | `claude.ts:281-312` | yes | §2.2 |
| AskUserQuestion answer splitting | `claude.ts:266-270, 313-328` | no | raw answers; split Later |
| Hand-over `continued-in`; root-uuid heuristic | `claude.ts:1026-1096, 1302-1365` | no | pid path (§3.6); Later |
| Multiple roots | `claude.ts:1098-1154`, `codex.ts:629-657` | no | Later |
| Subagent files, containment | `claude.ts:1156-1211` | yes | §3.5 |
| Codex double-booking; `developer`; environment context | `codex.ts:25-30, 308-314, 417-437` | yes | §2.3 |
| Codex JSON-string arguments; raw custom input | `codex.ts:156-202` | yes | non-exec calls |
| Codex exec preamble and trailer | `codex.ts:204-246` | no | exec is quiet |
| Codex content-hash ids | `codex.ts:88-120` | no | offsets (D2) |
| Codex `history_base` chain | `codex.ts:15-23, 557-750` | no | `boundary{rewound}`; Later |

## 3. Positions and discovery

### 3.1 Stream identity, ids, positions, handles

- **Key.** Names the file:
  - Claude: `claude/<sessionId>`, or `claude/<sessionId>/<agentId>` for a subagent;
  - Codex: `codex/<sessionId>` or `codex/<sessionId>_<segmentId>`.

  A conversation is keyed by its stream key. A new session id (`/clear`, resume) or a new Codex
  segment (a rewind) is a new key, so it opens as a new conversation. `keyh` is the CRC-32 of the
  key, as 8 hex digits.
- **Gen.** Fingerprints this incarnation of the file: `hex(sha256(inode as decimal + "\n" +
  firstLine)[:8])`, where `firstLine` is the bytes up to and including the first `\n`, capped at
  64 KiB. A file with no complete row yet has `Gen = ""`.
- **Header.** Every reply carries `stream{key, gen, pv}`. `pv` is the agent parser's version
  constant, bumped on any change in output.
- **Pos** (for `before`) is `"<keyh>:<gen>:<off>"`.
- **Handle** is `"<keyh>:<gen>:<off>:<n>/<field>"`, with field one of `text`, `command`, `prompt`,
  `diff` and `summary`.

Neither a Pos nor a handle is valid for another file or incarnation.

### 3.2 Reading rules

1. A raw `\n` always ends a row (`reduce.ts:10-15`). Offsets count bytes, never characters
   (`files.ts:301-306`). A trailing `\r` is trimmed.
2. **No read ever parses a trailing fragment:** not `since`, not `tail`, not `before`.
   - The cursor stops at the fragment's first byte (`files.ts:260-264, 307-318`).
   - `tail` starts reading backward at the last `\n`.
3. A read that starts inside the file drops the bytes up to and including the first `\n`, unless
   it starts at 0 or right after a `\n` (`files.ts:323-326`).
4. **Row size.** `MaxRow` is 64 MiB. A longer row is skipped and yields `notice{row-too-large}`.
   Rows near 1 MB (images) are normal (`files.ts:229-238`). The largest rows in sampled logs were 136 KB for
   Claude and 42 KB for Codex. Use `bufio.Reader`, never `bufio.Scanner`.
5. **Decoding.** Each row is decoded once into an order-preserving tree, using `json.Decoder.Token`
   with objects as ordered key lists. Then it is mapped. Document order keeps
   `answers` and `changes` deterministic.

### 3.3 Cursor and resets

```go
type Cursor struct {
	KeyH   uint32
	Gen    string
	PV     string
	Off    int64  // next unread byte; always the start of a row
	Anchor uint32 // CRC-32 (IEEE) of bytes [max(0, Off-64), Off)
}
// Wire: "c3:<keyh>:<gen>:<pv>:<off>:<anchor>". Opaque to the hub; the client reads only <off>.
// The older "c2:<keyh>:<gen>:<pv>:<rv>:<off>:<anchor>" form is accepted only when well formed,
// and always resets (check 2). Any other string is refused.
```

`since` checks, in order:

| # | Check | Reset reason on failure |
|---|---|---|
| 1 | `KeyH` matches the open stream | `foreign` |
| 2 | `pv` is current and the cursor is not in the older `c2` form | `version` |
| 3 | `Gen` is unchanged; `Gen` going from `""` to a value with `Off == 0` is **not** a change | `rewritten` |
| 4 | `size >= Off` | `truncated` |
| 5 | the anchor bytes match | `rewritten` |

The first failure returns `reset{reason}` and a fresh `tail`; the client deletes the stream's cache
(ux.md §7.3: "Transcript was rewritten, reloading"). An initial `transcript.watch` from a `c2` cursor
also starts with that reset, and with no file it returns an empty page at offset 0.

The web client caches the last page per conversation. On start it drops a cached page whose cursor is
in the `c2` form, because its range cannot be compared with current pages, so the next tail replaces
it rather than merging with it.

A file missing at stat time returns nothing and keeps the cursor (`files.ts:283-286`), unless the
cursor needs a reset: a cursor for another key returns `reset{foreign}` and a legacy `c2` cursor
`reset{version}`, each with an empty page and a fresh cursor for the requested stream at offset 0. There is no
catch-up limit: `since` pages under a budget and sets `more`.

### 3.4 Codex rewind

Codex writes a rewind as a new segment file whose `session_meta.history_base` points at the base
(`codex.ts:15-23`; collie's 0.163.0 fixtures). The live process holds that new segment open, so
discovery (§3.6) serves it, under a new key.

The segment's first row yields `boundary{rewound}`, which the client draws as "Rewound, earlier turns
not shown". The retained history is not read (Later, §7).

### 3.5 Subagents (Claude)

- **Files.** The log is `<projectDir>/<sessionId>/subagents/agent-<agentId>.jsonl`, with
  `agent-<agentId>.meta.json` beside it (`claude.ts:1156-1211`). Meta keys measured: `agentType`,
  `description`, `toolUseId`, `parentAgentId`, `spawnDepth`.
- **The map beside the events.** Every `read` reply of a Claude stream carries
  `agents: {toolUseId: {agentId, type, desc}}`, built from the meta files at read time. It sits
  beside the events (D3), and the client merges it.
- **Async results** also name `toolUseResult.agentId` (§2.2).
- **Opening one.** ux.md routes subagents by `toolUseId`, so `open{parent: key, toolUseId}`
  resolves through the meta files. It gives the stream `claude/<sid>/<aid>`, parsed with sidechain
  rows allowed (`claude.ts:1409-1427`).
- **Nesting.** Nested subagents share the same flat folder (`parentAgentId`).
- **Card counts.** "N steps · 2m" fills in once the subagent stream is read, which the client does
  when the card is expanded or visible while running.

### 3.6 Discovery: from a pane to a file

herdr 0.9.5 reports `agent_session` only after `herdr integration install`. noclip supports
other discovery paths for installations without those optional hooks.

**Primary path.** Call `pane.process_info`; it gives `foreground_processes[].pid` plus name, argv
and cwd. For each pid, by `pane.agent`:

- **Claude.** Read `~/.claude/sessions/<pid>.json`. Measured keys: `pid`, `sessionId`,
  `procStart`, `status`, `cwd`, `startedAt`, `updatedAt`, `version`, `kind`.
  - Accept it only if field 22 of `/proc/<pid>/stat` equals `procStart` and
    `sessionId` is a canonical uuid (`claude.ts:75-81`).
  - Find `<sessionId>.jsonl` by checking `~/.claude/projects/*/` (`claude.ts:1219-1237`).
  - Found: `live` (plus `status`). Not found yet: `pending`.
- **Codex.** List `/proc/<pid>/fd/*` with `readlink`. Keep targets whose real path is inside
  `~/.codex/sessions` and named `rollout-*-<uuid>(_<uuid>)?.jsonl`.
  - In embedded mode the Codex PID holds its rollout open. See the
    [daemon mode details](integrations.md#codex-cli-01670-embedded-vs-daemon-mode).
  - If several are open, take the greatest name. That gives `live`; none gives `pending`.

**Fallback**, when no live process matches (the agent exited, or `process_info` failed):

1. If herdr does report `agent_session`, use it only when its `agent` equals `pane.agent`
   (Collie `HERDR_API.md:335-348`).
   - Claude: the project scan above.
   - Codex: walk `YYYY/MM/DD` in descending order; in the first day folder with a match, the
     greatest matching name (`codex.ts:637-684`).
2. Otherwise use the stream key the hub last saw for this pane (its session sightings,
   working-decisions.md), passed as `open{key}`. The shape is validated, then the path is built and
   contained.

Either way the stream is `exited`.

**Safety.**

- An id must match the uuid pattern before it touches a path.
- Every path is `realpath`'d and must stay inside its root (`files.ts:98-121`). Symlinks out of the
  root read as "not found".
- `kind:"path"` refs are refused (`claude.ts:1131-1133`).

### 3.7 Liveness

`open` and every `read` return `liveness{state, reason}`:

- `live` and `pending` come from the primary path;
- `exited` from the fallback;
- `none`, with reason `unwatched`, from a hub that reads this computer's files with no herdr to ask: the session may
  still run;
- `stale` when the process found belongs to another agent than `pane.agent`, or a ref has a bad
  shape. No transcript is served then;
- `none` when nothing was found.

`watch` reruns the primary path every 2 s. If the live process now names another key (`/clear`,
resume, a Codex rewind), it pushes `moved{key}`, and the hub opens that key as a new conversation.

## 4. Wire size, trimming, text, calls

### 4.1 Measured size

Measured with aggregate-only scripts on the sampled logs listed under Inputs, simulating this model with §4.2 trimming as
compact JSON.

| Logs | Raw | Trimmed | gzip(trimmed) |
|---|---|---|---|
| Claude main sessions | 2.5 MB | 7.8% | 2.6% |
| Claude subagent files | 13.7 MB | 9.7% | 3.0% |
| Codex rollout | 1.0 MB | 13.4% | 3.0% |

Most raw bytes are things we drop:

- **Claude:** `api-request-blob` and `api-request-shape` (573 KB of the first 1.9 MB),
  `prompt_snapshot` attachments (290 KB), thinking signatures (212 KB against 431 B of thinking
  text), and `toolUseResult` repeating stdout.
- **Codex:** encrypted reasoning (218 KB), `exec` outputs that the items repeat, and the
  `item_completed` duplicates.

Tool output dominates what is left. gzip shrinks trimmed JSON about 3.3×. The hub-to-phone
link uses WebSocket `permessage-deflate`. A 64 KiB first screen is about 20 KiB on the wire.

### 4.2 Trimming (ux.md §7.2–7.3)

Cuts land on UTF-8 boundaries, and on line boundaries where a
limit counts lines.

| Field | Inline | Beyond |
|---|---|---|
| `user.text`, `text` | 16 KiB | head 16 KiB (`user`: 4 KiB) + More |
| `thinking` | 280 chars | More |
| `call.command` | 2 KiB | head + More |
| `call.agent.prompt`, `notice{summary}` | 280 chars | More |
| `call.diff`, `result.diff` | 120 lines over all hunks (Write: 40) | `FileDiff.More` |
| `result.text` | ≤ 40 lines and ≤ 4 KiB | head 20 lines (≤ 2 KiB) + `More.Tail` 20 lines (≤ 2 KiB) + More |
| Quiet results (Codex exec) | none | More only |
| `task.text`, `notice.text` | 1 KiB | head + More |
| Images | never | `{media, bytes}` |
| Questions, plans | collie's guards (`tool-call.ts:194-208`) | — |

### 4.3 Text

- **Unchanged.** After decoding (§3.2), string leaves are mapped as they are, including multi-line
  values such as `aggregated_output`, `unified_diff`, tool inputs and JSON-string `arguments`. A
  secret-shaped string is shown like any other text.
- **Parsing.** If a JSON string does not parse, the title falls back to its raw line
  (`codex.ts:156-183`).
- **Fetch.** Clips and `More.Bytes` measure the original value. `fetch` re-derives the same field
  and slices it, with offsets in UTF-8 bytes.
- **Images** are placeholders only. Image data is never sent. Serving images goes behind a setting
  (Later).

### 4.4 Coordinator calls

These are coordinator requests over the stdio channel. The hub forwards them and stores no
transcript text.

| Call | Request | Reply |
|---|---|---|
| `transcript.open` | `{pane{id, agent}, agentSession?, key?, parent?{key, toolUseId}}` | `{stream, liveness}` |
| `transcript.read` | `{key, mode:"tail"\|"since"\|"before", cursor?, before?: Pos, budget?{bytes, turns}}` | `{stream, liveness, events[], agents?, start: Pos, cursor, fromStart, more, reset?{reason}}` |
| `transcript.fetch` | `{key, handle, offset?, limit?}` | `{text, offset, total}` (≤ 20 KiB per call), or `{diff}` for `/diff` |
| `transcript.watch` | `{key, cursor}` | a stream of `read` replies and `moved{key}` |

- **`open`** calls `pane.process_info` on the local herdr socket itself (§3.6). Tests inject it.
- **`tail`** reads backward from the last `\n` until `budget.turns` user prompts are included or
  `budget.bytes` of events are collected, whichever comes first. The default is 3 turns or 64 KiB
  (ux.md §7.3); slow mode uses 1 turn. The reply starts at that turn's prompt.
- **`before`** reads backward from `before` with the same budget. `fromStart` means offset 0 was
  reached.
- **`since`** reads forward from `cursor`. It stops at 64 KiB of events or 16 MiB raw, and then
  sets `more`.
- **`watch`** stats the file every 500 ms and reruns discovery every 2 s (§3.7). Its cursor lives
  only as long as the stream.

### 4.5 Sync, end to end

1. **Open.** `open` then `read tail`. Store the events, `stream` and `cursor` (rule 1.3.5).
2. **Reconnect.** `read since cursor` returns only the new events. On `reset`, drop and reload. On
   `more`, call again. If the backlog is large and the user is at the bottom, the client may take
   `tail` instead and keep the hole: it knows `start`, and scrolling up fills the hole with
   `before`.
3. **Scrolling up** calls `read before <Pos of the oldest event held>`.
4. **"Show all"** calls `fetch handle`.

## 5. Tests

### 5.1 Goldens ported from collie

- **Format.** `internal/transcript/testdata/{collie,synthetic}/<agent>/<case>.jsonl` plus `<case>.events.json` (wire JSON, one event per
  line). Regenerate the goldens with
  `bazel run //internal/transcript:transcript_test -- -test.run=^TestGoldensAndSuffixP2$ -update`.
- **Inputs.** Rebuilt from collie's row builders (`claude.test.ts:34-60`). Collie's three Codex
  rewind files are copied byte for byte. Attribution is in the Appendix.

| Collie tests | Port as |
|---|---|
| `claude.test.ts:62-131` (id shape, summaries, ANSI) | unit tests |
| `claude.test.ts:134-275` (user text, `system` command rows) | goldens `claude/envelopes`, `claude/system-commands`. Add: a `local_command` without an envelope gives nothing. |
| `claude.test.ts:278-593` (parse) | goldens `claude/parse-*`, with §4.2 limits |
| `claude.test.ts:1013-1107` (structured call) | golden `claude/tools` |
| `claude.test.ts:1109-1197` (images) | golden `claude/images` (placeholders) |
| `claude.test.ts:1428-1636` (absorbed mid-turn) | golden `claude/absorbed`, user-turn assertions only |
| `claude.test.ts:1638-1686` (AskUserQuestion) | golden `claude/question` (raw answers) |
| `claude.test.ts:1688-1760` (pastes) | unit tests plus a golden |
| `claude-subagent.test.ts:57-235` (async lifecycle) | golden `claude/subagent-async` |
| `claude-subagent.test.ts:237-407` (subagent resolve and containment) | locate tests, plus the meta.json map |
| `codex.test.ts:45-310`, except `:303` (cursor) | goldens `codex/parse-*` |
| `codex.test.ts:312-324` (output unwrap) | unit tests |
| `codex.test.ts:510-552` (steer) | golden `codex/steer` |
| `codex-rewind.test.ts:56-65` + fixture segment 2 | goldens in `collie/codex/rewind/` (`boundary{rewound}` first) |
| `read-since.test.ts:30-331` | `jsonl` reader tests, one per case; the catch-up bound (`:164-213`) becomes `more` |

### 5.2 New tests

- **Code mode** (`codex/code-mode`, synthetic): an exec whose `CommandExecution` item lands after the
  exec output, a failed command, a `read` parsed command, a two-file `FileChange`, empty reasoning
  and an `<environment_context>` prompt. Expected: a quiet exec, item pairs keyed by item id, files
  sorted by path, hidden thinking.
- **P1 chunking.** `since` with random stops and budgets concatenates to the full parse.
- **P2 suffix.** For every row start k, `[k, EOF)` parses to the full parse's events with
  `Off >= k` (D3). Run it over every golden.
- **P3 backward.** `before` pages concatenate to the full parse.
- **P4 torn writes.** Append in random chunks; no mode ever parses a partial row.
- **P5 resets.** Each gives its reason: truncate, rename-replace, same-length rewrite, a different
  first row, a `pv` change. `Gen` going from `""` to a value at `Off == 0` is not a reset.
- **Pass-through.** Token-shaped text in every clipped field, in `unified_diff` lines, in JSON-string
  arguments and across ANSI escapes comes back unchanged, and a `fetch` slice at any offset is a slice
  of the original.
- **Discovery** (fake `HOME`, `/proc` and `process_info` seams): Claude `procStart` match and
  mismatch; Codex fds with 0, 1 and 2 rollouts; a symlink out of the root; agent mismatch;
  fallback by `agent_session` and by key.
- **Trimming.** Every §4.2 limit, and a `fetch` round-trip to the full text.

### 5.3 Drift test (the early guard for format changes)

`bazel test //internal/transcript:drift_test --test_env=NOCLIP_DRIFT_TEST=1 --test_output=all` runs the opt-in audit. It reads
`~/.claude/projects/**/*.jsonl`, `~/.codex/sessions/**/rollout-*.jsonl` and any paths supplied via
`--test_env=DRIFT_ROOTS`, through the production parsers.
Use `--test_env=DRIFT_HOME=/path/to/home` to audit a different home directory.

It reports names and counts of:

- `unknown` events by type;
- Codex: `event_msg` and item types, `parsed_cmd[].type`, change types, item `status`,
  `history_mode`, `cli_version`, `custom_tool_call` names;
- Claude: `system.subtype`, `attachment.type`;
- block types and roles;
- top-level keys and `toolUseResult` keys missing from per-type allowlists;
- tools classified `other`;
- bad rows, rows over 64 KiB or over `MaxRow`;
- the §4.1 ratios.

The audit reports countable names matching `^[A-Za-z0-9_.:-]{1,64}$` and a separate
`unknownNames` total for other names. Set `--test_env=DRIFT_STRICT=1` to fail on unknown
record types or names.

Run it on every machine before a coordinator upgrade and after any Claude Code or Codex update. A
new name becomes a mapping row only after the test has seen it in real data.

## 6. Packages

| Package | Contents |
|---|---|
| `internal/transcript` | model, wire JSON, id/Pos/handle/cursor codecs, ordered decode, clipping, classifier, titles, ANSI, unknown counter |
| `internal/transcript/jsonl` | byte-exact reader (forward, backward, tail), Gen, anchor, `MaxRow`, containment |
| `internal/transcript/claude` | parser, envelopes, pastes, sessions/pid reader, project scan, subagent meta map |
| `internal/transcript/codex` | parser (code-mode items, `unified_diff` hunks), fd scan, date-walk fallback |
| `internal/transcript/conv` | stream: discovery, liveness, Tail/Since/Before/Fetch/Watch, versions |
| coordinator RPC | thin handlers |

## 7. Future work

- **Claude conversation continuity:**
  - in-file rewind (a `parentUuid` branch, with cuts the client must keep, so `before` pages are
    hidden too);
  - the resume marker;
  - the root-uuid fallback;
  - the `continued-in` hand-over chain.

  The PID path names the live file.
- **Codex `history_base` chain.** Serve the retained history in front of a rewind segment, with
  cuts (`codex.ts:557-750`).
- **Diffs.** A Myers line diff for proposed Edits; MultiEdit proposed diffs.
- **`turn` events and the context meter.**
  - Claude: `message.usage`.
  - Codex: `token_usage_record` (it has `turn_id` and per-request `usage`) plus
    `task_started.model_context_window`. Never `token_count`, which names no turn.
- **Images.** Fetching them, behind a setting. Image data is never sent.
- **AskUserQuestion answer splitting** (`claude.ts:266-270`).
- **Unverified rows**, each added once the drift test sees it:
  - Claude: `[Request interrupted by user]` (giving an `interrupt` kind), `<bash-input>`/`<bash-stdout>`,
    `system/api_error`, `isApiErrorMessage` (giving an `error` kind), and `toolUseResult.interrupted`;
  - Codex: other `turn_aborted` reasons, `event_msg/error`, `local_shell_call`,
    `parsed_cmd` `search`/`list_files`, and injected `user` messages of other
    kinds.
- **Multiple roots.** `CLAUDE_CONFIG_DIR` and `CODEX_HOME`, readable from `/proc/<pid>/environ`.
- **Not planned yet:** the message queue, spill files (`tool-results/*.txt`), and Codex subagent
  threads.

## Appendix: fixture attribution

`internal/transcript/testdata/README.md` documents the fixture sources:

- `collie/codex/rewind/` holds files copied unchanged from collie
  `bridge/journal/fixtures/codex-rewind/2026/10/19/`.
- Cases marked "from collie" are rebuilt from collie's `bridge/journal/*.test.ts`, commit
  `9eeedd89b380ac19005da6aa0f72f09a1df2df9c`, https://github.com/AltanS/collie, MIT License,
  Copyright (c) 2026 Altan Sarisin. The full licence is in `internal/transcript/testdata/COLLIE-LICENSE`.
- All other fixtures are synthetic, and none come from a real transcript.
