import type { AttachLimits, ChannelCall, ChannelResult, ChatAgent, ChatReply, ChatRequest, FilePosition, PeerChat } from "./chat.ts";
/** Hand-written hub.v1 wire model: docs/design/api.md §2 and transcript-events.md §1. */
export type AgentKind = string;
export type Status = "idle" | "working" | "blocked" | "done" | "unknown";
export type EventID = `${number}:${number}`;
export type Pos = string;
export type Cursor = string;
export interface More {
  bytes: number;
  lines: number;
  tail?: string;
  h: string;
  /** The text still grows: its rest can be fetched once this is gone. */
  writing?: true;
}
export interface Clip {
  text: string;
  more?: More;
}
export interface ImageStub {
  media: string;
  bytes: number;
  width?: number;
  height?: number;
  /** Where the picture loads from: a host agent's tool result, once it's filed. */
  url?: string;
}
export interface Diff {
  files: FileDiff[];
}
export interface FileDiff {
  path: string;
  moveTo?: string;
  /** "copy", as "move", has `moveTo`. */
  op: "modify" | "add" | "delete" | "move" | "copy" | "write";
  added: number;
  removed: number;
  hunks?: { old: [number, number]; new: [number, number]; lines: string[] }[];
  more?: More;
  /** These five are of a presented change's files (api.md, "Presented changes"). */
  binary?: true;
  /** As git writes them, such as "100755". Both where the mode changed. */
  oldMode?: string;
  newMode?: string;
  oldNoNewline?: true;
  newNoNewline?: true;
}
export interface Question {
  header?: string;
  question: string;
  multiple?: boolean;
  options?: { label: string; description?: string }[];
}
export interface PlanItem {
  title: string;
  status: "pending" | "in_progress" | "done" | "blocked" | "dropped";
}
/** A plan that the agent asks the user to approve. `sum` is the same for the same text, also
 * where the text is cut. */
export type Proposal = { sum: string } & Clip;
export interface ToolCall {
  channel?: ChannelCall;
  callId: string;
  name: string;
  /** noclip's word for the tool, to write where the harness's `name` isn't one to read. What
   * compares goes by `name` and `tool`. */
  label?: string;
  tool:
    | "edit"
    | "exec"
    | "read"
    | "search"
    | "fetch"
    | "delete"
    | "move"
    | "task"
    | "plan"
    | "proposal"
    | "question"
    | "other";
  title: string;
  path?: string;
  to?: string;
  command?: Clip;
  range?: [number, number];
  // Where a read starts, if it says; range is there only with a count of lines too.
  line?: number;
  query?: string;
  where?: string;
  url?: string;
  diff?: Diff;
  replaceAll?: boolean;
  agent?: { type?: string; desc?: string; prompt?: Clip };
  questions?: Question[];
  plan?: PlanItem[];
  /** Of a call with `tool: "proposal"`, whose `title` is the plan's first line. */
  proposal?: Proposal;
  quiet?: boolean;
}
/** What an agent asked: `server` is a question from the MCP server `from`, and of `other` the text is
 * only the request's name. `secret`: the answer to one of its questions is. */
export interface Asked {
  what: "question" | "server" | "command" | "files" | "access" | "other";
  from?: string;
  subagent?: boolean;
  several?: boolean;
  secret?: boolean;
  folder?: string;
  reason?: string;
}
/** What a notice of noclip's says happened to an agent: its turn ended, was interrupted or
 * ended with an error; it stopped between turns, or in the middle of its work; it didn't start,
 * or nobody can tell whether it did. `undelivered`: a message to it from the agent whose
 * conversation this is wasn't delivered, as it stopped first. */
export type NoticeEvent = "ended" | "interrupted" | "error" | "stopped" | "cut_off" | "failed" | "unknown" | "undelivered";
type EventBody =
  | ({
      kind: "user";
      source: "prompt" | "command" | "system";
      /** The harness took it while a turn ran, so it starts none. Only Claude Code says so. */
      mid?: true;
      /** There when not all of it is the user's: an agent wrote it all (`agent`, and `name`
       * which it chose), or some of it may be (`mixed`), or the hub can't tell (empty). With `event` it is
       * noclip's notice about `agent`, which this one started, and the text is what that
       * agent said: its last message, its error, or what a failed start printed. It can be "".
       * With `undelivered`, `agent` may also be this one's starter, and the text is the message. */
      from?: { agent?: string; name?: string; event?: NoticeEvent; mixed?: true };
      images?: ImageStub[];
      /** The pictures and files sent with an agent's message, in the order attached. Such a
       * message has no `images`: those are pictures pasted in a terminal. */
      files?: SentFile[];
      /** The comments sent with an agent's message; `text` is then the user's words alone. */
      comments?: LineComment[];
      /** On the first message of a run that came after cut-off work: who cut that work off, as
       * `Agent.interrupted`. */
      interrupted?: "user" | "noclip" | "itself";
    } & Clip)
  /** `links`: of a finished text of a host agent, the paths in it that open as files. */
  /** `toUser`: the agent sent it to the user while its turn goes on. It stays in sight when the
   * turn folds, and isn't the turn's answer. */
  | ({ kind: "text"; toUser?: true; links?: TextLink[]; boxLinks?: TextLink[] } & Clip)
  | ({ kind: "thinking"; hidden?: boolean; ms?: number } & Clip)
  | ({ kind: "call" } & ToolCall)
  | ({
      kind: "result";
      channel?: ChannelResult;
      callId: string;
      /** "stopped": the user's Interrupt ended the call. Nobody had refused it. */
      status: "ok" | "error" | "denied" | "stopped" | "running";
      lines: number;
      exit?: number;
      diff?: Diff;
      /** The call presented a change: a card stands below its step. */
      presented?: PresentedChange;
      created?: boolean;
      images?: ImageStub[];
      answers?: { question: string; answer: string }[];
      agentId?: string;
      /** The result of a call with `tool: "proposal"`. The user approved this plan, there in
       * place of `text`: if its `sum` isn't the call's, they saw another one. */
      approved?: Proposal;
      /** Or they sent it back with these words, and `status` is "denied"; without them, also as
       * "stopped", it was stopped. Not the user's under any other call: a tool can print what
       * looks like it. */
      said?: Clip;
    } & Clip)
  /** `desc`: what the subagent `agentId` was started to do, where its report's summary says. */
  | ({ kind: "task"; callId?: string; agentId?: string; status: string; desc?: string } & Clip)
  | ({
      kind: "notice";
      code:
        | "command-output"
        | "summary"
        | "background"
        | "task-notification"
        | "non-human-origin"
        | "row-too-large"
        | "row-overflow"
        | "joined-late"
        | "channel"
        | "hook-prompt"
        /** A view of a box's live messages began partway through one. */
        | "joined-late"
        /** An error ended the turn here. The text is the harness's reason, or empty. */
        | "failed"
        /** `asked` is what the agent asked of the user or of noclip, which couldn't pass it on. The
         * text is the questions with their options, or the command, or why it asked. */
        | "refused"
        /** The agent never finished the message before this in its row, and its harness doesn't
         * keep it: it's here only while someone reads the conversation. The text says so. */
        | "cut-off"
        /** The user's Interrupt ended the turn here. */
        | "interrupted"
        /** Antigravity's reply was cut short, or it reports an error: the end of the turn where
         * the agent did nothing after. */
        | "cut"
        | "error"
        /** Older hubs asked for trust in a terminal. Ignore that notice. */
        | "left-out";
      target?: string;
      asked?: Asked;
    } & Clip)
  | { kind: "boundary"; type: "compaction" | "rewound" }
  | { kind: "unknown"; type: string };
