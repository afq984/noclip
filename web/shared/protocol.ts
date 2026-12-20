import type { AttachLimits, ChannelCall, ChannelResult, ChatAgent, ChatReply, ChatRequest, PeerChat } from "./chat.ts";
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
}
export interface Clip {
  text: string;
  more?: More;
}
export interface ImageStub {
  media: string;
  bytes: number;
}
export interface Diff {
  files: FileDiff[];
}
export interface FileDiff {
  path: string;
  moveTo?: string;
  op: "modify" | "add" | "delete" | "move" | "write";
  added: number;
  removed: number;
  hunks?: { old: [number, number]; new: [number, number]; lines: string[] }[];
  more?: More;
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
export interface ToolCall {
  channel?: ChannelCall;
  callId: string;
  name: string;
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
    | "question"
    | "other";
  title: string;
  path?: string;
  to?: string;
  command?: Clip;
  range?: [number, number];
  query?: string;
  where?: string;
  url?: string;
  diff?: Diff;
  replaceAll?: boolean;
  agent?: { type?: string; desc?: string; prompt?: Clip };
  questions?: Question[];
  plan?: PlanItem[];
  quiet?: boolean;
}
type EventBody =
  | ({
      kind: "user";
      source: "prompt" | "command" | "system";
      images?: ImageStub[];
    } & Clip)
  | ({ kind: "text" } & Clip)
  | ({ kind: "thinking"; hidden?: boolean; ms?: number } & Clip)
  | ({ kind: "call" } & ToolCall)
  | ({
      kind: "result";
      channel?: ChannelResult;
      callId: string;
      status: "ok" | "error" | "denied" | "running";
      lines: number;
      exit?: number;
      diff?: Diff;
      created?: boolean;
      images?: ImageStub[];
      answers?: { question: string; answer: string }[];
      agentId?: string;
    } & Clip)
  | ({ kind: "task"; callId?: string; agentId?: string; status: string } & Clip)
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
        | "channel"
        | "hook-prompt";
      target?: string;
    } & Clip)
  | { kind: "boundary"; type: "compaction" | "rewound" }
  | { kind: "unknown"; type: string };
export type TranscriptEvent = { id: EventID; ts?: string } & EventBody;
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
/**
 * Draft, unstable: a box as the app shows it. Only the mock hub sends boxes
 * today; M2-2 part 13 settles the contract (docs/design/box-hub.md).
 */
export interface Box {
  /**
   * The box's permanent ID, as the launcher accepts it (lowercase letters,
   * digits and hyphens). Not a machine ID: a box runs on the hub's host.
   */
  box: string;
  label: string;
  /** The lifecycle phase the hub records for the box. */
  phase:
    | "creating"
    | "stopped"
    | "starting"
    | "running"
    | "stopping"
    | "deleting";
  /**
   * While running, why the hub can't take new work for the box: recovering
   * means it is reconnecting or catching up, and restart means the box speaks
   * an incompatible protocol, so the user has to restart it. It is kept apart
   * from phase; part 13 may add a distinct value for a stalled recovery.
   */
  router?: "recovering" | "restart";
}
/**
 * Draft, unstable: a box agent's identity, the box's permanent ID and the
 * agent's stable ID within it. Labels can change. Part 13 carries this through
 * routes, deltas, managers, sends and Resume, and scopes session keys by box
 * and harness; until then the preview also gives box agents a machine and
 * terminal, which real box agents must not share with terminal agents.
 */
export type BoxRef = { box: string; agent: string };
export interface Agent extends ChatAgent {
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
  /** Draft, unstable: the box holding this agent; absent outside boxes. */
  box?: BoxRef;
  /**
   * Draft, unstable: the agent's current turn has no result because its
   * driver ended, so the app offers Resume (agent.resume). Part 13 records
   * outcomes on turns, keeps earlier unknown turns after Resume, and projects
   * only the current unresolved one onto the agent.
   */
  outcome?: "unknown";
  m: string;
  term: string;
  kind: AgentKind;
  agyMode?: "plain" | "sandbox";
  name: string;
  label?: string;
  title?: string;
  cwd?: string;
  status: Status;
  since: number;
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
  asOf: number;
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
  previousPrompt?: EventID | undefined;
  start: Pos;
  startTime?: number | undefined;
  cursor: Cursor;
  fromStart: boolean;
  more: boolean;
  reset?: { reason: string };
}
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
  | "no_session"
  | "machine_unreachable"
  | "queue_full"
  | "too_large"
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
  | "verification_required";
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
export type SendState = {
  t: "send.state";
  re?: string;
  rid: string;
  m?: string;
  term?: string;
  kind?: SendInput["kind"];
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
  | "bad_body" | "bad_type" | "bad_attachment" | "storage_full" | "too_many_files" | "cid_conflict";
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
  | { t: "approvals.set"; id: string; m: string; term: string; hold: boolean | null }
  | { t: "approvals.default.set"; id: string; kind: string; hold: boolean }
  | ChatRequest
  | ({ t: "agent.manage"; id: string } & AgentRef &
      ({ managed: true; by: AgentRef } | { managed: false; by?: never }))
  /**
   * Draft, unstable: resume an agent's session through its harness. Part 13
   * may make this a start of the existing session with a durable request key
   * and expected target, once the old driver has ended; the mock just clears
   * the outcome.
   */
  | { t: "agent.resume"; id: string; box: BoxRef }
  | { t: "auth"; proto: 2; device: string; sig: string; shell: string }
  | {
      t: "resume";
      id: string;
      agents?: { epoch: string; v: number };
      sends?: { since: number };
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
export type HubMessage =
  | AskDetail
  | ChatReply
  | { t: "hello"; proto: 2; hubId: string; nonce: string; now: number }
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
    }
  | { t: "pong"; re?: string; now: number }
  | {
      t: "err";
      re?: string;
      code: ErrorCode;
      msg: string;
      detail?: { code?: string; reason?: string };
      retry?: boolean;
    }
  | { t: "ok"; re: string }
  | {
      t: "agents.snapshot";
      epoch: string;
      v: number;
      machines: Machine[];
      /** Draft, unstable: every box, in a stable order. */
      boxes?: Box[];
      agents: Agent[];
      approvalDefaults?: ApprovalDefault[];
    }
  | {
      t: "agents.delta";
      epoch: string;
      v: number;
      upsert: Agent[];
      remove: { m: string; term: string; at: number }[];
      machines?: Machine[];
      /** Draft, unstable: when present, replaces the whole box list. */
      boxes?: Box[];
      approvalDefaults?: ApprovalDefault[];
    }
  | { t: "sends.more"; since: number }
  | SendState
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