/** `uid` names an event of a box for good, also where `id` is numbered anew:
 * for the reader's place and opened groups, never for merging. */
export type TranscriptEvent = { id: EventID; uid?: string; ts?: string } & EventBody;
export interface AskInput {
  command?: string;
  description?: string;
  reason?: string;
  cwd?: string;
  timeoutMs?: number;
  background?: boolean;
  path?: string;
  diff?: FileDiff;
  edits?: number;
  replaceAll?: boolean;
  exists?: boolean;
  content?: Clip;
  url?: string;
  prompt?: string;
  server?: string;
  tool?: string;
  json?: string;
  files?: FileDiff[];
  patch?: string;
}
export interface AskQuestion {
  header?: string;
  question: string;
  multiSelect: boolean;
  options: { label: string; description?: string; preview?: string }[];
}
export interface AskAnswer {
  q: number;
  picks: number[];
  text?: string;
}
export interface AskDetail {
  t: "ask.detail";
  re: string;
  dialog: string;
  inputSha: string;
  input: AskInput;
  questions?: AskQuestion[];
  truncated?: { bytes: number; shownBytes?: number; lines: number };
}
/** What was said in another program, oldest first: what the user wrote there, and the answers' texts. */
export interface ElsewhereWords {
  t: "elsewhere.words";
  re: string;
  said: string;
  words: { by: "user" | "agent"; text: string }[];
  /** Something was left out to fit into 48 KiB: answers first, then the user's own. */
  cut?: true;
}
export interface AskOption {
  reason?: boolean;
  clipped?: boolean;
  hint?: string;
  n: string;
  key?: string;
  label: string;
  role:
    | "approve"
    | "approve_always"
    | "deny"
    | "deny_feedback"
    | "answer"
    | "submit"
    | "other";
  def?: boolean;
  needsText?: boolean;
}
export interface Ask {
  badge?: string;
  source?: "hook" | "screen";
  state?: "pending" | "sending" | "answered" | "answered_elsewhere" | "unknown" | "fallback";
  inputSha?: string;
  prev?: string;
  fallbackCause?: "interrupted" | "disconnected";
  hold?: { until: number };
  tool?: {
    name: string;
    kind: "bash" | "edit" | "multiedit" | "notebookedit" | "write" | "webfetch" | "mcp" | "codex_exec" | "codex_patch" | "question" | "other";
  };
  input?: AskInput;
  questions?: AskQuestion[];
  more?: boolean;
  lines?: number;
  id: string;
  hash: string;
  exact: string;
  kind: "permission" | "question" | "plan" | "trust" | "unknown";
  parsed: boolean;
  title: string;
  subject?: string;
  question?: string;
  options: AskOption[];
  footerKeys?: string[];
  multi?: [number, number];
  callId?: string;
  openedAt: number;
  asOf: number;
}
export interface Machine {
  m: string;
  label: string;
  state: "up" | "connecting" | "down" | "incompatible";
  since?: number;
  error?: string;
}
export type AgentRef = { m: string; term: string };
/** Why a box isn't plainly in its phase. The hub's word, never the box's (api.md §2.9). */
export type BoxReason =
  | "delete_stop" | "delete_files" | "delete_records"
  | "incomplete"
  | "pending_install"
  | "start_failed"
  | "exited"
  | "start_unconfirmed"
  | "stop_unconfirmed"
  | "recovery_failed"
  | "closed"
  | "stalled"
  /** The hub couldn't check the box. Nothing is known to have changed. */
  | "check_failed"
  /** An unexpected box process is running. Neither Start nor Stop touches it: it is stopped on the host. */
  | "unit_active"
  /** The hub's protected paths changed while the box was starting or running. */
  | "settings_changed"
  /** The box answered in a protocol the hub doesn't speak, before it was ever ready. */
  | "incompatible";
/**
 * What came of copying one harness's login into a box. `none`: Host has none. `failed`: the box
 * still has what it had. `unknown`: it can't be told. `restart`: the box must be restarted once
 * before it can take one.
 */
export type LoginCopy = "copied" | "none" | "failed" | "unknown" | "restart";
/** A folder of the host that a box has bind-mounted, or is to have. Home is `~`. */
export interface BindMount {
  path: string;
  /**
   * The folder as a start in this box takes it, and as `Agent.cwd` then has it: absolute, under
   * /host. Absent from a hub that starts no agent there.
   */
  at?: string;
  /** Read-write; left out is read-only. */
  write?: true;
  /**
   * Left out where the box has it as listed, or is stopped. A running box's: "next", from its next
   * start (also where only `write` changed); "removed", mounted until the box stops; "out", left
   * out of this start, for `why`; "unknown", the hub can't tell.
   */
  state?: "next" | "removed" | "out" | "unknown";
  why?: "gone" | "link" | "no_access" | "protected" | "failed";
  /** Known places of login keys that it is, holds or lies in. */
  keys?: string[];
}
export interface Box {
  /**
   * The box's bind-mounted folders, one for each that's chosen or still mounted. Absent where a
   * box can't have any.
   */
  bindMounts?: BindMount[];
  /** This running box program accepts attachments. */
  filesIn?: boolean;
  deletion?: { why: string; left: string[] };
  /** When each harness's login was last copied into the box again, in hub milliseconds. */
  loginCopied?: Record<string, number>;
  /**
   * The box's permanent ID, as the launcher accepts it (lowercase letters,
   * digits and hyphens). Not a machine: a box runs on the hub's host.
   */
  box: string;
  label: string;
  /** The one entry that isn't a box: the host, its `box` "host". Absent on boxes. */
  kind?: "host";
  /** The harness kinds chosen for the box. */
  harnesses: string[];
  /** The lifecycle phase the hub records for the box. */
  phase:
    | "creating"
    | "stopped"
    | "starting"
    | "running"
    | "stopping"
    | "deleting";
  /**
   * While running, why the hub can't take new work: recovering means it is
   * reconnecting or catching up, and restart means the box speaks an
   * incompatible protocol, so the user has to stop and start it.
   */
  router?: "recovering" | "restart";
  /** What the last attempt found. Whether the box takes work is `router`'s to say. */
  reason?: BoxReason;
  /** With `reason: "start_failed"`, one line of noclip's own launcher on why, never of what the
   * box printed. */
  why?: string;
  /** The agent `stalled` or `recovery_failed` is about. */
  agent?: string;
  /**
   * What a new agent can be started with here, by the harness's `kind`, as the harness listed
   * it last. One that never has isn't in it: then a start of it names no model and no effort.
   */
  modelsOf?: Record<string, ModelChoice[]>;
  /** Claude Code's of these, for an app from before `modelsOf`. A hub from before it has only this. */
  models?: ModelChoice[];
}
/**
 * A harness a box can be given, and what noclip can do with its agents. The app offers what is
 * said here and never goes by the harness's name: what isn't said isn't offered. The entry of an
 * agent is the one with its `kind`.
 */
export interface BoxHarness {
  /** Can read files attached to messages. */
  files?: boolean;
  kind: string;
  name: string;
  /** Whether an app from before `places` can start its agents, which it offers as it does Claude Code's. This one goes by `places`. */
  agents: boolean;
  /**
   * The modes it can be started in, the default first. Absent: a start names none. The
   * app sends only listed ones. They are ones that don't ask for permission.
   */
  modes?: string[];
  /** Where its agents can be started, among what has it in `Box.harnesses`. Absent: nowhere. */
  places?: ("host" | "box")[];
  /** A start can name a model and an effort, of the box's `modelsOf`. */
  models?: true;
  /**
   * A running agent reads a login copied again, from its next message on. Absent: it isn't
   * known to.
   */
  rereadsLogin?: true;
  /**
   * A live agent takes `agent.models` and `agent.configure`, also where its record has no `model`, as
   * the hub can't say yet which it uses. A change holds from the agent's next turn on. Absent: only
   * one with a `model` takes them, a new model holds from its next step, and a new effort from its next turn.
   */
  modelNextTurn?: true;
  /**
   * A start that names no model has the one of the harness's own settings, and the list has no
   * entry for that.
   */
  asSet?: true;
  /** A message sent while a turn runs goes in between two of its steps. Otherwise it waits until the turn has ended. */
  midTurn?: true;
  /** What an agent takes as commands before `agent.commands` has any of it. Absent: nothing is one. */
  commands?: string[];
  /** Of `commands`, those that take no words, and those that have a turn of their own, as in AgentCommand. */
  bare?: string[];
  alone?: string[];
  /** Commands that only the harness's own terminal has: no agent takes them. `commands` and what the agent lists go before. */
  terminalOnly?: string[];
  /** The program and its arguments that go on with an agent's `sessionId` in a terminal, before the session's ID. */
  terminal?: string[];
  /** An agent can run programs from the folder without asking. New agent says so for Host. */
  folderPrograms?: true;
  /** A conversation of the host's that noclip didn't start can go on here, where its row says so. */
  continues?: true;
}
/**
 * A box agent's identity: the box's ID and the agent's ID within it, for the
 * life of the box. Its Agent record has `m` = `box:<box>` and `term` = `agent`,
 * an address no terminal can have. (The preview's older fixtures still put
 * box agents on the machine `local`, and behave as terminals there.)
 */
export type BoxRef = { box: string; agent: string };
export type BoxMachine = `box:${string}`;
/**
 * After the first trial: the bytes of one output stream that a discard gives up,
 * as decimal offsets. `to` is null when the end is unknown.
 */
export type LostSpan = { from: string; to: string | null; damaged: boolean };
/** A question a box agent's harness has open. A `box.send` of kind "ask" aimed at `id` answers it. */
export interface BoxQuestion {
  /** Minted by the hub. */
  id: string;
  /**
   * `ask` can be answered and a `plan` approved. What has no `kind` can't: something else that
   * waits for the user, or any question of a hub that takes no answers.
   */
  kind?: "ask" | "plan";
  /** When it was asked; 0 if the hub doesn't know. */
  since: number;
  /**
   * The harness's words, cut to fit. Display only. An answer names an option by its place, which
   * stays. A plan is one part; its `question` is empty if the harness didn't send the text.
   */
  parts: Question[];
  /** Something was cut, if only a description. `ask.fetch` has the whole. */
  clipped?: true;
  /** How many more questions it asks than `parts` has: those left out to fit. */
  moreParts?: number;
}
/**
 * One part of a box prompt, in order. In the first trial a box takes `text`
 * alone, the team's proposal and not the owner's decision; a send with
 * `blocks` is refused `not_supported`.
 */
export type PromptBlock = { blob: string };
/** A path in a text that opens as a file (api.md §2.9, "Files a host agent names"). `target` is what
 * the text has, a Markdown link's destination or a code span's content; `path` is absolute. */
export interface TextLink extends FilePosition {
  target: string;
  path: string;
  /** Of a picture: the size of the file as it is now. */
  width?: number;
  height?: number;
  /** Of a picture: what the agent's last Read of it in the turn saw, before this text. */
  seen?: ImageStub & { url: string };
}
/** A picture or file of a message. `media` is what the hub found in it. No `url`: the hub no
 * longer has it, or can't serve it. */
export interface SentFile {
  blob: string;
  name: string;
  media: string;
  bytes: number;
  width?: number;
  height?: number;
  url?: string;
}
/** A comment on lines of a host file, as `box.send` takes it and a user's message has it
 * (api.md, "Comments on lines"). */
export interface LineComment {
  path: string;
  line: number;
  endLine?: number;
  /** What the user saw there: the first lines of the range, long ones cut. */
  lines: string[];
  /** How many lines of the range `lines` leaves out. */
  more?: number;
  seenAt: number;
  text: string;
  /** The words commented on, where not the whole lines. Offer it only with `CommentLimits.selection`. */
  selection?: CommentSelection;
  /** A comment on a presented change, not on a file: `path` is the diff's. Only where
   * `welcome.boxes.changes` is true. */
  change?: CommentOnChange;
}
export interface CommentOnChange {
  id: string;
  revision: number;
  /** One of " ", "+" and "-" for each of `lines`, which are without it. */
  marks: string;
  /** `line` counts in the old file: it's a removed line. */
  old?: true;
  /** The same of `endLine`, which is then given even if it isn't past `line`. */
  endOld?: true;
}
export interface ChangeRevision {
  revision: number;
  title: string;
  /** Unix ms. */
  at: number;
  files: number;
  added: number;
  removed: number;
  /** The box's agent that presented it. */
  agent?: string;
}
/** A tool result's card. Of a deleted change only its ID and revision are left. */
export type PresentedChange =
  | (ChangeRevision & { change: string; deleted?: never })
  | { change: string; revision: number; deleted: true };
/** A row of `folder.listed`: a folder, or with `to` a link to one, which leads there. With
 * `files` asked, also a `file`, or with `to` a link to one, or a link that leads nowhere, which is
 * `dead`. A file has `size` in bytes and `modified` in Unix milliseconds (both of the file that a
 * link leads to), unless the filesystem didn't answer in time. A page can have no rows and still
 * a `next`. */
export interface FolderRow {
  name: string;
  to?: string;
  file?: true;
  size?: number;
  modified?: number;
  dead?: true;
}
/** A change as `change.list` has it. */
export interface ChangeSummary {
  change: string;
  /** Of all its revisions' diffs, as they were presented. */
  bytes: number;
  /** The newest first. */
  revisions: ChangeRevision[];
}
/** What `change.content`'s `content` serves: a revision, which never changes. */
export interface ChangeContent {
  title: string;
  at: number;
  files: FileDiff[];
  /** The box's agent that presented it. */
  agent?: string;
}
/** What `change.content`'s `comments` serves: the sent comments on a change, the oldest first. */
export interface SentChangeComment {
  at: number;
  agent: string;
  comment: LineComment;
}
/** Selected text in a comment's lines. `from` is the first character's place in the first line,
 * counted from 0 in code points, `to` the place after the last one in the last line. */
export interface CommentSelection {
  from: number;
  to: number;
  /** At most 500 code points; a longer one is cut in the middle. */
  text: string;
  /** Which of the `of` places in the quoted lines that have `text`, where more than one does. */
  nth?: number;
  of?: number;
  /** Markdown: `text` is what one reads, without the markup, and `from`, `to`, `nth` and `of`
   * count in that. */
  shown?: boolean;
  /** Only with `shown`: where the selection is in the file's markup, as far as that's certain. */
  source?: SourcePlaces;
}
/** Places in a comment's source lines, each `[line, character]`: the line counted from 0 at the
 * comment's `line`, the character from 0 in code points. `from` is the first character's place,
 * `to` the place after the last one's, its character at least 1 (never the next line's start);
 * without `to` only the first is certain. */
export interface SourcePlaces { from: [number, number]; to?: [number, number] }
/** What a message can take of comments. `bytes` counts its text and every comment's path, lines
 * text and selected text. `selection` says that the hub takes selected text. */
export interface CommentLimits { bytes: number; count: number; selection?: boolean }
/** The hub's process for a box agent's session. */
export interface Driver {
  cutOff?: string;
  badLine?: { kind: string; prefix: string; bytes: number; more?: boolean };
  checkingResume?: boolean;
  missingRecord?: boolean;
  closedQuestions?: BoxQuestion[];
  /**
   * starting: reserved, with no process yet. initializing: a process the hub
   * holds prompts for until the harness is ready. failed: the latest attempt
   * never became ready. unconfirmed: the hub can't tell what the process did.
   */
  state: "starting" | "initializing" | "live" | "stopping" | "stopped" | "failed" | "unconfirmed";
  /** The latest start attempt, opaque. agent.resume echoes it. */
  run: string;
  /** When the hub accepted the start or Resume that made `run`, in ms. Left out where it doesn't know. */
  startedAt?: number;
  /** While initializing or live, `stalled`, `session_moved` and `output_unusable` mean the hub writes nothing more. */
  reason?: "start_failed" | "init_failed" | "start_unconfirmed" | "stalled" | "session_moved"
    | "output_unusable" | "exit_unknown"
    /** Stopped, and part of its output may never have been read. `session_moved` wins over it. */
    | "output_lost";
  /**
   * A failed start's own words: the harness's last lines, plain text, at most
   * 512 B. The harness wrote them, so they're shown as text and decide nothing.
   */
  error?: string;
  /** Those words, where the hub knows the reason and `error` is its own sentence. */
  original?: string;
  /** The hub offers agent.resume: the driver has ended and an attempt of it was once ready. */
  resume?: true;
  /**
   * The user's Stop, of the agent or of its box, ended this run: show that, not a crash, even where `outcome` is
   * "unknown". While a Resume is under way, or after one failed, it is about the run that `outcome` is about, and it
   * goes when `outcome` does. Absent where the hub can't be sure.
   */
  userStopped?: true;
  /**
   * Output the hub can't read. Discarding it is after the first trial: then
   * agent.discard approves exactly these spans, named by id.
   */
  loss?: { id: string; stdout: LostSpan; stderr: LostSpan };
}
/** A model that an agent's harness offers, in its words. */
export interface ModelChoice {
  /** What to ask for it with; "default" is the harness's own choice. */
  value: string;
  name: string;
  description?: string;
  /** Its levels of effort, the lowest first. Absent for a model without any. */
  efforts?: string[];
  /** The level that a start goes with where it names this model and none. Absent: the harness settles that. */
  defaultEffort?: string;
}
/** A command that an agent's harness takes, in its words: a message that begins "/name" runs it. */
export interface AgentCommand {
  name: string;
  /** What can follow the name, as "[interval] [prompt]". */
  hint?: string;
  /** One line, of at most 200 bytes. */
  description?: string;
  /** Other names for the same. */
  aliases?: string[];
  /** Not one of the harness's: the user's, the project's, a plugin's or an MCP server's. One
   * named "clear" stands in the place of the harness's. */
  own?: true;
  /** The draft's files and comments go with it, though it isn't `own`. */
  files?: true;
  /** It takes no words: with some, the hub refuses the message (`takes_no_words`). */
  bare?: true;
  /** It has a turn of its own, after the open one, which takes no message. */
  alone?: true;
  /** A skill that the agent had and hasn't any more. The hub refuses a message that begins with it (`skill_gone`). */
  gone?: true;
}
/** One subagent or command that runs in the background. */
export interface BackgroundTask {
  id: string;
  kind: "agent" | "command";
  /** A subagent's, as "Explore". */
  type?: string;
  /** The model's words, or a command that was given none. It may have line breaks. */
  description?: string;
  /** By the clock of Claude Code's machine, where it says. */
  startedAt?: number;
  /** The tool use that started it, of a subagent the turn waits for: its step has no result yet. */
  call?: string;
}
/** A command that an ended run started and that still runs; `since` is when it started. */
export type LeftCommand = { run: string; pid: number; start: number; since: number; command: string; folder?: string };
export interface Agent extends ChatAgent {
  /** The user took it off the list: History has it, and its page is as it was. Only an ended
   * box or host agent has this. */
  removed?: true;
  /** Absent where the hub can't tell; an empty list says that all that was listed has ended. */
  left?: { commands: LeftCommand[]; more?: number };
  harnessName?: string;
  capabilities?: {
    hold: boolean;
    typedAnswers: boolean;
    holdShowsDialog: boolean;
  };
  approvals?: {
    hold: boolean;
    defaultHold?: boolean;
    overridden?: boolean;
    processUnavailable?: boolean;
  };
  managed?: { by?: AgentRef; away?: boolean };
  /** The box holding this agent; absent outside boxes. */
  box?: BoxRef;
  /**
   * A box agent's session, once something was said in it: before that there may be nothing to
   * resume. A host agent's is what its harness's `terminal` needs, in `cwd`. Two writers lose
   * messages, so the app offers the command only once `driver` says the agent has ended.
   */
  sessionId?: string;
  /** The same, of a Claude Code agent alone: an earlier app gives `claude --resume` for each that has it. */
  session?: string;
  /** The agent in the same box that started this one. */
  startedBy?: string;
  /**
   * Box agents, only where `name` was given since the start: who gave it, and `was`, the
   * name without it, which may be "": then it's called by its folder.
   */
  renamed?: { by: "user" | "agent"; was: string };
  /** Box agents: the harness is in plan mode, where it changes nothing. Absent in any other mode. */
  mode?: "plan";
  /**
   * The name of the model that a box agent uses now, never "Default", and its effort,
   * where the model has levels. In the harness's words. Absent while the agent isn't
   * `live`, and where the harness doesn't say it: then it takes no `agent.models` either, unless
   * the harness has `modelNextTurn`.
   */
  model?: string;
  effort?: string;
  /** What the user picked for the agent's next turn, where the harness has `modelNextTurn`. Absent: nothing waits. */
  nextModel?: { model: string; effort?: string };
  /**
   * Work that still runs after or beside the main turn, counted: subagents and
   * the like, also those the turn waits for, and commands. The agent takes a
   * message at once, so its status stays `idle`; it has finished when its turn
   * has ended and no `agents` run. A command may never end, so it doesn't hold
   * that back, and stays shown. A zero is left out, and the field when both are.
   * `tasks` is each of them in the order they came; where they don't all fit,
   * the rest are only counted. An old hub sends none. `unlisted`: the turn waits for a
   * subagent, too, that is neither listed nor counted, as there was no room.
   */
  background?: { agents?: number; commands?: number; tasks?: BackgroundTask[]; unlisted?: true };
  /** How full the agent's own context is, in tokens: `used` of `limit`, which is where its harness
   * compacts by itself if it says so, and else the window. `used` can be a little above it. Only
   * where the harness reports both; absent once that no longer holds, as after a compaction, a
   * /clear, another model or a new run, until reported again. A stopped agent keeps its last. */
  context?: { used: number; limit: number };
  /**
   * Another program has a live host agent's session, or had it.
   * `open`: the program has the session now. `written`: it's gone, and only it wrote.
   * The agent doesn't know what was said there; after a Stop, Resume takes it in. In
   * both the hub writes the agent no message: each stays `queued`. Answers, Interrupt
   * and Stop go through.
   * `both`: it's gone, and the agent went on by itself meanwhile. It doesn't know what
   * was said there, and no Resume brings that back. Messages go through. It stays also
   * while the agent is stopped, over a Resume and a hub restart, until the user
   * dismisses it (`elsewhere.dismiss`), or another program has the session.
   */
  elsewhere?: {
    state: "open" | "written" | "both";
    /** While `open`: the agent works now, or went on since the program came, so what is said there won't reach it. */
    both?: true;
    /** With `both`: names what was said, for `elsewhere.fetch` and `elsewhere.dismiss`. */
    said?: string;
    /** It is or was in a terminal; else some other run of Claude Code, such as `claude -p --resume`. */
    terminal?: true;
    /** When the hub saw it come, or once it's gone, go. Left out if the hub started later. */
    since?: number;
    /** While `open`: its process, to find a forgotten one by. */
    pid?: number;
  };
  /** Box agents only; absent in the preview's older fixtures. */
  driver?: Driver;
  /** Latest and first consecutive login rejections, in hub milliseconds. Absent on Host. */
  loginRejectedAt?: number;
  loginRejectedSince?: number;
  /** A box agent's open turn: the hub's own handle, new for every turn. Interrupt names it. */
  turn?: string;
  /** The open turn takes no message, as while Codex compacts: each waits for its end. */
  turnAlone?: true;
  /** A box agent's open questions, oldest first. Box agents never carry `ask`. */
  questions?: BoxQuestion[];
  /** How many more are open than `questions` shows. */
  moreQuestions?: number;
  /** The agent's current turn has no result because its driver ended. */
  outcome?: "unknown";
  /** A box or host agent's last work was cut off, its run having ended with a turn open: by the
   * user's Stop, by an automatic stop of noclip's, or by itself. It stays over stops and resumes,
   * also while the next turn is open, until a turn ends (api.md §2.9, "Cut-off work"). */
  interrupted?: "user" | "noclip" | "itself";
  m: string;
  term: string;
  kind: AgentKind;
  agyMode?: "plain" | "sandbox";
  name: string;
  label?: string;
  title?: string;
  cwd?: string;
  status: Status;
  /** A box agent's `since` and `asOf` are left out while the hub doesn't know them. */
  since?: number;
  turnStartedAt?: number;
  settledAt?: number;
  completionSeq: number;
  line2?: { text: string; src: "dialog" | "step" | "reply" | "chat" };
  transcript?: boolean;
  conv?: {
    key: string;
    liveness?: Liveness["state"];
  };
  ask?: Ask;
  answered?: {
    dialog: string;
    by: string;
    label: string;
    typed?: boolean;
    elsewhere?: boolean;
    at: number;
  };
  queued: number;
  stale: boolean;
  asOf?: number;
}
export interface Presence {
  m?: string;
  term?: string;
  view?: "transcript" | "screen";
  visible: boolean;
  active: boolean;
}
export interface Stream {
  key: string;
  gen: string;
  pv: string;
}
export interface Liveness {
  state: "live" | "pending" | "exited" | "missing" | "stale" | "none";
  reason?: string;
}
export interface AgentInfo {
  agentId: string;
  type?: string;
  desc?: string;
}
/** What a subagent was started as; `nested`, by another subagent. */
export interface SubagentInfo {
  type?: string;
  desc?: string;
  nested?: true;
}
export interface Budget {
  bytes: number;
  turns: number;
}
export interface Page {
  m: string;
  key: string;
  stream: Stream;
  liveness: Liveness;
  events: TranscriptEvent[];
  peerChat?: PeerChat | undefined;
  peerChatMissing?: string[] | undefined;
  agents?: Record<string, AgentInfo>;
  /** On a page of the end of a subagent's own conversation, or with what is new in it. */
  subagent?: SubagentInfo | undefined;
  previousPrompt?: EventID | undefined;
  start: Pos;
  startTime?: number | undefined;
  cursor: Cursor;
  fromStart: boolean;
  more: boolean;
  /** From boxes "opened" or "replaced": both replace the page. With `joins`, what the app has
   * before this page's `start` stays. */
  reset?: { reason: string; joins?: true };
  /** On a whole page of a conversation that a box's or host's agent began with a /clear. */
  cleared?: Cleared | undefined;
}
/** When, in ms, and the key of the conversation before it, on `local`, if the hub can show that. */
export type Cleared = { at: number; before?: string };
export type Style = { fg?: number | string; bg?: number | string } & Partial<
  Record<"b" | "d" | "i" | "u" | "r" | "s", 1>
>;
export type Run = [text: string, style: number, cells?: number];
export interface Frame {
  m: string;
  term: string;
  rev: number;
  hash: string;
  stable: string;
  dialogExact: string;
  scrolled: boolean;
  asOf: number;
  styles: Style[];
  lines: Run[][];
}
export type ScreenDiff = Omit<Frame, "lines"> & {
  base: number;
  set: [number, Run[]][];
};
export type Key =
  | "Up"
  | "Down"
  | "Left"
  | "Right"
  | "Tab"
  | "shift+tab"
  | "Enter"
  | "Escape"
  | "Backspace"
  | "ctrl+c"
  | "1"
  | "2"
  | "3"
  | "4"
  | "5"
  | "6"
  | "7"
  | "8"
  | "9";
export type SendInput =
  | {
      kind: "text";
      aim: {
        conv: string;
        lastPrompt: EventID | null;
        dialog: string | null;
        confirmMoved?: true;
      };
      payload: { text: string };
    }
  | {
      kind: "ask";
      aim: { dialog: string; hash?: string; inputSha?: string };
      payload: { option: string; text?: string; reason?: string; answers?: never } |
        { answers: AskAnswer[]; option?: never; text?: never; reason?: never };
    }
  | {
      kind: "keys";
      aim: { dialog: string; exact: string } | { stable: string };
      payload: { keys: Key[]; count: number };
    }
  | {
      kind: "raw";
      aim: { stable: string };
      payload: { text: string; submit: boolean };
    }
  | {
      kind: "interrupt";
      /** `turn` is required for a box agent, which ignores `key`. */
      aim: { conv?: string };
      payload: { key: "Escape" | "ctrl+c" };
    };
export type Send = {
  t: "send";
  id: string;
  rid: string;
  m: string;
  term: string;
  clientAt: number;
  heldMs: number;
  resendOf?: string;
} & SendInput;
export type Outcome =
  | "delivered"
  | "refused"
  | "unconfirmed"
  | "mismatch"
  | "cancelled"
  | "expired"
  | "unknown"
  | "failed";
export type Reason =
  | "dialog_open"
  | "conversation_moved"
  | "session_changed"
  | "agent_gone"
  | "dialog_changed"
  | "dialog_gone"
  | "screen_changed"
  | "input_busy"
  | "status_unknown"
  | "agent_starting"
  | "agent_suspended"
  | "no_session"
  | "machine_unreachable"
  | "queue_full"
  | "too_large"
  /** The hub no longer has one of the message's files, or it is another device's. */
  | "file_gone" | "old_box" | "no_room" | "copy_failed" | "copy_timeout"
  | "answer_field_busy"
  | "answer_not_focused"
  | "answer_not_cleared"
  | "answer_not_echoed"
  | "answer_not_settled"
  | "answer_not_visible"
  | "not_supported"
  | "held_too_long"
  | "queued_too_long"
  | "not_echoed"
  | "not_submitted"
  | "coordinator_lost"
  | "hub_restart"
  | "timeout"
  | "herdr_error"
  | "lock_timeout"
  | "timeout_before_typing"
  | "verification_pending"
  | "verification_required"
  | "box_unavailable"
  /** A box send's run was replaced; or, after its write was committed, the box says nothing was written. */
  | "run_changed" | "not_written"
  /** A box agent's command: words follow it, and it takes none; or it's a skill that has gone. */
  | "takes_no_words" | "skill_gone"
  /** A box agent's harness refused the model that the user picked for the message. */
  | "model_gone"
  | "turn_changed"
  /** An answer to a box agent: the question was withdrawn or its turn is over; or another answer was first. */
  | "question_gone" | "question_answered";
export type Verification = "pending" | "not_found" | "exhausted" | "failed";
export interface SendDetail {
  verification?: Verification;
  prompts?: number;
  from?: string[];
  latest?: EventID;
  dialog?: string;
  key?: string;
  by?: string;
  at?: number;
  rev?: number;
  hash?: string;
  stable?: string;
  dialogExact?: string;
  next?: string;
  since?: number;
}
/** What a box's harness said about a send, apart from its outcome (api.md §2.9). */
export type BoxReceipt =
  | "acknowledged" | "started" | "still_queued" | "refused" | "cancelled" | "discarded" | "conflict";
/**
 * A box message's state: its own stream and cursor, apart from send.state.
 * `version` is from 1 to Number.MAX_SAFE_INTEGER, no two of a device's messages
 * share one, and it is 0 with `none`.
 */
export type BoxSendState = {
  t: "box.send.state";
  re?: string;
  rid: string;
  kind?: "text" | "interrupt" | "ask";
  version: number;
  at: number;
  /** With `question_answered`, the name of the device that was first. Only in the reply to the post. */
  by?: string;
  /** The run that holds a message which asked for a resume. Only in the reply to the post. */
  run?: string;
  /** The `uid` of the conversation's event for this message, in every state of it. */
  promptUid?: string;
  receipt?: BoxReceipt[];
  /** The `promptUid`s of the messages whose turn an Interrupt ended in place of the one it names, the last 4. */
  hit?: string[];
} & (
  | { state: "queued" | "sending"; queuePos?: number }
  | { state: "done"; outcome: Outcome; reason?: Reason }
  | { state: "none" }
);
export type SendState = {
  t: "send.state";
  re?: string;
  rid: string;
  m?: string;
  term?: string;
  kind?: SendInput["kind"];
  /** An integer from 0 to Number.MAX_SAFE_INTEGER, as is `since`. */
  version: number;
  at: number;
  detail?: SendDetail;
  promptId?: EventID;
  verification?: Verification;
} & (
  | { state: "accepted" | "queued" | "sending"; queuePos?: number }
  | { state: "done"; outcome: Outcome; reason?: Reason }
  | { state: "none" }
);
export interface Rules {
  needsYou: boolean;
  finished: boolean;
  chat?: boolean;
  errors: boolean;
  unreachable: boolean;
  showText: boolean;
  snoozeUntil?: number | null;
}

export interface ApprovalDefault {
  kind: string;
  name: string;
  hold: boolean;
  holdShowsDialog: boolean;
}
export interface HistoryRow {
  m: string;
  key: string;
  kind: AgentKind;
  term: string;
  title?: string;
  label?: string;
  cwd?: string;
  firstSeenAt: number;
  lastSeenAt: number;
  endedAt?: number | null;
  live: boolean;
  /** conv.open of m and key would give the conversation now. */
  open: boolean;
  /**
   * Whether this conversation can go on as an agent, by agent.start with
   * `session: key`: in `box`, or not while host agents are off. Absent where it
   * can't be.
   */
  continue?: { box: string } | { why: "host_off" };
}
export interface Device {
  id: string;
  name: string;
  createdAt: number;
  lastSeenAt: number;
  current: boolean;
}
export type ErrorCode =
  | "bad_request"
  | "rid_conflict"
  | "too_late"
  | "not_found"
  | "too_large"
  | "internal"
  | "machine_unreachable"
  | "coordinator"
  | "rate_limited"
  | "verification_pending"
  | "verification_required"
  | "approvals_unavailable"
  | "approval_process_unavailable"
  | "manager_required"
  | "other_machine"
  | "self"
  | "unknown_manager"
  | "cycle"
  | "chat_unavailable" | "chat_off" | "agent_gone" | "codex_daemon" | "queue_full"
  | "bad_body" | "bad_type" | "bad_attachment" | "storage_full" | "too_many_files" | "cid_conflict"
  | "box_unavailable" | "box_failed" | "outcome_unknown" | "agent_state" | "loss_changed"
  | "not_supported" | "harness_refused" | "agent_starting" | "busy" | "session_held" | "scan_incomplete" | "scan_failed" | "record_missing"
  /** The agent was saved in a mode that this version of the hub doesn't know. */
  | "mode_unknown"
  /** The hub no longer has one of an agent.start's files, or it is another device's. */
  | "file_gone" | "old_box" | "no_room" | "copy_failed" | "copy_timeout"
  /** The session is an agent's already; `detail.box` and `detail.agent` name it. */
  | "session_taken";
export interface Meta {
  hubId: string;
  version: string | number;
  shell: string;
  vapidKey: string;
}
export interface PairRequest {
  code: string;
  name: string;
  publicKey: string;
}
export interface PairReply {
  deviceId: string;
  hubId: string;
  vapidKey: string;
}
export type PairError = {
  code:
    | "bad_code"
    | "expired"
    | "wrong_code"
    | "exhausted"
    | "bad_request"
    | "rate_limited"
    | "internal";
};
export type ClientMessage =
  | { t: "ask.fetch" | "ask.release"; id: string; dialog: string }
  /** The whole of a box agent's question: `dialog` is its `id`. The `ask.detail` has an empty `input` and `inputSha`. */
  | { t: "ask.fetch"; id: string; box: string; agent: string; dialog: string }
  /**
   * What was said in another program and the agent doesn't know, while `elsewhere` is
   * `both`; `said` is its own. Fetch gets `elsewhere.words`, dismiss `ok`, also a second
   * time. `not_found` if `said` isn't the current one, `internal` if the words can't be read.
   */
  | { t: "elsewhere.fetch" | "elsewhere.dismiss"; id: string; box: string; agent: string; said: string }
  /** Presented changes: api.md §2.9. */
  | { t: "change.list"; id: string; box: string; agent: string }
  | { t: "change.open"; id: string; box: string; change: string; revision: number }
  | { t: "change.delete"; id: string; box: string; change: string }
  /**
   * The folders in a folder, only where `welcome.boxes.folders` is true, and of the host alone:
   * `box` is the host's. `folder` is as a start takes it: "" is home, else relative to home or
   * absolute. `hidden` also lists those whose names start with ".". `after` is the `next` of the
   * rows the app has. With `files`, only where `welcome.boxes.browse` is true, files are listed too,
   * after the folders.
   */
  | { t: "folder.list"; id: string; box: string; folder: string; hidden?: boolean; after?: string; files?: boolean }
  /** One new folder named `name` in `folder`. It replaces nothing. */
  | { t: "folder.create"; id: string; box: string; folder: string; name: string }
  | { t: "approvals.set"; id: string; m: string; term: string; hold: boolean | null }
  | { t: "approvals.default.set"; id: string; kind: string; hold: boolean }
  | ChatRequest
  | ({ t: "agent.manage"; id: string } & AgentRef &
      ({ managed: true; by: AgentRef } | { managed: false; by?: never }))
  /** Box messages: api.md §2.9. `key` is saved by the app before it sends. */
  | {
      t: "box.create";
      id: string;
      key: string;
      label: string;
      harnesses: string[];
      bindMounts?: { path: string; write?: true }[];
    }
  /**
   * Gives a box a folder from its next start, or sets `write` of one it has. Without `box` it only
   * checks the folder. The answer is `ok` with `path`, links followed, and `keys`.
   */
  | { t: "box.bindMounts.add"; id: string; box?: string; path: string; write?: true }
  /** Also `ok` for a folder that isn't there. */
  | { t: "box.bindMounts.remove"; id: string; box: string; path: string }
  | { t: "box.start" | "box.stop"; id: string; box: string }
  /** Copies the logins of these harnesses from Host into a running box, replacing its. */
  | { t: "box.copyLogin"; id: string; box: string; harnesses: string[] }
  | {
      t: "agent.start";
      id: string;
      key: string;
      box: string;
      harness: string;
      /** A folder the box can use, as the box sees it. A relative path starts at its home. */
      folder?: string;
      /**
       * A HistoryRow's `key`, to go on with that conversation instead of
       * beginning one. The hub finds its folder: with `folder` or `message` it
       * is bad_request.
       */
      session?: string;
      /** After scan_incomplete, as with agent.resume. */
      acceptIncompleteScan?: boolean;
      mode?: string;
      /**
       * The `value` of one of `Box.modelsOf`, and one of its efforts, or, without a model, one
       * of the "default" one's. What is left out is as the user's own settings have it, which
       * "default" may not be: that's the harness's choice.
       */
      model?: string;
      effort?: string;
      /** What the list calls the agent: the app sends the first words of the message. */
      name?: string;
      /**
       * The agent's first message, saved in the same step as the start and then
       * sent as a box.send is. With the same key, another text or other blocks are
       * rid_conflict. A host's takes `blocks` where `welcome.boxes.attach` is there, and
       * with them its text may be empty.
       */
      message?: { rid: string; text: string; blocks?: { blob: string }[] };
    }
  | BoxSend
  | { t: "agent.stop"; id: string; key: string; box: BoxRef; run: string }
  | { t: "agent.endLeft"; id: string; box: BoxRef; commands: Pick<LeftCommand, "run" | "pid" | "start">[] }
  /** A hub requires `key` and `run`; they are optional until the app sends them. */
  | {
      t: "agent.resume";
      id: string;
      box: BoxRef;
      key?: string;
      run?: string;
      acceptIncompleteScan?: boolean;
    }
  /** What a live agent's harness offers and uses, asked of it now: `ok` with `models`. */
  | { t: "agent.models"; id: string; box: BoxRef }
  /**
   * What an agent's harness said last that it takes as commands: `ok` with `commands`, empty until
   * it has said any. The hub answers from its records, so ask each time the list is to be shown.
   */
  | { t: "agent.commands"; id: string; box: BoxRef }
  /**
   * Has the agent use a model from the list, one of its efforts, or both, also while it works, and
   * keeps the choice for its next run. The `ok` says what it uses then, as `value` and `effort`, or
   * with `modelNextTurn` what its next turn will. To pick what's in use takes back a pick that waits.
   * Refused `harness_refused`, the harness's own sentence is in `msg`.
   */
  | { t: "agent.configure"; id: string; key: string; box: BoxRef; run: string; model?: string; effort?: string }
  /**
   * Names the agent for the user, running or stopped; "" takes the given name away. It has no
   * `key`, as saying a name again changes nothing. Refused `not_found`, `bad_request` for what
   * can't be a name (as `agent.start`'s), `box_unavailable`.
   */
  | { t: "agent.rename"; id: string; box: BoxRef; name: string }
  /** Takes an ended agent off the list, or puts it back. `run` is its `driver.run`. */
  | { t: "agent.remove"; id: string; box: BoxRef; run: string; removed: boolean }
  /** After the first trial. */
  | { t: "agent.discard"; id: string; box: BoxRef; loss: string }
  | { t: "box.delete"; id: string; box: string; leave?: boolean }
  | { t: "auth"; proto: 3; device: string; sig: string; shell: string }
  | {
      t: "resume";
      id: string;
      agents?: { epoch: string; v: number };
      sends?: { since: number };
      /** The highest box.send.state version the app has stored from a push. */
      boxSends?: { since: number };
      chat?: { since: number };
      presence?: Presence;
    }
  | { t: "ping"; id: string }
  | ({ t: "presence" } & Presence)
  | ({
      t: "conv.open";
      id: string;
      m: string;
      cursor?: Cursor;
      budget?: Budget;
    } & (
      | { key: string; parent?: never }
      | { key?: never; parent: { key: string; toolUseId: string } }
    ))
  | { t: "conv.more"; id: string; m: string; key: string; cursor: Cursor }
  | {
      t: "conv.before";
      id: string;
      m: string;
      key: string;
      before: Pos;
      budget?: Budget;
    }
  | {
      t: "conv.fetch";
      id: string;
      m: string;
      key: string;
      handle: string;
      offset?: number;
      limit?: number;
    }
  | { t: "conv.close"; m: string; key: string }
  | {
      t: "history.query";
      /** Only rows that can be opened. */
      open?: boolean;
      id: string;
      q?: string;
      m?: string;
      live?: boolean;
      kind?: AgentKind;
      before?: string;
      limit?: number;
    }
  | { t: "history.summaries"; id: string; items: { m: string; key: string }[] }
  | {
      t: "screen.view";
      m: string;
      term: string;
      on: boolean;
      rate: "normal" | "slow";
    }
  | { t: "screen.refresh"; id: string; m: string; term: string }
  | Send
  | { t: "send.verify"; id: string; rid: string }
  | { t: "send.cancel"; id: string; rid: string }
  | { t: "send.query"; id: string; rids: string[] }
  | { t: "rules.get"; id: string }
  | { t: "rules.set"; id: string; rules: Partial<Rules> }
  | {
      t: "push.subscribe";
      id: string;
      endpoint: string;
      keys: { p256dh: string; auth: string };
      replaces?: string;
    }
  | { t: "push.unsubscribe"; id: string; endpoint: string }
  | { t: "push.test"; id: string }
  | { t: "devices.list"; id: string }
  | { t: "devices.revoke"; id: string; device: string };
/**
 * A prompt or Interrupt for a box agent. It has no `m` or `term`, so nothing
 * that handles terminals can take it. Its state comes back as box.send.state;
 * send.query and send.cancel take its `rid`.
 */
export type BoxSend = {
  t: "box.send";
  id: string;
  /** `b` and 64 lowercase hex digits (boxRid), made at the tap. A retry posts the same message, heldMs apart. */
  rid: string;
  box: string;
  agent: string;
  clientAt: number;
  heldMs: number;
} & (
  /** `run` is the agent's driver.run as the app saw it at the tap. */
  | {
      kind: "text";
      aim: { run: string };
      payload: { text: string; blocks?: PromptBlock[]; comments?: LineComment[] };
      /** `run` is an ended one the user saw: resume the agent from it and hold this for the new run.
       * Only where the welcome says `sendResumes`. */
      resume?: true;
      /** As `agent.resume` takes it, with `resume`. */
      acceptIncompleteScan?: true;
    }
  | { kind: "interrupt"; aim: { run: string; turn: string }; payload: { key: "Escape" } }
  /**
   * An answer to each part of the question, or one text in place of them all. A plan takes
   * `approve`, or a text that says what to change: that never approves it.
   */
  | {
      kind: "ask";
      aim: { run: string; question: string };
      payload:
        | { answers: AskAnswer[]; text?: never; approve?: never }
        | { text: string; answers?: never; approve?: never }
        | { approve: true; answers?: never; text?: never };
    }
);
export type HubMessage =
  /** `more`: how many older changes didn't fit. `used` and `limit`: the bytes of every change
   * the hub keeps, and of the most it keeps. */
  | { t: "change.listed"; re: string; changes: ChangeSummary[]; more?: number; used: number; limit: number }
  /** Another connection deleted the change. */
  | { t: "change.deleted"; box: string; change: string }
  /**
   * `folder` is the real one, the home as `~`; `from` is what was asked for, if a link led
   * elsewhere. `rows` are folders and links to folders, sorted, 200 at a time: `next` is there if
   * more follow. `total` counts all the rows there are to show and `hidden` those held back. `left`
   * counts folders whose names a start can't take. With `cut` the hub stopped at its safety limit,
   * and there is no `total`. `path`, with `files`, is the real folder as an absolute path, which
   * `file.open` takes with a row's `name` after it.
   */
  | {
      t: "folder.listed"; re: string; folder: string; from?: string; rows: FolderRow[];
      total?: number; hidden: number; left: number; next?: string; cut?: true; path?: string;
    }
  | { t: "folder.created"; re: string; folder: string }
  /** Both are addresses to GET: `content` serves a ChangeContent, `comments` SentChangeComment[]. */
  /** `latest` is the change's newest revision: they are numbered 1 to it. */
  | { t: "change.content"; re: string; latest: number; content: string; comments: string }
  | AskDetail
  | ElsewhereWords
  | ChatReply
  | { t: "hello"; proto: 3; hubId: string; nonce: string; now: number }
  | {
      t: "welcome";
      device: { id: string; name: string };
      epoch: string;
      now: number;
      vapidKey: string;
      limits: { textBytes: number; queuePerAgent: number; attach?: AttachLimits };
      settings: {
        delays: { needsYouS: number };
      };
      /** Absent when this hub can't run boxes: offer nothing about them. */
      boxes?: {
        harnesses: BoxHarness[];
        /** The highest version of this device's box messages; 0 with none. */
        sendVersion: number;
        delete?: boolean;
        /** The hub takes box.copyLogin. */
        copyLogin?: boolean;
        /** Boxes are off on this hub, and why. Say so, not that there are none. */
        off?: string;
        /** The file view can read files inside a running box. */
        filesOut?: true;
        /** Message attachment limits for Host and boxes. Absent: offer no way to add one. */
        attach?: AttachLimits;
        /** Host agents take comments on lines, and so do boxes with filesOut. Absent: offer no way to write one. */
        comments?: CommentLimits;
        /** Host agents present changes, and take comments on them. */
        changes?: boolean;
        /** Box agents do too, with the same messages and the box's own ID. */
        boxChanges?: true;
        /** The hub takes agent.remove. */
        remove?: true;
        /** A box.send may ask for its agent to be resumed. */
        sendResumes?: true;
        /** The hub lists and creates the host's folders: `folder.list`, `folder.create`. */
        folders?: boolean;
        /** The hub lists the files in them too, to browse: `folder.list` with `files`. */
        browse?: boolean;
        /** Boxes can have folders of the host bind-mounted. */
        bindMounts?: boolean;
      };
    }
  | { t: "pong"; re?: string; now: number }
  | {
      t: "err";
      re?: string;
      code: ErrorCode;
      msg: string;
      /** `file`: the home-relative login file a creation failed on, when the hub knows it. */
      detail?: {
        code?: string;
        reason?: string;
        box?: string;
        /** With session_taken. */
        agent?: string;
        file?: string;
        /** With reason "folder": what is wrong with it. */
        why?:
          | "missing" | "not_folder" | "no_access" | "box_home"
          /* Of the folder picker and of bind mounts. */
          | "noclip_home" | "busy" | "slow"
          /* Of `folder.create` alone. */
          | "exists" | "bad_name" | "full"
          /* Of a bind mount alone. */
          | "holds" | "nested" | "too_many" | "too_long";
        /**
         * With "holds": what the folder holds, or lies in, that no box can have: "noclip",
         * "box", "system" or "keys". With "nested": the folder on the list that lies in this
         * one, or holds it, the home as `~`.
         */
        what?: string;
        /** The folder as the hub resolved it, the home as `~`. */
        folder?: string;
        /** What was typed, when a link led elsewhere. */
        from?: string;
        /**
         * With box_home, the same folder as `box` sees it. Absent for a box's
         * journal folder, which no box can use.
         */
        boxFolder?: string;
      };
      retry?: boolean;
    }
  /**
   * `box`, `agent` and `noLogin` answer box.create and agent.start. `models` answers
   * agent.models, in the harness's order. With them, and to agent.configure: the `value` of the
   * one that the agent uses, if it is in the list, and the `effort`, if it has levels.
   * `commands` answers agent.commands, in the harness's order: the user's and the project's own first.
   */
  | {
      t: "ok"; re: string; box?: string; agent?: string; run?: string; noLogin?: string[];
      logins?: Record<string, LoginCopy>;
      models?: ModelChoice[]; value?: string; effort?: string; commands?: AgentCommand[];
      /** To box.bindMounts.add: the folder as the hub has it, and the login keys known in it. */
      path?: string; keys?: string[];
    }
  | {
      t: "agents.snapshot";
      epoch: string;
      v: number;
      machines: Machine[];
      /** Every box, oldest first: by creation time, then ID. */
      boxes?: Box[];
      agents: Agent[];
      approvalDefaults?: ApprovalDefault[];
      /** The list goes on in agents.page messages (api.md §2.9). */
      more?: true;
    }
  /** The rest of a snapshot, at its epoch and v. The last page has no `more`. */
  | {
      t: "agents.page";
      epoch: string;
      v: number;
      machines?: Machine[];
      boxes?: Box[];
      agents?: Agent[];
      more?: true;
    }
  | {
      t: "agents.delta";
      epoch: string;
      v: number;
      upsert: Agent[];
      remove: { m: string; term: string; at: number }[];
      machines?: Machine[];
      /** Each changed box, whole. A new box goes last. */
      boxUpsert?: Box[];
      boxRemove?: string[];
      approvalDefaults?: ApprovalDefault[];
      /** New lines of box agents that didn't otherwise change. */
      lines?: { m: string; term: string; line2: NonNullable<Agent["line2"]> | null }[];
    }
  | { t: "sends.more"; since: number }
  | SendState
  | BoxSendState
  | ({ t: "conv.page"; re?: string } & Page)
  | {
      t: "conv.events";
      m: string;
      key: string;
      stream?: Stream;
      events: TranscriptEvent[];
      peerChat?: PeerChat;
      cursor: Cursor;
      agents?: Record<string, AgentInfo>;
      subagent?: SubagentInfo;
      liveness?: Liveness;
    }
  | { t: "conv.moved"; m: string; key: string; to: string }
  | {
      t: "chat.peerRefs";
      m: string;
      key: string;
      forCursor: Cursor;
      forRequest?: string;
      msgs: string[];
    }
  | {
      t: "conv.text";
      re: string;
      m?: string;
      key?: string;
      text: string;
      offset: number;
      total: number;
      diff?: never;
    }
  | {
      t: "conv.text";
      re: string;
      m?: string;
      key?: string;
      diff: Diff;
      text?: never;
    }
  | { t: "history.page"; re: string; rows: HistoryRow[]; next?: string }
  | {
      t: "history.summaries";
      re: string;
      items: {
        m: string;
        key: string;
        firstPrompt?: string;
        prompts?: number;
        state: "ok" | "missing" | "unreachable";
      }[];
    }
  | ({ t: "screen.frame"; re?: string } & Frame)
  | ({ t: "screen.diff" } & ScreenDiff)
  | { t: "rules"; re: string; rules: Rules }
  | { t: "devices"; re: string; devices: Device[] };
export type CloseCode = 4400 | 4401 | 4403 | 4408 | 4426;
export interface Transport {
  connect(): void;
  send(message: ClientMessage): void;
  subscribe(listener: (message: HubMessage) => void): () => void;
  onConnection(listener: (online: boolean) => void): () => void;
  close(): void;
}
