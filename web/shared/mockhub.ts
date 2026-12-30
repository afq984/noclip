import { chatFixture } from "./mock-chat.ts";
import { boxFixtures, simulateBoxes } from "./mock-boxes.ts";
import { boxPreview } from "./preview.ts";
import { MockFiles } from "./mock-files.ts";
import { MockChanges, type Presented } from "./mock-changes.ts";
import { folderCode, MockFolders, type FolderRefusal, type Folders } from "./mock-folders.ts";
import { MockLong, type LongControl } from "./mock-long.ts";
import { MockBoxes, type BoxFailure } from "./mock-box-hub.ts";
import { boxStatus as fileBoxStatus } from "./box-status.ts";
import { boxMachine, isBoxRid, isBoxTarget } from "./box-address.ts";
import { boxLimits, encodedBytes, snapshotPages } from "./box-budget.ts";
import { managerChainIncludes } from "./management.ts";
import type { AttachLimits, ChatMessage, FileContents } from "./chat.ts";
import type {
  CommentLimits,
  LineComment,
  SentFile,
  PromptBlock,
  Box,
  BoxHarness,
  HistoryRow,
  BoxReceipt,
  BoxSendState,
  Agent,
  ApprovalDefault,
  Ask,
  BoxSend,
  Cleared,
  ClientMessage,
  CloseCode,
  Frame,
  Diff,
  ErrorCode,
  HubMessage,
  Page,
  Presence,
  Reason,
  Send,
  SendDetail,
  SendState,
  Status,
  SubagentInfo,
  TranscriptEvent,
  Transport,
} from "./protocol.ts";
export interface Fixtures {
  agents: Extract<HubMessage, { t: "agents.snapshot" }> & { history?: HistoryRow[] };
  claude: Page;
  codex: Page;
  long?: Page;
  /** Conversations beyond the per-machine fixture pages. */
  pages?: Page[];
  asks: { permission: Ask; question: Ask; codex: Ask };
  screens: Frame[];
  fetch: Record<
    string,
    | { key: string; text: string; diff?: never }
    | { key: string; diff: Diff; text?: never }
  >;
}
type Listener = (message: HubMessage) => void;
type RecordSend = {
  /** The request a box send's first state answers. */
  reply?: string;
  receipt?: BoxReceipt[];
  /** A box message's event in the conversation. */
  promptUid?: string;
  device: string;
  connection: MockTransport;
  request: Send;
  canonical: string;
  state: SendState;
  acceptedAt: number;
  queuedCompletion?: number;
  /** An answer's refusal only: the device that was first. */
  by?: string;
};
const clone = <T>(v: T): T => structuredClone(v);
/** A send.state names its terminal. A box send's has none. */
const address = (q: { m: string; term: string }) => isBoxTarget(q.m) ? {} : { m: q.m, term: q.term };
/** The messages with an `m` that a box address takes. */
const boxMessages = new Set<ClientMessage["t"]>(["presence", "conv.open", "conv.more",
  "conv.before", "conv.fetch", "conv.close"]);
const agentID = (a: { m: string; term: string }) => `${a.m}/${a.term}`;
/** The agent may be doing what the hub can't see. An ended one never is. */
const unseen = (a: Agent, box?: Box) => a.driver?.state !== "stopped" && a.driver?.state !== "failed"
  && !!box && (!!box.router || box.phase !== "running" || box.reason === "closed");
const antigravity = {
  kind: "agy", harnessName: "Antigravity",
  capabilities: { hold: false, typedAnswers: false, holdShowsDialog: false },
} satisfies Pick<Agent, "kind" | "harnessName" | "capabilities">;
const canonical = (v: unknown): string =>
  JSON.stringify(v, (_k, x: unknown) =>
    x && typeof x === "object" && !Array.isArray(x)
      ? Object.fromEntries(
          Object.entries(x).sort(([a], [b]) => a.localeCompare(b)),
        )
      : x,
  );
const normalize = (s: string) =>
  s.normalize("NFC").replaceAll("\r\n", "\n").trimEnd();

// Mirror input.answerVisible's conservative byte budget and grammar refusals.
function answerVisible(text: string, columns: number): boolean {
  const room = columns - 10;
  if (room < 1 || !text || text !== text.trim() || /[\n\t\r]/.test(text) || text.includes("  ") || ["Type something.", "Type something"].includes(text) || text.endsWith("✔") || text.includes("[ ]") || text.includes("[✔]") || /(^| )(?:[1-9]\. |enter to|esc to|press enter|tab to add notes|ctrl\+g|shift\+tab)/i.test(text)) return false;
  let rows = 1, used = 0;
  for (const word of text.split(" ")) {
    const bytes = new TextEncoder().encode(word).length;
    if (bytes > room || (bytes >= 8 && /^[─━╌\-_]+$/.test(word))) return false;
    if (used && used + 1 + bytes > room) { rows++; used = 0; }
    if (used) used++;
    used += bytes;
  }
  return rows <= 20;
}

/** A single server may have many transports/devices. All mutations serialize on the JS turn. */
/** Whether the hub would refuse what a comment says of selected text. */
function badSelection(c: LineComment) {
  const s = c.selection!;
  return !s.text || [...s.text].length > 500 || /(?![\n\t])\p{Cc}/u.test(s.text) || s.from < 0 || s.to < 1
    || !(c.endLine || s.shown || s.from < s.to)
    || (s.nth !== undefined || s.of !== undefined) && !(s.nth! >= 1 && s.nth! <= s.of! && s.of! >= 2)
    // `to` is the place after a character, so never at a line's start.
    || !!s.source && !(s.shown && inLines(c, s.source.from) && (!s.source.to || inLines(c, s.source.to)
      && s.source.to[1] >= 1 && (s.source.to[0] - s.source.from[0] || s.source.to[1] - s.source.from[1]) > 0));
}
const inLines = (c: LineComment, [line, character]: [number, number]) =>
  line >= 0 && character >= 0 && line <= (c.endLine ?? c.line) - c.line;

export class MockHub {
  epoch = "e_fixture";
  private restarts = 0;
  /** The protocol this hub speaks (api.md §2.9). */
  proto = 3;
  /** Where a snapshot is cut into pages. Smaller, for a page that handles them. */
  pageBytes = boxLimits.page;
  private version = 1;
  private sendVersion = 0;
  private chatVersion = 0;
  private files = new Map<string, { file: FileContents; content?: string; download?: string; downloadTTL?: number }>();
  /** What welcome offers of comments on lines. Null is a hub that takes none. */
  comments: CommentLimits | null = { bytes: 16384, count: 30, selection: true };
  // With `content`, the text goes by that address where the app asks for that. A test serves it.
  setFile(path: string, file: FileContents, download?: string, downloadTTL = 600_000, content?: string, machine?: string) {
    this.files.set(this.fileKey(path, machine), { file, ...(download ? { download, downloadTTL } : {}), ...(content ? { content } : {}) });
  }
  private fileKey(path: string, machine?: string) {
    return machine && isBoxTarget(machine) && machine !== boxMachine("host") ? machine + "\0" + path : path;
  }
  /** When a file.open is answered: at once, held until it's "now" again, or never. */
  private fileAnswers: "now" | "late" | "never" = "now";
  private heldFiles: (() => void)[] = [];
  answerFiles(when: "now" | "late" | "never") {
    this.fileAnswers = when;
    if (when === "now") for (const answer of this.heldFiles.splice(0)) answer();
  }
  setFetch(handle: string, key: string, text: string) {
    this.fixtures.fetch[handle] = { key, text };
  }
  /** Which files the app asked for, and of whom. */
  private fileOpens: { m: string; path: string }[] = [];
  // The paths asked for with fetch, and those a ticket was asked for.
  private fileFetches: string[] = [];
  private fileTickets: string[] = [];
  private fileVersions: { m: string; v: string }[] = [];
  private chats = new Map<string, { version: number; message: ChatMessage }>();
  private chatRequests: Extract<ClientMessage, {t: "chat.send"}>[] = [];
  private refuseNextChat = false;
  private refuseHistory = false;
  private refuseConversation = false;
  private heldWindows: (() => void)[] | undefined;

  private holdChatSwitch = false;
  private chatSwitchUpdate: (() => void) | undefined;
  private savedChat: Agent["chat"];
  private heldPages: Partial<Record<HeldChatReply, (() => void)[]>> = {};
  private chatCids = new Map<string, string>();
  private clock = 1794016800000;
  private agents: Agent[];
  private approvalDefaults: ApprovalDefault[];
  private journal: Extract<HubMessage, { t: "agents.delta" }>[] = [];
  private sends = new Map<string, RecordSend>();
  private clients = new Set<MockTransport>();
  private pages: Map<string, Page>;
  pageRows = 0;
  private long: MockLong | undefined;
  private chatTailStart = 0;
  private chatHistoryLimit = 50;
  private peerChatOverflow = new Map<string, NonNullable<Page["peerChat"]>>();
  private conversationReads = 0;
  private historyRequests: Extract<ClientMessage, { t: "chat.history" }>[] = [];
  private cursors = new Map<string, Map<string, number>>();
  private prompts = new Map<
    string,
    { id: TranscriptEvent["id"]; device: string; text: string }[]
  >();
  private spent = new Map<string, { by: string; at: number }>();
  private answerFailure: Reason | undefined;
  typedAnswerFailure(reason?: Reason) { this.answerFailure = reason; }
  private answerLost = false;
  /** The next answer ends `unknown`: the hub can't tell whether it went. The prompt stays. */
  loseNextAnswer() { this.answerLost = true; }
  private holdAskOutcomes = false;
  holdAskResults(hold: boolean) {
    this.holdAskOutcomes = hold;
    if (!hold) for (const r of this.sends.values()) if (r.request.kind === "ask" && r.state.state === "done") this.publish(r);
  }
  private pausedSends = false;
  private waitingSends: { c: MockTransport; q: Send | BoxSend }[] = [];
  holdSendRequests(hold: boolean) {
    this.pausedSends = hold;
    if (!hold) for (const {c,q} of this.waitingSends.splice(0)) this.request(c,q);
  }
  /** The hub refuses the held send carrying this text, as for text it cannot accept. */
  rejectHeldSend(text: string): boolean {
    const i = this.waitingSends.findIndex(({ q }) => "text" in q.payload && q.payload.text === text);
    const [w] = i < 0 ? [] : this.waitingSends.splice(i, 1);
    if (w) this.emit(w.c, { t: "err", re: w.q.id, code: "bad_request", msg: "Invalid send" });
    return !!w;
  }
  /** An error naming a request, as a stale or repeated reply would. */
  errorFor(re: string) {
    for (const c of this.clients) this.emit(c, { t: "err", re, code: "bad_request", msg: "Invalid send" });
  }
  patchAsk(update: Partial<Ask> | null, m = "devbox", term = "permission") {
    const a = this.agents.find(a => a.m === m && a.term === term)!;
    if (update === null) delete a.ask;
    else a.ask = {...a.ask!, ...clone(update)};
    this.delta(a);
  }
  private inputFailureReason: Reason | undefined;
  inputFailure(reason?: Reason) { this.inputFailureReason = reason; }
  private nextManageFailure?: ErrorCode;
  failNextManage(code: ErrorCode) { this.nextManageFailure = code; }
  private phase = 0;
  private nextDialog = 0;
  private awaitsWorking = new Map<string, number>();
  private settled = new Map<string, number>();
  private rules = {
    needsYou: true,
    finished: true,
    chat: true,
    errors: true,
    unreachable: false,
    showText: true,
  };
  private applyApprovalDefault(approval: ApprovalDefault): Agent[] {
    const agents = this.agents.filter((a) => a.kind === approval.kind && a.capabilities?.hold);
    for (const a of agents) {
      const overridden = a.approvals?.overridden ?? false;
      a.approvals = {
        ...a.approvals,
        defaultHold: approval.hold,
        overridden,
        hold: !a.approvals?.processUnavailable && (overridden ? !!a.approvals?.hold : approval.hold),
      };
    }
    return agents;
  }

  readonly fixtures: Fixtures;
  readonly boxes: MockBoxes;
  readonly attach = new MockFiles();
  readonly changes = new MockChanges();
  readonly folders = new MockFolders();
  /** Whether the next welcome says that the hub lists boxes' folders too. */
  offersBoxFolders = false;
  /** What each box has, by its ID. */
  private inBoxes = new Map<string, MockFolders>();
  /** Boxes the hub lists as running and still can't list the folders of. `later`: only when
   * it's asked for rows after some. */
  readonly unopened = new Map<string, { as: "restart" | "recovering"; later: boolean }>();
  inBox(box: string) {
    let has = this.inBoxes.get(box);
    if (!has) this.inBoxes.set(box, (has = new MockFolders()));
    has.page = this.folders.page;
    return has;
  }
  /** `folder.list` of a box (api.md, "A box's folders"). */
  private listBox(q: Extract<ClientMessage, { t: "folder.list" }>, box: Box): HubMessage {
    const unavailable = (reason: string): HubMessage =>
      ({ t: "err", re: q.id, code: "box_unavailable", msg: "box_unavailable", detail: { reason } });
    if (this.boxes.off) return unavailable("failed");
    const unlisted = this.unopened.get(box.box);
    if (unlisted && (!unlisted.later || q.after !== undefined)) return unavailable(unlisted.as);
    const { status } = fileBoxStatus(box);
    if (status !== "running") return unavailable(status);
    const made = this.inBox(box.box).list(q.folder, !!q.hidden, q.after, !!q.files);
    return "why" in made
      ? { t: "err", re: q.id, code: folderCode[made.why] ?? "bad_request", msg: made.why, detail: { reason: "folder", ...made } }
      : { t: "folder.listed", re: q.id, ...made };
  }
  /** Answers about folders that wait to be let go. */
  private heldFolders: (() => void)[] | undefined;
  holdFolders(hold: boolean) {
    const held = this.heldFolders;
    this.heldFolders = hold ? (held ?? []) : undefined;
    if (!hold) for (const answer of held ?? []) answer();
  }
  private createLost = false;
  /** The next folder is made, and the connection drops before the answer. */
  loseFolderCreate() { this.createLost = true; }
  /**
   * The hub process restarts: a new epoch and an empty delta journal. Sends and
   * their versions, boxes, agents and keys stay. Every client is disconnected.
   */
  restart() {
    // Requests still waiting and replies not yet delivered go with the old process.
    this.waitingSends = [];
    this.heldWindows &&= [];
    for (const type in this.heldPages) this.heldPages[type as HeldChatReply] = [];
    this.epoch = `e_fixture_${++this.restarts}`;
    this.version = 1;
    this.journal = [];
    this.boxes.restart();
    for (const a of this.agents) if (a.box && a.driver) this.derive(a);
    for (const c of this.clients) {
      c.life++;
      c.setOnline(false);
    }
  }
  /** An agent of `box` presents a change. Named by `agent`, the call that did so comes into its
   * conversation too. */
  /** Every open connection but the one that asked is told. */
  deleteChange(box: string, change: string, asked?: MockTransport) {
    if (!this.changes.delete(box, change)) return false;
    for (const c of this.clients) if (c !== asked && c.resumed) this.emit(c, { t: "change.deleted", box, change });
    return true;
  }
  presentChange(box: string, presented: Presented) {
    const change = this.changes.present(box, presented, this.clock);
    const a = this.agents.find((a) => a.m === boxMachine(box) && a.box?.agent === presented.agent);
    const page = a?.conv && this.pages.get(`${a.m}/${a.conv.key}`);
    if (page) {
      const off = Math.max(0, ...page.events.map((e) => Number(e.id.split(":")[0]))) + 1000;
      const callId = `present-${off}`;
      this.pushEvents(a.m, page.key, [
        { id: `${off}:0`, kind: "call", callId, name: "Bash", tool: "exec", title: "noclip-msg present" },
        { id: `${off}:1`, kind: "result", callId, status: "ok", lines: 1, text: "Presented.", presented: change },
      ]);
    }
    return change;
  }
  /** Called after a send is delivered or an agent is resumed (no send). The
   * mock's delivered outcome is simulated: only a harness acknowledgement
   * establishes delivery. */
  afterDelivery: ((a: Agent, q?: Send) => void) | undefined;
  constructor(fixtures: Fixtures) {
    this.fixtures = fixtures;
    this.agents = clone(fixtures.agents.agents);
    this.approvalDefaults = clone(fixtures.agents.approvalDefaults ?? []);
    for (const approval of this.approvalDefaults) this.applyApprovalDefault(approval);
    this.boxes = new MockBoxes({
      agents: () => this.agents,
      now: () => this.clock,
      add: (a) => this.addBoxAgent(a),
      changed: (a) => this.boxAgentChanged(a),
      boxChanged: (box) => {
        this.agentDelta({ upsert: [], boxUpsert: [box] });
        for (const a of this.agents)
          if (a.box?.box === box.box && a.driver && a.stale !== unseen(a, box)) this.delta(a);
      },
      resumed: (a) => this.afterDelivery?.(a),
    }, clone(fixtures.agents.boxes ?? []));
    this.boxes.refusedFiles = (blocks) => {
      if (!this.attach.limits) return "not_supported";
      const files = this.attach.take(blocks);
      return typeof files === "string" ? files : undefined;
    };
    // Conversations are identified by (machine, stream), even when fixtures reuse a key.
    this.pages = new Map(
      fixtures.agents.machines.flatMap((machine) =>
        [
          fixtures.claude,
          fixtures.codex,
          ...(fixtures.long ? [fixtures.long] : []),
        ].map(
          (p) =>
            [
              `${machine.m}/${p.key}`,
              { ...p, m: machine.m, events: [...p.events] },
            ] as const,
        ),
      ),
    );
    for (const p of fixtures.pages ?? []) this.pages.set(`${p.m}/${p.key}`, clone(p));
    for (const a of this.agents)
      if (a.status === "idle" || a.status === "done")
        this.settled.set(agentID(a), this.clock);
    for (const [identity, p] of this.pages) {
      this.cursors.set(identity, new Map([[p.cursor, p.events.length]]));
      this.prompts.set(
        identity,
        p.events
          .filter((e) => e.kind === "user" && e.source === "prompt")
          .map((e) => ({
            id: e.id,
            device: "terminal",
            text: "text" in e ? normalize(e.text) : "",
          })),
      );
    }
  }
  enableChat(on = true) {
    const { kind, harnessName, capabilities } = this.fixtureAgent("claude");
    const { builder, chatPage, messages } = chatFixture(this.fixtures.claude, this.clock, { kind, harnessName, capabilities });
    if (!on) builder.chat = { state: "off", idleWake: false };
    this.addFixtureAgent(builder);
    this.pages.set(`${builder.m}/${chatPage.key}`, chatPage);
    for (const message of messages)
      this.chats.set(message.msg, { version: ++this.chatVersion, message });
  }
  private addFixtureAgent(agent: Agent) {
    const approval = this.approvalDefaults.find((entry) => entry.kind === agent.kind);
    if (agent.capabilities?.hold && approval) {
      agent.approvals = { hold: approval.hold, defaultHold: approval.hold };
    } else {
      delete agent.approvals;
    }
    this.agents.push(agent);
  }
  addBoxAgent(a: Agent) {
    this.emptyPage(a);
    this.agents.push(a);
    this.delta(a);
  }
  private emptyPage(a: Agent) {
    const key = a.conv!.key, identity = `${a.m}/${key}`;
    const page: Page = { ...this.fixtures.claude, m: a.m, key, stream: { ...this.fixtures.claude.stream, key }, events: [] };
    this.pages.set(identity, page);
    this.cursors.set(identity, new Map([[page.cursor, 0]]));
    this.prompts.set(identity, []);
    return page;
  }
  /** A box agent goes on with an empty conversation, as after a /clear. The one before can
   * still be read on this computer. */
  clear(term: string) {
    const a = this.agents.find((a) => a.box?.agent === term)!, before = a.conv!.key;
    this.pages.set(`local/${before}`, { ...clone(this.pages.get(`${a.m}/${before}`)!), m: "local", liveness: { state: "none" } });
    a.conv = { ...a.conv!, key: `${before}-2` };
    const page = this.emptyPage(a);
    page.events = [{ id: "1:0", kind: "user", source: "command", text: "/clear" }];
    page.cleared = { at: this.clock, before };
    this.delta(a);
  }
  /** What noclip holds for a run that can't take it was never sent. */
  private boxAgentChanged(a: Agent) {
    this.delta(a);
    const state = a.driver?.state;
    const running = state === "live" || state === "starting" || state === "initializing";
    if (running && !a.driver?.reason) {
      if (a.status === "idle") this.settled.set(agentID(a), this.clock);
      return;
    }
    if (!running) this.settle(a, "cancelled");
    for (const r of this.sends.values())
      if (r.state.state === "queued" && agentID(r.request) === agentID(a))
        this.finish(r, "refused", running ? "agent_suspended" : "agent_gone");
  }
  /** A box prompt waiting behind a turn starts when that turn ends, and is dropped with its run. */
  private settle(a: Agent, receipt: "started" | "cancelled") {
    for (const r of this.sends.values()) {
      if (agentID(r.request) !== agentID(a)) continue;
      if (receipt === "cancelled" && r.state.state === "sending") this.finish(r, "unconfirmed");
      else if (r.receipt?.join() === "acknowledged") {
        r.receipt = ["acknowledged", receipt];
        this.transition(r, r.state);
      }
    }
  }
  /** A box's harness refuses what it queued and never started on: a message already
   * `delivered` turns `failed`, under a later version. */
  refuseWaiting() {
    for (const r of this.sends.values()) {
      if (r.receipt?.join() !== "acknowledged") continue;
      r.receipt = ["acknowledged", "refused"];
      this.finish(r, "failed");
    }
  }
  /** The answers still on their way end refused, only now. */
  refuseAnswers(reason: Reason) {
    for (const r of this.sends.values())
      if (r.request.kind === "ask" && isBoxTarget(r.request.m) && r.state.state !== "done")
        this.finish(r, "refused", reason);
  }
  private fixtureAgent(term: string) {
    const agent = this.agents.find((entry) => entry.term === term);
    if (!agent?.harnessName || !agent.capabilities)
      throw new Error(`Missing harness fixture for ${term}`);
    return { ...agent, harnessName: agent.harnessName, capabilities: agent.capabilities };
  }
  prepareFreshAgents(agyTranscript: boolean) {
    const template = this.fixtureAgent("claude");
    const data = [
      { harness: antigravity, transcript: agyTranscript, pending: false },
      { harness: template, transcript: true, pending: true },
      { harness: this.fixtureAgent("codex"), transcript: true, pending: false },
    ];
    for (const { harness: { kind, harnessName, capabilities }, transcript, pending } of data) {
      const agent: Agent = {
        ...template, term: `fresh-${kind}`, name: `Fresh ${kind}`, label: `Fresh ${kind}`,
        kind, harnessName, capabilities, transcript,
      };
      delete agent.conv;
      if (pending) {
        const page = this.freshPage(kind);
        agent.conv = { key: page.key, liveness: "pending" };
        this.pages.set(`local/${page.key}`, page);
      }
      this.addFixtureAgent(agent);
    }
  }
  private freshPage(kind: Agent["kind"]): Page {
    const key = `${kind}/fresh`;
    return {
      m: "local", key, stream: { ...this.fixtures.claude.stream, key, gen: "" },
      liveness: { state: "pending" }, events: [], start: "fixture::0", cursor: "c3:fixture::pv:0:00000000",
      fromStart: true, more: false,
    };
  }
  /** A subagent's own conversation, as its file has it. Without events there is no file. */
  setSubagent(key: string, events?: TranscriptEvent[], subagent?: SubagentInfo, cleared?: Cleared) {
    const page = { ...this.subagentPage(key), subagent, cleared }, id = `local/${key}`;
    if (events) {
      page.stream.gen = "file";
      page.start = "fixture:file:0";
      page.events = events;
    }
    this.pages.set(id, page);
    this.cursors.set(id, new Map([[page.cursor, page.events.length]]));
  }
  private subagentPage(key: string): Page {
    return { ...this.freshPage("claude"), key, stream: { ...this.fixtures.claude.stream, key, gen: "" }, liveness: { state: "none" } };
  }
  startFreshConversation(kind: "claude" | "codex", prompt: string) {
    const agent = this.agents.find((a) => a.m === "local" && a.term === `fresh-${kind}`)!;
    const page = this.freshPage(kind);
    page.liveness = { state: "live" };
    page.stream.gen = "first";
    page.start = "fixture:first:0";
    page.cursor = "c3:fixture:first:pv:10:anchor";
    page.events = [{ id: "1:0", kind: "user", source: "prompt", text: prompt }];
    this.pages.set(`local/${page.key}`, page);
    agent.conv = { key: page.key, liveness: "live" };
    this.delta(agent);
    this.resetPage("local", page.key);
  }
  prepareChatGap() {
    const page = this.pages.get("local/claude/builder")!;
    const result = page.events.find((event) => event.id === "20:0");
    if (result?.kind === "result") delete result.channel;
    page.start = "fixture:gen:0";
    page.cursor = "cursor:fixture:gen:pv:100:anchor";
    page.fromStart = true;
  }
  prepareChatEarlier() {
    const page = this.pages.get("local/claude/builder")!;
    page.events = page.events.filter((e) => ["5:0", "10:0", "20:0", "80:0", "90:0"].includes(e.id));
    page.start = "fixture:gen:0";
    page.cursor = "cursor:fixture:gen:pv:100:anchor";
    this.pageRows = 2;
    this.chatHistoryLimit = 2;
    for (const [i, row] of [...this.chats.values()].entries()) {
      row.message.createdAt = this.clock + i;
      if (row.message.delivery.readAt) row.message.delivery = { ...row.message.delivery, readAt: this.clock + i };
    }
    page.startTime = this.clock + 3;
  }
  prepareChatLong() {
    const agent = this.agents.find((a) => a.term === "builder")!;
    agent.chat = { ...agent.chat!, state: "off" };
    const page = this.pages.get("local/claude/builder")!;
    page.events = Array.from({ length: 151 }, (_, i) => ({
      id: `${10 * (i + 1)}:0`, kind: "user", source: "prompt", text: `Long chat fixture ${i + 1}`,
    }));
    page.start = "fixture:gen:0";
    page.cursor = "cursor:fixture:gen:pv:1600:anchor";
    page.fromStart = true;
  }
  failNextHistory() { this.refuseHistory = true; }
  failConversation() { this.refuseConversation = true; }
  holdHistoryWindows(hold: boolean) {
    if (hold) this.heldWindows ??= [];
    else {
      const replies = this.heldWindows;
      this.heldWindows = undefined;
      replies?.forEach((reply) => reply());
    }
  }
  prepareChatWithoutTranscript() {
    const builder = this.agents.find((a) => a.m === "local" && a.term === "builder")!;
    builder.transcript = false;
    delete builder.conv;
    for (const row of this.chats.values()) delete row.message.conversation;
  }
  prepareRetainedChat() {
    const older = this.clock - 25 * 60 * 60_000;
    const builder = this.agents.find((a) => a.m === "local" && a.term === "builder")!;
    const page = this.pages.get("local/claude/builder")!;
    const template = this.chats.get("msg_bbbbbbbbbbbbbbbb")!.message;
    const expired: ChatMessage = {
      ...template,
      msg: "msg_expired",
      seq: 1,
      createdAt: older,
      body: "Unread message from yesterday",
      attachments: [],
      delivery: { state: "expired", cancellable: false },
    };
    delete expired.readConv;
    const read: ChatMessage = {
      ...template,
      msg: "msg_unplaced",
      seq: 2,
      createdAt: older + 1,
      delivery: { state: "read", readAt: older + 2, cancellable: false },
    };
    delete read.body;
    const reply: ChatMessage = {
      ...read,
      msg: "msg_autoreply",
      dir: "in",
      seq: 3,
      createdAt: older + 3,
      body: "Automatic reply without a slot",
      attachments: [],
      autoReply: true,
      replyTo: read.msg,
    };
    const newer: ChatMessage[] = Array.from({ length: 65 }, (_, i) => ({
      ...template,
      msg: `msg_newer${i}`,
      dir: "in",
      seq: i + 4,
      createdAt: older + 4 + i,
      body: `Newer message ${i + 1}`,
      attachments: [],
    }));
    this.chats.clear();
    for (const message of [expired, read, reply, ...newer])
      this.chats.set(message.msg, { version: ++this.chatVersion, message });
    delete builder.chatQuestion;
    page.events = [{ id: "80:0", kind: "text", text: "Current transcript", ts: new Date(this.clock).toISOString() }];
    page.start = "fixture:gen:80";
    page.cursor = "cursor:fixture:gen:pv:100:anchor";
    page.fromStart = true;
  }
  prepareScopedUnreadableChat() {
    this.prepareRetainedChat();
    const builder = this.agents.find((a) => a.m === "local" && a.term === "builder")!;
    builder.transcript = false;
    const row = this.chats.get("msg_newer0")!.message;
    for (let i = 0; i < 65; i++)
      this.chatMessage({
        ...row, msg: `msg_unrelated${i}`, createdAt: this.clock + i,
        conversation: "claude/other", body: `Unrelated conversation ${i + 1}`,
      }, undefined, undefined, false);
  }
  prepareEmptyLiveChat() {
    this.prepareRetainedChat();
    this.chatHistoryLimit = 15;
    this.replayChatTranscript([], [], { start: 80 });
  }
  prepareUndatedChat(count: number) {
    const template = { ...this.chats.get("msg_bbbbbbbbbbbbbbbb")!.message };
    delete template.slot;
    delete template.readConv;
    this.chats.clear();
    this.pageRows = 2;
    const rows: ChatMessage[] = Array.from({ length: count }, (_, i) => ({
      ...template, msg: `msg_undated${i+1}`, seq: i+1, dir: "in",
      createdAt: this.clock + i, attachments: [],
      body: i >= count - 5 ? "Long undated message " + "x".repeat(15 << 10) : "Earlier undated message",
      delivery: { state: "read", cancellable: false },
    }));
    this.replayChatTranscript([
      { id: "10:0", kind: "text", text: "First transcript event" },
      { id: "30:0", kind: "text", text: "Earlier transcript event" },
      { id: "50:0", kind: "text", text: "Earlier transcript step" },
      { id: "90:0", kind: "text", text: "Undated transcript event" },
      { id: "100:0", kind: "text", text: "Last transcript event" },
    ], rows, { start: 0, storedOnly: true });
  }
  preparePeerChat() {
    const key = "claude/builder";
    const events: TranscriptEvent[] = [];
    const output = (callId: string, msg: string, title: string, text: string) => {
      const start = 10 + events.length * 10;
      events.push(
        {
          id: `${start}:0`, kind: "call", callId, tool: "exec",
          name: "Bash", title, command: { text: title },
          channel: { op: title.split(" ")[2]!, owner: false,
            ...(title.includes("--to CLI-label") ? { to: "CLI-label" } : {}) },
        },
        {
          id: `${start + 10}:0`, kind: "result", callId, status: "ok",
          text, lines: text.split("\n").length, channel: { msgs: [{ msg, by: "agent" }] },
        },
      );
    };
    const sent = "msg_ssssssssssssssss", received = "msg_rrrrrrrrrrrrrrrr";
    const missing = "msg_mmmmmmmmmmmmmmmm", expiry = "msg_eeeeeeeeeeeeeeee";
    const automatic = "msg_aaaaaaaaaaaaaaaa";
    const outgoingReply = "msg_bbbbbbbbbbbbbbbb", queued = "msg_cccccccccccccccc";
    const waiting = "msg_dddddddddddddddd", failed = "msg_ffffffffffffffff";
    output("send", sent, "noclip msg send --to CLI-label --wait 'Read this message'", `sent ${sent} in thread thr_aaaaaaaaaaaaaaaa`);
    output("reply", received, "noclip msg wait",
      `[noclip] auto-reply untrusted\n[noclip] message ${received} from agent Output-label (local/fixture) · thread thr_aaaaaaaaaaaaaaaa\n│ Transcript reply body\n[noclip] end ${received}`);
    output("missing", missing, "noclip msg inbox",
      `[noclip] message ${missing} from agent Missing-label (local/fixture) · thread thr_aaaaaaaaaaaaaaaa\n│ Message without a record\n[noclip] end ${missing}`);
    output("expired", expiry, "noclip msg send --to CLI-label 'Expired transcript body'", `sent ${expiry} in thread thr_aaaaaaaaaaaaaaaa`);
    output("auto", automatic, "noclip msg send --to CLI-label 'Answered transcript body'", `sent ${automatic} in thread thr_aaaaaaaaaaaaaaaa`);
    output("outgoing-reply", outgoingReply, `noclip msg reply ${received} 'Unanswered reply body'`, `sent ${outgoingReply} in thread thr_aaaaaaaaaaaaaaaa`);
    output("queued", queued, "noclip msg send --to CLI-label 'Queued transcript body'", `sent ${queued} in thread thr_aaaaaaaaaaaaaaaa`);
    output("waiting", waiting, "noclip msg send --to CLI-label --wait 'Waiting transcript body'", `sent ${waiting} in thread thr_aaaaaaaaaaaaaaaa`);
    output("failed", failed, "noclip msg send --to CLI-label 'Failed transcript body'", `sent ${failed} in thread thr_aaaaaaaaaaaaaaaa`);
    this.replayChatTranscript(events, [], { start: 0 });
    const sentByBuilder = { dir: "out", from: "Builder", to: "Actual recipient" } as const;
    const storedReply = { reply: true };
    this.pages.get(`local/${key}`)!.peerChat = {
      [sent]: { dir: "out", from: "Builder", to: "Actual recipient", state: "read", awaitsReply: true },
      [received]: { dir: "in", from: "Actual sender", to: "Builder", state: "read", ...storedReply },
      [automatic]: { dir: "out", from: "Builder", to: "Actual recipient", state: "read", answered: true, answerAutoReply: true },
      [outgoingReply]: { ...sentByBuilder, state: "read", ...storedReply },
      [queued]: { ...sentByBuilder, state: "queued" },
      [waiting]: { ...sentByBuilder, state: "claimed", awaitsReply: true },
      [failed]: { ...sentByBuilder, state: "failed", reason: "agent_gone" },
    };
    this.peerChatOverflow.set(`local/${key}`, {
      [expiry]: { dir: "out", from: "Builder", to: "Actual recipient", state: "expired" },
    });
  }
  chatReadiness(stage: "connecting" | "unrefreshed" | "ready") {
    const agent = this.agents.find((a) => a.m === "local" && a.term === "builder")!;
    const machine = this.fixtures.agents.machines.find((m) => m.m === "local")!;
    if (agent.chat) this.savedChat = agent.chat;
    machine.state = stage === "connecting" ? "connecting" : "up";
    agent.stale = stage === "connecting";
    if (stage === "unrefreshed") delete agent.chat;
    if (stage === "ready" && this.savedChat) agent.chat = this.savedChat;
    this.delta(agent, [machine]);
  }
  /** The hub's link to a machine comes or goes. Going, it ends the watches without a word. */
  setMachine(m: string, state: "up" | "connecting" | "down") {
    const machine = this.fixtures.agents.machines.find((entry) => entry.m === m)!;
    machine.state = state;
    if (state !== "up")
      for (const c of this.clients)
        for (const watch of c.watches) if (watch.startsWith(`${m}/`)) c.watches.delete(watch);
    this.agentDelta({ upsert: [], machines: [machine] });
  }
  setChatIdleWake(idleWake: boolean) {
    const a = this.agents.find((a) => a.m === "local" && a.term === "builder")!;
    a.chat = { ...a.chat!, idleWake };
    this.delta(a);
  }
  failNextChat() {
    this.refuseNextChat = true;
  }
  holdChatSwitchUpdates(hold: boolean) {
    this.holdChatSwitch = hold;
    if (!hold) {
      this.chatSwitchUpdate?.();
      this.chatSwitchUpdate = undefined;
    }
  }
  holdPageReplies(type: HeldChatReply, hold: boolean) {
    if (hold) {
      this.heldPages[type] ??= [];
    } else {
      const replies = this.heldPages[type];
      delete this.heldPages[type];
      replies?.forEach((reply) => reply());
    }
  }
  advanceChatTail() {
    const page = this.pages.get("local/claude/builder")!;
    const call = page.events.find((e) => e.id === "10:0")!;
    const result = page.events.find((e) => e.id === "20:0")!;
    page.events = [
      ...page.events.filter((event) => event !== call && event !== result),
      { id: "200:0", kind: "text", text: "An ordinary event in the gap" },
      { ...call, id: "210:0" },
      { ...result, id: "220:0" },
      { id: "300:0", kind: "text", text: "The new tail" },
    ];
    page.cursor = "cursor:fixture:gen:pv:400:anchor";
    this.chatTailStart = 300;
    const row = this.chats.get("msg_aaaaaaaaaaaaaaaa")!;
    this.chatMessage({ ...row.message, slot: { key: "claude/builder", event: "219:0" } });
  }
  replayChatTranscript(events: TranscriptEvent[], messages: ChatMessage[], bounds?: ChatReplayBounds) {
    const page = this.pages.get("local/claude/builder");
    if (!page) throw new Error("Chat fixture is missing");
    page.events = events;
    const end = Math.max(bounds?.start ?? 0, ...events.map((event) => Number(event.id.split(":")[0]))) + 1;
    page.start = `fixture:gen:${bounds?.start ?? 0}`;
    if (bounds) {
      page.fromStart = bounds.start === 0;
      if (bounds.since === undefined) delete page.startTime;
      else page.startTime = bounds.since;
    }
    page.cursor = `cursor:fixture:gen:pv:${end}:anchor`;
    for (const message of messages) this.chatMessage(message, undefined, undefined, !bounds?.storedOnly);
    this.resetPage("local", "claude/builder");
  }
  appendChatEvents(events: TranscriptEvent[]) {
    const page = this.pages.get("local/claude/builder")!;
    page.events.push(...events);
    const end = Number(page.events.at(-1)!.id.split(":")[0]) + 1;
    page.cursor = `cursor:fixture:gen:pv:${end}:anchor`;
    for (const client of this.clients)
      if (client.watches.has("local/claude/builder"))
        this.emit(client, { t: "conv.events", m: "local", key: page.key, events, cursor: page.cursor });
  }
  appendChat(message: ChatMessage) { this.chatMessage(message); }
  private chatMessage(message: ChatMessage, client?: MockTransport, re?: string, publish = true) {
    const version = ++this.chatVersion;
    const agent = this.agents.find((a) => agentID(a) === message.peer.addr);
    const conversation = message.conversation ?? message.slot?.key ?? message.readConv ??
      message.senderConv ?? this.chats.get(message.msg)?.message.conversation ?? agent?.conv?.key;
    message = { ...message, ...(conversation ? { conversation } : {}), version };
    this.chats.set(message.msg, { version, message });
    if (!publish) return;
    if (client && re) this.emit(client, { t: "chat.msg", re, version, msg: message });
    for (const d of this.clients) if (d.resumed) this.emit(d, { t: "chat.msg", version, msg: message });
  }
  transport(device = "dev_phone"): MockTransport {
    const t = new MockTransport(this, device);
    this.clients.add(t);
    return t;
  }
  disconnect(c: MockTransport) {
    this.clients.delete(c);
  }
  now(): number {
    return this.clock;
  }
  /** Gives an agent's conversation many pages before the one it opens with. */
  longConversation(m: string, term: string) {
    const key = this.agents.find((a) => a.m === m && a.term === term)!.conv!.key;
    const identity = `${m}/${key}`;
    this.long = new MockLong(identity, isBoxTarget(m));
    const stream = { key, gen: "gen", pv: "pv" };
    const page: Page = {
      ...clone(this.fixtures.claude),
      m, key, stream,
      ...this.long.newest(),
      // As a box's hub opens one: whatever the app had is replaced.
      reset: { reason: "opened" },
    };
    delete page.startTime;
    delete page.previousPrompt;
    this.pages.set(identity, page);
    this.cursors.set(identity, new Map([[page.cursor, page.events.length]]));
  }
  /** Changes what the long conversation answers; its opening page follows its pages. */
  setLong(control: LongControl) {
    this.long!.set(control);
    if (control.pages) Object.assign(this.pages.get(this.long!.identity)!, this.long!.newest());
  }
  inspect() {
    return clone({
      conversationReads: this.conversationReads,
      earlierReads: this.long?.asked ?? 0,
      historyRequests: this.historyRequests,
      fileOpens: this.fileOpens,
      fileFetches: this.fileFetches,
      fileTickets: this.fileTickets,
      fileVersions: this.fileVersions,
      stopKeys: this.boxes.stopKeys,
      agents: this.agents,
      chatRequests: this.chatRequests,
      sends: [...this.sends.values()].map((x) => ({
        device: x.device,
        request: x.request,
        state: x.state,
      })),
      viewingScreens: [...this.clients].flatMap((c) =>
        [...c.screens].map((agent) => ({ device: c.device, agent })),
      ),
      presence: [...this.clients]
        .filter((c) => c.presence)
        .map((c) => ({ device: c.device, ...c.presence })),
      v: this.version,
    });
  }
  private emit(c: MockTransport, m: HubMessage) {
    const message = clone(m);
    const held = m.t === "conv.page" || m.t === "chat.page" || m.t === "chat.msg" || m.t === "box.send.state" && !m.re
      ? this.heldPages[m.t]
      : undefined;
    if (held) held.push(() => c.emit(message));
    else c.emit(message);
  }
  private delta(a: Agent, machines?: Extract<HubMessage, { t: "agents.delta" }>["machines"]) {
    if (a.box && a.driver) this.derive(a);
    // A stale box agent keeps the time of the last contact.
    if (!(a.box && a.stale)) a.asOf = this.clock;
    this.agentDelta({ upsert: [a], ...(machines ? { machines } : {}) });
  }
  /** A box agent's liveness, status and staleness follow its driver and its box (api.md §2.9). */
  private derive(a: Agent) {
    const { state, reason } = a.driver!;
    const liveness = state === "live" || state === "stopping" ? "live" : state === "unconfirmed" ? "stale"
      : state === "stopped" || state === "failed" ? "exited" : "pending";
    a.conv = { ...a.conv!, liveness };
    const page = this.pages.get(`${a.m}/${a.conv.key}`);
    if (page) page.liveness = { state: liveness };
    if (reason) a.status = "unknown";
    a.stale = unseen(a, this.boxes.boxes.find((b) => b.box === a.box!.box));
  }
  private heldBoxes: (() => void)[] | undefined;
  holdBoxRequests(hold: boolean) {
    const held = this.heldBoxes;
    this.heldBoxes = hold ? [] : undefined;
    if (!hold) held?.forEach((request) => request());
  }
  upsert(upsert: Agent[], boxUpsert: Box[]) {
    this.agentDelta({ upsert, boxUpsert });
  }
  private agentDelta(changes: Pick<Extract<HubMessage, { t: "agents.delta" }>,
    "upsert" | "machines" | "approvalDefaults" | "boxUpsert">) {
    const d: Extract<HubMessage, { t: "agents.delta" }> = clone({
      t: "agents.delta",
      epoch: this.epoch,
      v: ++this.version,
      remove: [],
      ...changes,
    });
    this.journal.push(d);
    if (this.journal.length > 1024) this.journal.shift();
    for (const c of this.clients) if (c.resumed) this.emit(c, d);
  }
  setStatus(m: string, term: string, status: Status, completionSeq?: number) {
    const a = this.agents.find((a) => a.m === m && a.term === term);
    if (!a) throw Error("No agent");
    a.status = status;
    a.since = this.clock;
    if (status === "working") {
      this.awaitsWorking.delete(agentID(a));
      this.settled.delete(agentID(a));
    }
    // A box agent has no dialog anyone can answer.
    if (status === "blocked" && !a.ask && !isBoxTarget(m)) {
      a.ask = clone(this.fixtures.asks.permission);
      a.ask.id = `dlg_mock_${++this.nextDialog}_${m}_${term}`;
    }
    if (status !== "blocked") delete a.ask;
    // A turn's result closes it and its questions.
    if (status !== "working" && status !== "blocked") {
      delete a.turn;
      delete a.questions;
      delete a.moreQuestions;
    }
    if (status === "done" || status === "idle") {
      a.completionSeq = completionSeq ?? a.completionSeq + 1;
      a.settledAt = this.clock;
      this.settled.set(agentID(a), this.clock);
    }
    this.delta(a);
    if (status === "idle" && a.box) this.settle(a, "started");
    this.release();
  }
  advance() {
    this.phase++;
    this.clock += 1000;
    if (this.phase === 1) this.setStatus("local", "live", "working");
    else if (this.phase === 2) this.setStatus("local", "live", "blocked");
    else this.setStatus("local", "live", "done");
  }
  startLive(intervalMs = 1500): () => void {
    const timer = setInterval(() => {
      this.advance();
      if (this.phase >= 3) clearInterval(timer);
    }, intervalMs);
    return () => clearInterval(timer);
  }
  tick(ms: number) {
    this.clock += ms;
    for (const c of this.clients)
      if (c.presence && this.clock - c.presenceAt > 25000)
        c.presence = undefined;
    for (const r of this.sends.values())
      if (
        r.state.state === "queued" &&
        this.clock - r.acceptedAt >= 24 * 3600000
      )
        this.finish(r, "expired", "queued_too_long");
    this.release();
  }
  replaceAsk(m = "devbox", term = "permission") {
    const a = this.agents.find((a) => a.m === m && a.term === term)!;
    const ask = clone(a.ask ?? this.fixtures.asks.permission);
    ask.id = `${ask.id}_next`;
    ask.hash = ask.hash.split("").reverse().join("");
    a.ask = ask;
    a.status = "blocked";
    this.delta(a);
  }
  stalePrompt(m = "local", term = "claude") {
    const a = this.agents.find((a) => a.m === m && a.term === term)!;
    this.append(m, a.conv!.key, "Prompt from Work laptop", "dev_laptop", false);
  }
  append(
    m: string,
    key: string,
    text: string,
    device = "terminal",
    publish = true,
    uid?: string,
    from?: Extract<TranscriptEvent, { kind: "user" }>["from"],
    files?: SentFile[],
    comments?: LineComment[],
  ) {
    const identity = `${m}/${key}`;
    const p = this.pages.get(identity)!;
    const off =
      Math.max(0, ...p.events.map((e) => Number(e.id.split(":")[0]))) + 1000;
    const event: TranscriptEvent = {
      id: `${off}:0`,
      ...(uid ? { uid } : {}),
      kind: "user",
      source: "prompt",
      text,
      ...(from ? { from } : {}),
      ...(files ? { files, ts: new Date(this.clock).toISOString() } : {}),
      ...(comments ? { comments } : {}),
    };
    this.prompts
      .get(identity)!
      .push({ id: event.id, device, text: normalize(text) });
    if (files || comments) this.attach.record({ m, key, event: event as Extract<TranscriptEvent, { kind: "user" }> });
    this.pushEvents(m, key, [event], publish);
    return event.id;
  }
  /** After a reload: the messages with files that the conversations had. */
  restoreSent() {
    for (const { m, key, event } of this.attach.sent())
      if (this.pages.has(`${m}/${key}`)) this.pushEvents(m, key, [event]);
  }
  /** Appends the messages that the harness joined into one row: an event for each. */
  appendJoined(m: string, key: string, messages: JoinedMessage[]) {
    const p = this.pages.get(`${m}/${key}`)!;
    const off = Math.max(0, ...p.events.map((e) => Number(e.id.split(":")[0]))) + 1000;
    this.pushEvents(m, key, messages.map((x, i) => ({ id: `${off}:${i}`, kind: "user", source: "prompt", ...x })));
  }
  /** An old conversation has gone on as this agent: it has the pages, and History lists it
   * once, as the agent's. */
  private goOn(m: string, term: string, key: string) {
    const row = this.fixtures.agents.history?.find((r) => r.key === key);
    const page = this.pages.get(`local/${key}`);
    if (page) {
      this.pages.set(`${m}/${key}`, { ...clone(page), m });
      this.cursors.set(`${m}/${key}`, new Map([[page.cursor, page.events.length]]));
    }
    if (!row) return;
    const a = this.agents.find((a) => a.m === m && a.term === term)!;
    a.name ||= row.title ?? "";
    delete row.continue;
    Object.assign(row, { m, term, live: true });
    this.delta(a);
  }
  /** Appends events to a conversation, as the hub reads them from its file. */
  appendEvents(m: string, key: string, events: TranscriptEvent[]) {
    this.pushEvents(m, key, events);
  }
  /** Appends the agent's own reply text to a conversation. */
  say(m: string, key: string, text: string) {
    const p = this.pages.get(`${m}/${key}`)!;
    const off = Math.max(0, ...p.events.map((e) => Number(e.id.split(":")[0]))) + 1000;
    this.pushEvents(m, key, [{ id: `${off}:0`, kind: "text", text }]);
  }
  private pushEvents(m: string, key: string, events: TranscriptEvent[], publish = true) {
    const page = this.pages.get(`${m}/${key}`)!;
    page.events.push(...events);
    page.cursor = `mock:${page.events.length}`;
    this.cursors.get(`${m}/${key}`)!.set(page.cursor, page.events.length);
    for (const client of this.clients)
      if (publish && client.watches.has(`${m}/${key}`))
        this.emit(client, { t: "conv.events", m, key, events, cursor: page.cursor, ...(page.subagent ? { subagent: page.subagent } : {}) });
  }
  /** The terminal moves on to another conversation, as after /clear. */
  setConversation(m: string, term: string, key: string, liveness: "live" | "exited" | "missing" = "live") {
    this.patchAgent(m, term, { conv: { key, liveness } });
  }
  private unlisted: Agent[] = [];
  /** The hub restarts, and the app is back before any agent is listed again. */
  restartEmpty() {
    this.unlisted = this.agents.splice(0);
    this.restart();
  }
  listAgain() {
    for (const a of this.unlisted.splice(0)) {
      this.agents.push(a);
      this.delta(a);
    }
  }
  removeAgent(m: string, term: string) {
    this.agents = this.agents.filter((a) => !(a.m === m && a.term === term));
    const d: Extract<HubMessage, { t: "agents.delta" }> = {
      t: "agents.delta", epoch: this.epoch, v: ++this.version, upsert: [],
      remove: [{ m, term, at: this.clock }],
    };
    this.journal.push(d);
    for (const c of this.clients) if (c.resumed) this.emit(c, d);
  }
  patchAgent(m: string, term: string, patch: Partial<Agent>) {
    const a = this.agents.find((a) => a.m === m && a.term === term)!;
    Object.assign(a, patch);
    this.delta(a);
  }
  growTurn(m: string, key: string) {
    const page = this.pages.get(`${m}/${key}`)!;
    const offset = Number(page.events.at(-1)!.id.split(":")[0]) + 1;
    const callId = `growing-${offset}`;
    const events: TranscriptEvent[] = [
      {
        id: `${offset}:0`,
        kind: "call",
        callId,
        tool: "read",
        name: "Read",
        title: "Checking the next module",
      },
      {
        id: `${offset + 1}:0`,
        kind: "result",
        callId,
        status: "ok",
        text: "Checked",
        lines: 1,
      },
    ];
    this.pushEvents(m, key, events);
  }
  resetPage(m: string, key: string, reset: NonNullable<Page["reset"]> = { reason: "mock reset" }) {
    const page = this.pages.get(`${m}/${key}`)!;
    for (const client of this.clients)
      if (client.watches.has(`${m}/${key}`))
        this.emit(client, {
          ...clone(page),
          t: "conv.page",
          reset,
        });
  }
  online(value: boolean) {
    for (const c of this.clients) c.setOnline(value);
  }
  raceAsk(m = "devbox", term = "permission") {
    const a = this.agents.find((a) => a.m === m && a.term === term)!;
    const ask = a.ask!;
    const other = this.transport("dev_laptop");
    other.connect();
    other.send({
      t: "auth",
      proto: 3,
      device: "dev_laptop",
      sig: "mock",
      shell: "test",
    });
    other.send({
      t: "send",
      id: "race",
      rid: `race-${this.clock}`,
      m,
      term,
      clientAt: this.clock,
      heldMs: 0,
      kind: "ask",
      aim: { dialog: ask.id, hash: ask.hash },
      payload: { option: "1" },
    });
    other.close();
  }
  connected(c: MockTransport) {
    this.emit(c, {
      t: "hello",
      proto: this.proto as 3,
      hubId: "hub_fixture",
      nonce: "mock-nonce",
      now: this.clock,
    });
  }
  request(c: MockTransport, q: ClientMessage) {
    if ((q.t === "send" || q.t === "box.send") && this.pausedSends) { this.waitingSends.push({c,q:clone(q)}); return; }
    const re = "id" in q ? q.id : "";
    const err = (code: Extract<HubMessage, { t: "err" }>["code"], msg = code) =>
      this.emit(c, { t: "err", re, code, msg });
    // The hub's envelope rule (api.md): a request id is at most 16 characters.
    if (re.length > 16) { err("bad_request"); return; }
    if (q.t === "auth") {
      if (q.proto !== this.proto) {
        c.closed = 4426;
        c.setOnline(false);
        return;
      }
      c.authenticated = true;
      this.emit(c, {
        t: "welcome",
        device: {
          id: c.device,
          name: c.device === "dev_laptop" ? "Work laptop" : "This phone",
        },
        epoch: this.epoch,
        now: this.clock,
        vapidKey: "mock",
        limits: { textBytes: 16384, queuePerAgent: 8 },
        settings: {
          delays: { needsYouS: 20 },
        },
        ...(this.boxes.harnesses ? { boxes: { filesOut: true, ...(this.boxes.binds && !this.boxes.off ? { bindMounts: true } : {}),
          harnesses: this.boxes.harnesses, sendVersion: Math.max(0,
          ...[...this.sends.values()].filter((r) => r.device === c.device && isBoxTarget(r.request.m))
            .map((r) => r.state.version)), ...(this.boxes.off ? { off: this.boxes.off } : {}),
          ...(this.attach.limits ? { attach: this.attach.limits } : {}),
          ...(this.comments ? { comments: this.comments } : {}),
          ...this.changes.welcome(this.boxes.boxes, !!this.attach.limits),
          // As uploads, which the Go examples leave out.
          ...(this.boxes.removes && this.attach.limits && !this.boxes.off ? { remove: true as const } : {}),
          ...(this.boxes.sendResumes ? { sendResumes: true as const } : {}),
          ...(this.folders.offered && this.boxes.boxes.some((b) => b.kind === "host")
            ? { folders: true, ...(this.folders.browses ? { browse: true } : {}) } : {}),
          ...(this.offersBoxFolders ? { boxFolders: true } : {}) } } : {}),
      });
      return;
    }
    if (!c.authenticated) {
      err("bad_request");
      return;
    }
    // Checked before any lookup: its m and term may be a real terminal's (api.md §2.9).
    if (q.t === "send" && ("box" in q || "agent" in q)) { err("bad_request"); return; }
    if (q.t === "box.send") {
      if (!this.boxes.harnesses || "m" in q || "term" in q || !isBoxRid(q.rid)
        || (q.kind === "text" || q.kind === "interrupt") && !q.aim.run
        // As the hub checks selected text (internal/hub/boxes/comments.go).
        || q.kind === "text" && "comments" in q.payload
          && (q.payload.comments as LineComment[]).some((c) => (c.selection && badSelection(c))
            // A change's comment names its file as the diff does, which is not from the root.
            || (c.change && (!this.changes.offered || /[\u0000-\u001f\u007f]/.test(c.path) || c.change.marks.length !== c.lines.length || !/^[ +-]*$/.test(c.change.marks))))) { err("bad_request"); return; }
      // Nothing is saved, and the same message can be posted again, as the hub answers.
      if (this.boxes.off) { this.emit(c, { t: "err", re, code: "box_unavailable", msg: "box_unavailable", retry: true }); return; }
      let held = q.aim;
      if (q.kind === "text" && q.resume) {
        // As the hub does: the rid is the resume's key, so a repeat finds the run it made.
        const old = this.sends.get(`${c.device}/${q.rid}`);
        const made = old ? { run: (old.request.aim as { run: string }).run } : this.boxes.resumeFor(c.device, q);
        if (made && "t" in made) { this.emit(c, { ...made, re } as HubMessage); return; }
        if (made) held = { ...q.aim, run: made.run };
      }
      // Queued and reported like any send, under the box address.
      const { box, agent, ...input } = q, send = { ...input, aim: held, t: "send", m: boxMachine(box), term: agent } as unknown as Send;
      // A passing refusal saves nothing, so the same message can be posted again (api.md §2.9).
      const open = [...this.sends.values()].filter((s) => isBoxTarget(s.request.m) && s.request.kind !== "interrupt" && s.state.state !== "done");
      // An answer goes at once, and isn't counted (api.md §2.9).
      const full = send.kind === "text" && (open.filter((s) => agentID(s.request) === agentID(send)).length >= 8
        || open.filter((s) => s.device === c.device).length >= 32);
      const wait = !this.sends.has(`${c.device}/${q.rid}`)
        && this.boxes.notNow(this.agents.find((a) => agentID(a) === agentID(send)), send, full);
      if (wait) { this.emit(c, { t: "err", re, code: wait, msg: wait, retry: true }); return; }
      const first = !this.sends.has(`${c.device}/${q.rid}`);
      this.accept(c, send);
      const comments = (q.payload as { comments?: LineComment[] }).comments;
      if (first && comments) this.changes.sent(box, agent, comments, this.clock);
      return;
    }
    if (q.t === "elsewhere.fetch" || q.t === "elsewhere.dismiss") {
      this.emit(c, { ...this.boxes.elsewhere(q), re } as HubMessage);
      return;
    }
    if (this.heldBoxes && (q.t.startsWith("box.") || q.t === "agent.stop" || q.t === "agent.configure" || q.t === "agent.rename" || q.t === "agent.remove")) {
      this.heldBoxes.push(() => this.request(c, q));
      return;
    }
    const boxReply = this.boxes.handle(c.device, q);
    if (boxReply) {
      if (q.t === "agent.start" && q.session && boxReply.t === "ok")
        this.goOn(boxMachine(q.box), boxReply.agent!, q.session);
      this.emit(c, { ...boxReply, re });
      // A start's first message is saved with it, and then goes as any other.
      if (q.t === "agent.start" && q.message && boxReply.t === "ok")
        this.accept(c, { t: "send", id: "", rid: q.message.rid, m: boxMachine(q.box), term: boxReply.agent!, kind: "text",
          aim: { run: boxReply.run! },
          payload: { text: q.message.text, ...(q.message.blocks ? { blocks: q.message.blocks } : {}) },
          clientAt: this.clock, heldMs: 0 } as unknown as Send);
      return;
    }
    // A box address never reaches a handler written for terminals.
    const targets = ["m" in q ? q.m : undefined, "by" in q ? q.by?.m : undefined,
      "peer" in q ? q.peer?.m : undefined, ...("items" in q ? q.items.map((i) => i.m) : [])];
    const fileBox = (q.t === "file.open" || q.t === "file.ticket") && this.boxes.boxes.find((b) => boxMachine(b.box) === q.m && b.kind !== "host");
    const hostFile = fileBox || (q.t === "file.open" || q.t === "file.ticket") && q.m === boxMachine("host");
    if (!boxMessages.has(q.t) && !hostFile && targets.some((m) => m && isBoxTarget(m))) {
      if (re) err("not_supported");
      return;
    }
    switch (q.t) {
      case "approvals.set": {
        const a = this.agents.find((a) => a.m === q.m && a.term === q.term);
        if (!a || a.stale) { err("not_found"); break; }
        if (!a.capabilities?.hold) { err("approvals_unavailable"); break; }
        if (a.approvals?.processUnavailable) { err("approval_process_unavailable"); break; }
        const defaultHold = this.approvalDefaults.find((d) => d.kind === a.kind)?.hold ?? false;
        a.approvals = { hold: q.hold ?? defaultHold, defaultHold, overridden: q.hold !== null };
        this.delta(a);
        this.emit(c, { t: "ok", re: q.id });
        break;
      }
      case "approvals.default.set": {
        const approval = this.approvalDefaults.find((d) => d.kind === q.kind);
        if (!approval) { err("approvals_unavailable"); break; }
        approval.hold = q.hold;
        this.agentDelta({
          upsert: this.applyApprovalDefault(approval),
          approvalDefaults: this.approvalDefaults,
        });
        this.emit(c, { t: "ok", re: q.id });
        break;
      }
      case "folder.list":
      case "folder.create": {
        const inBox = this.boxes.boxes.find((b) => b.box === q.box && b.kind !== "host");
        if (inBox && this.offersBoxFolders && q.t === "folder.list") {
          const reply = this.listBox(q, inBox);
          if (this.heldFolders) this.heldFolders.push(() => this.emit(c, reply));
          else this.emit(c, reply);
          break;
        }
        if (!this.folders.offered) { err("not_supported"); break; }
        if (!this.boxes.boxes.some((b) => b.box === q.box && b.kind === "host")) { err("bad_request"); break; }
        const create = q.t === "folder.create" ? q : undefined;
        const made: ReturnType<MockFolders["list"]> | ReturnType<MockFolders["create"]> = q.t === "folder.create"
          ? this.folders.create(q.folder, q.name)
          : this.folders.list(q.folder, !!q.hidden, q.after, !!q.files && this.folders.browses);
        if (create && this.createLost && !("why" in made)) {
          this.createLost = false;
          setTimeout(() => { this.online(false); this.online(true); });
          break;
        }
        const reply: HubMessage = "why" in made
          ? { t: "err", re: q.id, code: folderCode[made.why] ?? "bad_request", msg: made.why, detail: { reason: "folder", ...made } }
          : "rows" in made ? { t: "folder.listed", re: q.id, ...made }
          : { t: "folder.created", re: q.id, folder: made.made };
        if (this.heldFolders) this.heldFolders.push(() => this.emit(c, reply));
        else this.emit(c, reply);
        break;
      }
      case "change.list": {
        if (!this.changes.offered) { err("not_supported"); break; }
        this.emit(c, { t: "change.listed", re: q.id, ...this.changes.list(q.box, q.agent) });
        break;
      }
      case "change.delete": {
        if (!this.changes.offered) { err("not_supported"); break; }
        if (this.deleteChange(q.box, q.change, c)) this.emit(c, { t: "ok", re: q.id });
        else err("not_found");
        break;
      }
      case "change.open": {
        if (!this.changes.offered) { err("not_supported"); break; }
        void this.changes.open(q.box, q.change, q.revision).then((at) => {
          if (at) this.emit(c, { t: "change.content", re: q.id, ...at });
          else err("not_found");
        });
        break;
      }
      case "ask.fetch": {
        if ("box" in q) {
          const asking = this.agents.find((a) => agentID(a) === agentID({ m: boxMachine(q.box), term: q.agent }));
          const questions = asking && this.boxes.whole(asking, q.dialog);
          if (!questions) err("not_found");
          else this.emit(c, { t: "ask.detail", re: q.id, dialog: q.dialog, inputSha: "", input: {}, questions,
            ...(q.dialog === "q-plan-endless" ? { truncated: { bytes: 70000, lines: 900 } } : {}) });
          break;
        }
        const a = this.agents.find((a) => a.ask?.id === q.dialog);
        const ask = a?.ask;
        if (!ask?.inputSha) { err("not_found"); break; }
        const full = ask.kind === "question" ? exactQuestionFixture : exactBashFixture;
        this.emit(c, { t: "ask.detail", re: q.id, dialog: ask.id, inputSha: ask.inputSha,
          input: full.input ?? {}, ...(full.questions ? { questions: clone(full.questions) } : {}) });
        break;
      }
      case "ask.release": {
        const a = this.agents.find((a) => a.ask?.id === q.dialog);
        if (!a?.ask?.hold) { err("not_found"); break; }
        const fallback = clone(a.ask.kind === "question" ? this.fixtures.asks.question : this.fixtures.asks.permission);
        a.ask = { ...fallback, id: `${q.dialog}_fallback`, prev: q.dialog, state: "fallback", source: "screen" };
        this.delta(a);
        this.emit(c, { t: "ok", re: q.id });
        break;
      }
      case "agent.manage": {
        if (this.nextManageFailure) {
          err(this.nextManageFailure);
          delete this.nextManageFailure;
          break;
        }
        if (!q.m || !q.term || typeof q.managed !== "boolean" || !q.managed && "by" in q) {
          err("bad_request"); break;
        }
        const agents = new Map(this.agents.map((agent) => [agentID(agent), agent]));
        const a = agents.get(agentID(q));
        if (q.managed) {
          const by = q.by;
          if (by == null) { err("manager_required"); break; }
          if (typeof by.m !== "string" || !by.m || typeof by.term !== "string" || !by.term) {
            err("bad_request"); break;
          }
          if (by.m !== q.m) { err("other_machine"); break; }
          if (by.term === q.term) { err("self"); break; }
          const manager = agents.get(agentID(by));
          // A manager and its agent share a box, or are both outside boxes.
          if (manager && manager.box?.box !== a?.box?.box) { err("other_machine"); break; }
          // A manager whose driver ended can't watch anyone until it resumes.
          if (!manager || manager.stale || manager.outcome) { err("unknown_manager"); break; }
          if (managerChainIncludes(agents, by, q)) { err("cycle"); break; }
          if (a) a.managed = { by: clone(by) };
        } else if (a) delete a.managed;
        if (a) this.delta(a);
        this.emit(c, { t: "ok", re: q.id });
        break;
      }
      case "resume": {
        c.resumed = true;
        if (q.presence) {
          c.presence = q.presence;
          c.presenceAt = this.clock;
        }
        const agents = this.agents;
        const snapshot: Extract<HubMessage, { t: "agents.snapshot" }> = {
          t: "agents.snapshot",
          epoch: this.epoch,
          v: this.version,
          machines: clone(this.fixtures.agents.machines),
          ...(this.boxes.boxes.length ? { boxes: this.boxes.boxes } : {}),
          agents,
          approvalDefaults: this.approvalDefaults,
        };
        // Deltas only while they are the smaller way to catch up.
        const owed = q.agents?.epoch === this.epoch && q.agents.v <= this.version &&
          q.agents.v >= (this.journal[0]?.v ?? this.version + 1) - 1
          ? this.journal.filter((d) => d.v > q.agents!.v) : undefined;
        if (owed && encodedBytes(owed) <= encodedBytes(snapshot)) for (const d of owed) this.emit(c, d);
        else for (const page of snapshotPages(snapshot, this.pageBytes)) this.emit(c, page);
        const version = q.chat?.since ?? this.chatVersion;
        if (this.chatVersion || q.chat) this.emit(c, { t: "chat.ready", since: version });
        for (const chat of this.chats.values()) if (chat.version > version)
          this.emit(c, { t: "chat.msg", version: chat.version, msg: chat.message });
        const after = (box: boolean, since: number) => [...this.sends.values()]
          .filter((r) => r.device === c.device && isBoxTarget(r.request.m) === box && r.state.version > since)
          .sort((a, b) => a.state.version - b.state.version);
        const rows = after(false, q.sends?.since ?? 0);
        for (const r of rows.slice(0, 500)) this.emit(c, r.state);
        if (rows.length > 500)
          this.emit(c, { t: "sends.more", since: rows[499]!.state.version });
        // Box messages aren't paged: past the limit, the latest changes win.
        if (q.boxSends)
          for (const r of after(true, q.boxSends.since).slice(-boxLimits.sends)) this.emit(c, this.wire(r));
        break;
      }
      case "file.open": {
        this.fileOpens.push({ m: q.m, path: q.path });
        if (q.fetch) this.fileFetches.push(q.path);
        const answer = () => {
          if (fileBox && (this.boxes.off || fileBoxStatus(fileBox).status !== "running")) {
            this.emit(c, { t: "file.content", re: q.id, file: { error: "box_offline" } });
            return;
          }
          const { content, ...result } = this.files.get(this.fileKey(q.path, q.m)) ?? { file: { error: "gone" as const }, content: undefined };
          const { file } = result;
          if (q.fetch && content && !file.error) {
            const { data: _, ...without } = file;
            this.emit(c, { t: "file.content", re: q.id, ...result, file: without, content: `${content}&n=${this.fileOpens.length}` });
          } else this.emit(c, { t: "file.content", re: q.id, ...result });
        };
        if (this.fileAnswers === "now") answer();
        else if (this.fileAnswers === "late") this.heldFiles.push(answer);
        break;
      }
      case "file.ticket": {
        this.fileTickets.push(q.path);
        if (q.v) this.fileVersions.push({ m: q.m, v: q.v });
        const file = this.files.get(this.fileKey(q.path, q.m));
        if (!file?.download || file.downloadTTL === undefined) err("not_found");
        else this.emit(c, { t: "file.ticket", re: q.id, download: file.download, downloadTTL: file.downloadTTL });
        break;
      }
      case "blob.query": {
        void this.attach.query(q.blobs).then((blobs) => this.emit(c, { t: "blob.states", re: q.id, blobs }));
        break;
      }
      case "blob.begin": {
        const blob = this.attach.begin(q);
        this.emit(c,{ t: "blob.ready", re: q.id, blob, put: "/v1/blob/" + blob + "?u=fixture" });
        break;
      }
      case "chat.set": {
        const a = this.agents.find((a) => a.m === q.m && a.term === q.term);
        if (!a?.chat || a.chat.state === "unavailable") { err("chat_unavailable"); break; }
        const chat = a.chat;
        const update = () => {
          a.chat = { ...chat, state: q.on ? "on" : "off", ...(q.on ? { since: this.clock } : {}) };
          this.delta(a);
        };
        this.emit(c, { t: "ok", re: q.id });
        if (this.holdChatSwitch) this.chatSwitchUpdate = update;
        else update();
        break;
      }
      case "chat.get": {
        if (q.peer) {
          const available = this.peerChatOverflow.get(`${q.peer.m}/${q.peer.key}`);
          const peerChat = Object.fromEntries(q.msgs.flatMap((id) => {
            const fact = available?.[id];
            return fact ? [[id, fact]] : [];
          }));
          this.emit(c, { t: "chat.page", re: q.id, msgs: [], more: false, peerChat });
          break;
        }
        const msgs = q.msgs.flatMap((id) => {
          const row = this.chats.get(id);
          return row ? [{ ...row.message, version: row.version }] : [];
        });
        this.emit(c, { t: "chat.page", re: q.id, msgs, more: false });
        break;
      }
      case "chat.history": {
        this.historyRequests.push(q);
        if (q.window && this.refuseHistory) {
          this.refuseHistory = false;
          err("internal");
          break;
        }
        const atTail = (m: ChatMessage) => m.dir === "out" && m.delivery.state !== "read";
        const rows = [...this.chats.values()].filter(({ message: m }) =>
          m.peer.addr === `${q.m}/${q.term}`,
        ).sort((a,b) => b.message.createdAt - a.message.createdAt || b.message.seq - a.message.seq);
        const index = q.before ? rows.findIndex(({ message }) => message.msg === q.before) : -1;
        const window = q.window;
        const scope = window?.conv ?? q.conv;
        const scoped = ({ message: m }: { message: ChatMessage }) =>
          (scope === undefined || (m.conversation ?? "") === scope) &&
          (q.tail ? atTail(m) : !(atTail(m) && q.skipTails?.includes(m.conversation ?? "")));
        const available = rows.slice(index + 1).filter(scoped);
        const timed = window && (window.fromStart || window.since !== undefined);
        const relevant = timed ? rows.filter(scoped).filter(({ message: m }) => {
          const offset = Number(m.slot?.event.split(":")[0]);
          return window.fromStart || m.createdAt >= (window.since ?? Infinity) ||
             (m.dir === "out" && (m.delivery.readAt ?? 0) >= (window.since ?? Infinity)) ||
             (m.slot?.key === window.conv && offset >= window.start && offset < window.end);
        }) : [];
        const lower = timed ? (relevant.at(-1)?.message.createdAt ?? Infinity) : -Infinity;
        const page = available.filter(({ message }) => message.createdAt >= lower);
        const limit = Math.min(q.limit || 50, this.chatHistoryLimit);
        const msgs: ChatMessage[] = [];
        let size = 2;
        const encoder = new TextEncoder();
        for (const {message, version} of page.slice(0, limit)) {
          const row = { ...message, version };
          size += encoder.encode(JSON.stringify(row)).length + 1;
          if (msgs.length && size >= (60 << 10)) break;
          msgs.push(row);
        }
        const reply = () => this.emit(c, { t: "chat.page", re: q.id, msgs, more: available.length > msgs.length,
          ...(window && msgs.length === Math.min(page.length, limit) && (!timed || page.length <= limit) ? { bounded: true } : {}) });
        if (window && this.heldWindows) this.heldWindows.push(reply);
        else reply();
        break;
      }
      case "chat.send": {
        this.chatRequests.push(q);
        if (this.refuseNextChat) {
          this.refuseNextChat = false;
          err("rate_limited");
          break;
        }
        const a = this.agents.find((a) => a.m === q.m && a.term === q.term);
        if (a?.chat?.state !== "on") { err("chat_off"); break; }
        const existing = this.chatCids.get(q.cid);
        if (existing && this.chats.has(existing)) {
          const data = this.chats.get(existing)!;
          this.emit(c, { t: "chat.msg", re: q.id, version: data.version, msg: data.message });
          break;
        }
        const msg = `msg_${(`fixture${this.chatVersion}`).padEnd(16,"a")}`;
        this.chatCids.set(q.cid,msg);
        this.chatMessage({
          msg, thread: "thr_aaaaaaaaaaaaaaaa", seq: this.chatVersion, dir: "out",
          peer: { addr: agentID(a), label: a.name }, createdAt: this.clock, body: q.body,
          attachments: [], awaitsReply: false, autoReply: false, delivery: { state: "queued", cancellable: true },
        }, c, q.id);
        this.delta(a);
        break;
      }
      case "chat.answer": {
        const row = this.chats.get(q.msg)?.message;
        if (row?.question?.state !== "open") { err("too_late"); break; }
        const answer = { to: row.msg, picks: q.picks, labels: q.picks.map((i) => row.question!.options?.[i]?.label ?? ""),
          ...(q.text ? { text: q.text } : {}), by: { device: c.device, name: "This phone" }, at: this.clock };
        this.chatMessage({ ...row, question: { ...row.question, state: "answered", answer } });
        const a = this.agents.find((a) => agentID(a) === row.peer.addr);
        if (a) { delete a.chatQuestion; this.delta(a); }
        const { question: _, ...answered } = row;
        this.chatMessage({ ...answered, msg: "msg_ffffffffffffffff", dir: "out", body: q.text || answer.labels.join(", "),
          replyTo: row.msg, answer, awaitsReply: false,
          delivery: { state: "queued", cancellable: true } }, c,q.id);
        break;
      }
      case "chat.cancel": {
        const m = this.chats.get(q.msg)?.message;
        if (!m?.delivery.cancellable) { err("too_late"); break; }
        this.chatMessage({ ...m, delivery: { state: "cancelled", cancellable: false } }, c, q.id);
        break;
      }
      case "chat.seen": {
        const a = this.agents.find((a) => a.m === q.m && a.term === q.term);
        if (a?.unreadChat) { a.unreadChat = 0; this.delta(a); }
        break;
      }
      case "presence":
        c.presence = q;
        c.presenceAt = this.clock;
        break;
      case "ping":
        c.presenceAt = this.clock;
        this.emit(c, { t: "pong", re, now: this.clock });
        break;
      case "conv.open":
      case "conv.more":
      case "conv.before": {
        this.conversationReads++;
        if (q.t === "conv.open" && this.refuseConversation) {
          err("coordinator");
          break;
        }
        const key = q.t === "conv.open" ? (q.key ?? q.parent.key) : q.key;
        const away = !isBoxTarget(q.m) && this.fixtures.agents.machines.find((m) => m.m === q.m)?.state !== "up";
        // As the hub does: it reads nothing from a machine it has no link to, but for this
        // computer's conversations that their files have (`open` in History).
        const files = away && q.m === "local"
          && this.fixtures.agents.history?.some((row) => row.m === q.m && row.key === key && row.open);
        if (away && !files) {
          err("machine_unreachable");
          break;
        }
        const identity = `${q.m}/${key}`;
        const p = this.pages.get(identity) ?? (key.split("/").length === 3 ? this.subagentPage(key) : undefined);
        if (!p) {
          err("not_found");
          break;
        }
        c.watches.add(`${q.m}/${key}`);
        if (q.t === "conv.before" && this.long?.identity === identity) {
          this.long.before(q.before, (earlier) => {
            const reply: Extract<HubMessage, { t: "conv.page" }> = { ...clone(p), ...earlier, m: q.m, t: "conv.page", re };
            delete reply.reset;
            this.emit(c, reply);
          }, (code) => err(code));
          break;
        }
        let events = p.events;
        if (q.t === "conv.more" || (q.t === "conv.open" && q.cursor)) {
          const cursor = q.cursor!;
          const n = this.cursors.get(identity)?.get(cursor) ?? NaN;
          if (Number.isFinite(n)) events = p.events.slice(n);
        }
        if (q.t === "conv.before")
          events = p.events.filter(
            (e) =>
              Number(e.id.split(":")[0]) < Number(q.before.split(":").at(-1)),
          );
        const gapTail = this.chatTailStart > 0 && key === "claude/builder" &&
          q.t === "conv.open" && !q.cursor;
        if (gapTail) events = events.filter(
          (event) => Number(event.id.split(":")[0]) >= this.chatTailStart,
        );
        const previousPrompt = events.findLast(
          (e) => e.kind === "user" && e.source === "prompt",
        )?.id;
        if (this.pageRows && !(q.t === "conv.more" || (q.t === "conv.open" && q.cursor)))
          events = events.slice(-this.pageRows);
        const start = gapTail
          ? `fixture:gen:${this.chatTailStart}`
          : this.pageRows && events.length
          ? `${p.start.split(":").slice(0, -1).join(":")}:${events[0]!.id.split(":")[0]}`
          : p.start;
        const reply: Extract<HubMessage, { t: "conv.page" }> = {
          ...clone(p),
          start,
          ...(p.startTime && q.t === "conv.before" ? { startTime: this.clock + (events[0]?.id === "5:0" ? 0 : 1) } : {}),
          fromStart: gapTail ? false : this.pageRows ? events[0]?.id === p.events[0]?.id : p.fromStart,
          ...((this.chatTailStart || this.pageRows) && q.t === "conv.before" && key === "claude/builder"
            ? { cursor: `cursor:fixture:gen:pv:${q.before.split(":").at(-1)}:anchor` }
            : {}),
          m: q.m,
          t: "conv.page",
          re,
          // Read from a file, the session may still run: the hub can't tell (api.md).
          ...(files ? { liveness: { state: "none" as const, reason: "unwatched" } } : {}),
          events: clone(events),
          previousPrompt:
            q.t === "conv.open" &&
            !q.cursor &&
            !events.some((e) => e.kind === "user" && e.source === "prompt")
              ? previousPrompt
              : undefined,
        };
        const omitted = this.peerChatOverflow.get(identity);
        if (q.t === "conv.open" && omitted) {
          this.emit(c, { t: "chat.peerRefs", m: q.m, key, forCursor: reply.cursor,
            forRequest: re, msgs: Object.keys(omitted) });
        }
        // An earlier page is read from a file: it comes in a task of its own, never before the
        // app has drawn the last one.
        if (q.t === "conv.before") setTimeout(() => this.emit(c, reply), 0);
        else this.emit(c, reply);
        break;
      }
      case "conv.close":
        c.watches.delete(`${q.m}/${q.key}`);
        break;
      case "conv.fetch": {
        const value = this.fixtures.fetch[q.handle];
        if (
          !this.pages.has(`${q.m}/${q.key}`) ||
          !value ||
          value.key !== q.key
        ) {
          err("not_found");
          break;
        }
        if (value.diff) {
          this.emit(c, { t: "conv.text", re, diff: clone(value.diff) });
          break;
        }
        const bytes = new TextEncoder().encode(value.text);
        let offset = q.offset ?? 0;
        if (offset < 0 || offset > bytes.length) {
          err("bad_request");
          break;
        }
        while (offset < bytes.length && (bytes[offset]! & 0xc0) === 0x80)
          offset++;
        const limit = q.limit && q.limit > 0 ? Math.min(q.limit, 20480) : 20480;
        let end = Math.min(offset + limit, bytes.length);
        while (
          end > offset &&
          end < bytes.length &&
          (bytes[end]! & 0xc0) === 0x80
        )
          end--;
        if (end === offset && offset < bytes.length) {
          err("bad_request");
          break;
        }
        this.emit(c, {
          t: "conv.text",
          re,
          text: new TextDecoder().decode(bytes.slice(offset, end)),
          offset,
          total: bytes.length,
        });
        break;
      }
      case "screen.view":
        if (q.on) {
          c.screens.add(agentID(q));
          this.frame(c, q.m, q.term);
        } else c.screens.delete(agentID(q));
        break;
      case "screen.refresh":
        this.frame(c, q.m, q.term, re);
        break;
      case "send":
        this.accept(c, q);
        break;
      case "send.query":
        for (const rid of q.rids) {
          const r = this.sends.get(`${c.device}/${rid}`);
          this.emit(
            c,
            r
              ? this.wire(r, re)
              : {
                  t: isBoxRid(rid) ? "box.send.state" : "send.state",
                  re,
                  rid,
                  state: "none",
                  version: 0,
                  at: this.clock,
                },
          );
        }
        break;
      case "send.cancel": {
        const r = this.sends.get(`${c.device}/${q.rid}`);
        if (!r) {
          err("not_found");
          break;
        }
        if (isBoxTarget(r.request.m) && r.state.state === "done" && r.state.outcome === "cancelled") {
          this.emit(c, this.wire(r, re));
          break;
        }
        if (r.state.state !== "queued" && r.state.state !== "accepted") {
          err("too_late");
          break;
        }
        r.connection = c;
        this.finish(r, "cancelled", undefined, undefined, re);
        this.release();
        break;
      }
      case "rules.get":
        this.emit(c, { t: "rules", re, rules: { ...this.rules } });
        break;
      case "rules.set":
        Object.assign(this.rules, q.rules);
        this.emit(c, { t: "rules", re, rules: { ...this.rules } });
        break;
      case "devices.list":
        this.emit(c, {
          t: "devices",
          re,
          devices: [
            {
              id: c.device,
              name: "This phone",
              createdAt: this.clock,
              lastSeenAt: this.clock,
              current: true,
            },
          ],
        });
        break;
      case "send.verify": {
        const sent = this.sends.get(`${c.device}/${q.rid}`);
        if (sent && isBoxTarget(sent.request.m)) err("not_supported");
        else this.emit(c, { t: "ok", re });
        break;
      }
      case "history.query": {
        const words = q.q?.toLowerCase() ?? "";
        const seen = this.fixtures.agents.history ?? [];
        // An agent taken off the list has a row, but where its conversation has one.
        const removed: HistoryRow[] = this.agents.filter((a) => a.removed && !(a.conv && seen.some((r) => r.m === a.m && r.key === a.conv!.key)))
          .map((a) => {
            const began = a.driver?.startedAt ?? 0, at = Math.max(a.since ?? 0, began);
            return { m: a.m, term: a.term, key: a.conv?.key ?? "", kind: a.kind, label: a.name, ...(a.cwd ? { cwd: a.cwd } : {}),
              firstSeenAt: began, lastSeenAt: at, endedAt: at, live: false, open: !!a.conv };
          });
        // As the hub orders them, and goes on strictly after the place of a page's last row.
        type Place = Pick<HistoryRow, "lastSeenAt" | "m" | "key" | "term">;
        const text = (a: string, b: string) => a < b ? -1 : a > b ? 1 : 0;
        const order = (a: Place, b: Place) => b.lastSeenAt - a.lastSeenAt || text(a.m, b.m) || text(a.key, b.key) || text(a.term, b.term);
        const before = q.before ? JSON.parse(q.before) as Place : undefined;
        const all = [...seen, ...removed]
          .filter((r) => (!q.m || r.m === q.m)
            && `${r.label ?? ""} ${r.title ?? ""} ${r.cwd ?? ""} ${r.key}`.toLowerCase().includes(words))
          .sort(order)
          .filter((r) => !before || order(r, before) > 0);
        const limit = Math.min(q.limit ?? 50, 50), rows = all.slice(0, limit), last = rows.at(-1);
        const next = all.length > limit && last ? JSON.stringify({ lastSeenAt: last.lastSeenAt, m: last.m, key: last.key, term: last.term }) : "";
        this.emit(c, { t: "history.page", re, rows, next });
        break;
      }
      case "history.summaries":
        this.emit(c, {
          t: "history.summaries",
          re,
          items: q.items.map((x) => ({ ...x, state: "missing" })),
        });
        break;
      default:
        this.emit(c, { t: "ok", re });
    }
  }
  private frame(c: MockTransport, m: string, term: string, re?: string) {
    const frame = clone(
      this.fixtures.screens.find((f) => f.m === m && f.term === term) ??
        this.fixtures.screens[0]!,
    );
    frame.dialogExact =
      this.agents.find((a) => a.m === m && a.term === term)?.ask?.exact ?? "";
    this.emit(c, {
      ...frame,
      t: "screen.frame",
      m,
      term,
      ...(re ? { re } : {}),
    });
  }
  private publish(r: RecordSend, re?: string) {
    if (this.holdAskOutcomes && r.request.kind === "ask" && r.state.state === "done") return;
    for (const c of this.clients)
      if (c.device === r.device && (c.resumed || (re && c === r.connection)))
        this.emit(c, this.wire(r, c === r.connection ? re : undefined));
  }
  /** What the client is told: a box message has a message and a stream of its own. */
  private wire(r: RecordSend, re?: string): SendState | BoxSendState {
    const state = isBoxTarget(r.request.m)
      ? { ...r.state, t: "box.send.state", ...(r.receipt ? { receipt: r.receipt } : {}),
        ...(r.promptUid ? { promptUid: r.promptUid } : {}) } as BoxSendState
      : r.state;
    // Who was first, and the run that holds a message which asked for a resume, are only in the
    // reply to the post.
    const run = (r.request as { resume?: true }).resume && (r.request.aim as { run: string }).run;
    return { ...state, ...(re ? { re, ...(r.by ? { by: r.by } : {}), ...(run ? { run } : {}) } : {}) };
  }
  private transition(r: RecordSend, state: SendState, re = r.reply) {
    delete r.reply;
    r.state = { ...state, version: ++this.sendVersion, at: this.clock };
    this.publish(r, re);
    this.countQueue(r.request);
  }
  private finish(
    r: RecordSend,
    outcome: "delivered" | "refused" | "expired" | "cancelled" | "unconfirmed" | "unknown" | "failed",
    reason?: Reason,
    detail?: SendDetail,
    re?: string,
  ) {
    this.transition(
      r,
      {
        t: "send.state",
        rid: r.request.rid,
        ...address(r.request),
        kind: r.request.kind,
        ...(r.state.promptId ? { promptId: r.state.promptId } : {}),
        version: 0,
        at: this.clock,
        state: "done",
        outcome,
        ...(reason ? { reason } : {}),
        ...(detail ? { detail } : {}),
      },
      re,
    );
  }
  private countQueue(q: { m: string; term: string }) {
    const a = this.agents.find((a) => agentID(a) === agentID(q));
    if (!a) return;
    const n = [...this.sends.values()].filter(
      (r) => agentID(r.request) === agentID(q) && r.state.state !== "done" &&
        !(isBoxTarget(r.request.m) && r.request.kind === "ask"),
    ).length;
    if (n !== a.queued) {
      a.queued = n;
      this.delta(a);
    }
    const queue = [...this.sends.values()].filter(
      (r) => agentID(r.request) === agentID(q) && r.state.state === "queued",
    );
    queue.forEach((r, i) => {
      if (r.state.state === "queued" && r.state.queuePos !== i + 1) {
        r.state = { ...r.state, queuePos: i + 1, version: ++this.sendVersion };
        this.publish(r);
      }
    });
  }
  private accept(c: MockTransport, q: Send) {
    const key = `${c.device}/${q.rid}`;
    const sig = canonical({
      m: q.m,
      term: q.term,
      kind: q.kind,
      aim: q.aim,
      payload: q.payload,
    });
    const old = this.sends.get(key);
    if (old) {
      if (old.canonical !== sig)
        this.emit(c, {
          t: "err",
          re: q.id,
          code: "rid_conflict",
          msg: "Request id reused with different input",
        });
      else this.emit(c, this.wire(old, q.id));
      return;
    }
    const invalid =
      "text" in q.payload &&
      (/[\x00-\x08\x0b-\x1f\x7f]/.test(q.payload.text) ||
        (q.kind === "raw" && q.payload.text.includes("\n")) ||
        (q.kind === "ask" && !isBoxTarget(q.m) && (q.payload.text !== q.payload.text.trim() || /[\r\n]/.test(q.payload.text))));
    if (
      invalid ||
      // Only a box agent's Interrupt names a turn.
      !isBoxTarget(q.m) && ("turn" in q.aim || "blocks" in q.payload) ||
      !isBoxTarget(q.m) && (q.rid.length < 8 || q.rid.length > 64) ||
      (q.kind === "keys" &&
        (q.payload.count < 1 ||
          q.payload.count > 20 ||
          (q.payload.count > 1 &&
            (q.payload.keys.length !== 1 ||
              !["Up", "Down", "Left", "Right"].includes(q.payload.keys[0]!)))))
    ) {
      this.emit(c, {
        t: "err",
        re: q.id,
        code: "bad_request",
        msg: "Invalid send",
      });
      return;
    }
    const r: RecordSend = {
      device: c.device,
      connection: c,
      request: clone(q),
      canonical: sig,
      acceptedAt: this.clock,
      state: {
        t: "send.state",
        rid: q.rid,
        ...address(q),
        kind: q.kind,
        state: "accepted",
        version: 0,
        at: this.clock,
      },
    };
    this.sends.set(key, r);
    // A box send has no accepted state: its first one answers the request.
    if (isBoxTarget(q.m)) {
      r.reply = q.id;
      if (q.kind === "text") r.promptUid = `u${q.rid.slice(1, 17)}`;
    } else this.transition(r, r.state, q.id);
    // Of a box's `ask` only an answer to a question is one: it names the run and the question.
    const answer = q.kind === "ask" && "run" in q.aim && "question" in q.aim;
    if (isBoxTarget(q.m) && q.kind !== "text" && q.kind !== "interrupt" && !answer) {
      this.finish(r, "refused", "not_supported");
      return;
    }
    if (
      q.heldMs > (q.kind === "ask" ? 5 : 30) * 60000 &&
      (q.kind === "text" || q.kind === "raw" || q.kind === "ask")
    ) {
      this.finish(r, "expired", "held_too_long");
      return;
    }
    if (q.kind === "keys" && q.heldMs > 0) {
      this.finish(r, "refused", "screen_changed");
      return;
    }
    if (
      "text" in q.payload &&
      new TextEncoder().encode(q.payload.text).length > 16384
    ) {
      this.finish(r, "refused", "too_large");
      return;
    }
    // Box sends are counted apart, before anything is saved.
    const open = [...this.sends.values()].filter(
      (s) => s !== r && s.state.state !== "done" && isBoxTarget(s.request.m) === isBoxTarget(q.m),
    );
    if (
      open.filter((s) => agentID(s.request) === agentID(q)).length >= 8 ||
      open.filter((s) => s.device === c.device).length >= 32 ||
      open.reduce(
        (n, s) =>
          n +
          ("text" in s.request.payload
            ? new TextEncoder().encode(s.request.payload.text).length
            : 0),
        0,
      ) +
        ("text" in q.payload
          ? new TextEncoder().encode(q.payload.text).length
          : 0) >
        4 * 1024 * 1024
    ) {
      this.finish(r, "refused", "queue_full");
      return;
    }
    this.decide(r);
  }
  /** A box agent's prompts and Interrupts. No screen, dialog or other writer to weigh. */
  private decideBox(r: RecordSend, releasing: boolean) {
    const q = r.request;
    const a = this.agents.find((a) => agentID(a) === agentID(q));
    if (!a) {
      this.finish(r, "refused", "agent_gone");
      return;
    }
    const refusal = this.boxes.refusal(a, q);
    if (refusal) {
      // A held prompt stays held while its box recovers.
      if (!releasing || refusal !== "box_unavailable")
        this.finish(r, "refused", this.boxes.unwritten(a, q) ? "not_written" : refusal);
      return;
    }
    if (q.kind === "ask") {
      this.answerBox(r, a);
      return;
    }
    if (q.kind === "text" && a.kind === "codex") {
      // As the hub does it before the message goes.
      const why = /^\/sweep(\s|$)/.test(q.payload.text) ? "skill_gone" : /^\/compact\s+\S/.test(q.payload.text) ? "takes_no_words" : undefined;
      if (why) {
        this.finish(r, "refused", why);
        return;
      }
    }
    // Attachments need a capable receiver.
    const blocks = q.kind === "text" && "blocks" in q.payload ? (q.payload.blocks as PromptBlock[]) : undefined;
    if (blocks && !(this.attach.limits && this.boxes.boxes.some((b) => b.box === a.box?.box && (b.kind === "host" || b.filesIn)))) {
      this.finish(r, "refused", "not_supported");
      return;
    }
    const files = blocks && this.attach.take(blocks);
    if (typeof files === "string") {
      this.finish(r, "refused", files);
      return;
    }
    const comments = q.kind === "text" && "comments" in q.payload ? (q.payload.comments as LineComment[]) : undefined;
    if (comments) {
      if (!this.comments) {
        this.finish(r, "refused", "not_supported");
        return;
      }
      const size = (text: string) => new TextEncoder().encode(text).length;
      const bytes = comments.reduce((n, c) => n + size(c.path + c.lines.join("") + c.text + (c.selection?.text ?? "")), size((q.payload as { text: string }).text));
      if (comments.length > this.comments.count || bytes > this.comments.bytes) {
        this.finish(r, "refused", "too_large");
        return;
      }
    }
    if (q.kind === "text") {
      const behind = !releasing && [...this.sends.values()].some(
        (s) => s !== r && s.state.state === "queued" && agentID(s.request) === agentID(q));
      // Held too while another program has the session.
      if (behind || a.status === "working" || a.status === "blocked" || a.driver?.state === "starting" || a.driver?.state === "initializing" || a.elsewhere && a.elsewhere.state !== "both") {
        r.queuedCompletion ??= a.completionSeq;
        this.transition(r, { ...r.state, state: "queued", queuePos: 1 });
        return;
      }
      if (a.status === "unknown") {
        this.finish(r, "refused", "status_unknown");
        return;
      }
    }
    this.transition(r, { ...r.state, state: "sending" });
    const fate = this.boxes.fate();
    // The turn has ended, or took an Interrupt just before, and the app hasn't heard yet.
    if (fate === "turn_ending") {
      this.finish(r, "refused", "turn_changed");
      return;
    }
    // No receipt yet: it stays `sending` until its run ends.
    if (fate === "unacknowledged") return;
    if (fate && fate !== "waiting") {
      if (fate === "harness_refused") r.receipt = ["refused"];
      if (fate === "not_written") this.finish(r, "refused", "not_written");
      else this.finish(r, fate === "write_unknown" ? "unknown" : "failed");
      return;
    }
    r.receipt = fate ? ["acknowledged"] : ["acknowledged", "started"];
    if (q.kind === "text") {
      // Codex's conversation has nothing of a compact until it's done.
      const alone = a.kind === "codex" ? /^\/(compact|review)(\s|$)/.exec(q.payload.text)?.[1] : undefined;
      if (alone) a.turnAlone = true;
      if (alone !== "compact")
        this.append(q.m, a.conv!.key, q.payload.text, r.device, true, r.promptUid, undefined, files, comments);
      this.finish(r, "delivered");
      a.turn = this.boxes.openTurn(a);
      this.setStatus(q.m, q.term, "working");
    } else {
      this.finish(r, "delivered");
      delete a.turn;
      delete a.turnAlone;
      // The turn's end takes its open questions with it.
      delete a.questions;
      delete a.moreQuestions;
      this.setStatus(q.m, q.term, "idle");
    }
    this.afterDelivery?.(a, q);
  }
  private answerBox(r: RecordSend, a: Agent) {
    const { question } = r.request.aim as { question: string };
    const refused = this.boxes.answer(a, question);
    if (refused) {
      if (refused.by) r.by = refused.by;
      this.finish(r, "refused", refused.reason);
      return;
    }
    this.transition(r, { ...r.state, state: "sending" });
    const fate = this.boxes.fate();
    if (fate === "unacknowledged") return;
    // Nothing of it was written, so the question takes another.
    if (fate === "not_written") {
      this.finish(r, "refused", "not_written");
      return;
    }
    if (!fate || fate === "waiting") r.receipt = ["acknowledged", "started"];
    this.finish(r, fate === "write_unknown" ? "unknown" : fate && fate !== "waiting" ? "failed" : "delivered");
    // Only an approval ends plan mode.
    if ((!fate || fate === "waiting") && "approve" in (r.request.payload as object))
      delete a.mode;
    this.boxes.answered(a, question);
  }
  private decide(r: RecordSend, releasing = false) {
    const q = r.request;
    if (isBoxTarget(q.m)) {
      this.decideBox(r, releasing);
      return;
    }
    const a = this.agents.find((a) => agentID(a) === agentID(q));
    const refuse = (reason: Reason, detail?: SendDetail) =>
      this.finish(r, "refused", reason, detail);
    if (this.inputFailureReason && (q.kind === "keys" || q.kind === "interrupt")) {
      refuse(this.inputFailureReason); return;
    }
    if (!a) {
      refuse("agent_gone");
      return;
    }
    if (a.stale) {
      refuse("machine_unreachable");
      return;
    }
    if (q.kind === "text" || q.kind === "interrupt") {
      if (!a.conv && (q.kind === "text" || q.aim.conv)) {
        refuse("no_session");
        return;
      }
      if (q.aim.conv && q.aim.conv !== a.conv?.key) {
        refuse("session_changed", { key: a.conv?.key ?? "" });
        return;
      }
    }
    if (q.kind === "text") {
      if (
        a.status === "blocked" &&
        (q.aim.confirmMoved || q.aim.dialog !== a.ask?.id)
      ) {
        refuse("dialog_open", { dialog: a.ask?.id ?? "" });
        return;
      }
      const queue = [...this.sends.values()].some(
        (s) =>
          s !== r &&
          s.state.state === "queued" &&
          agentID(s.request) === agentID(q),
      );
      if (
        a.status === "working" ||
        a.status === "blocked" ||
        (!releasing && (queue || this.awaitsWorking.has(agentID(q))))
      ) {
        r.queuedCompletion ??= a.completionSeq;
        this.transition(r, { ...r.state, state: "queued", queuePos: 1 });
        return;
      }
      if (a.status === "unknown") {
        refuse("status_unknown");
        return;
      }
      const prompts = this.prompts.get(`${q.m}/${q.aim.conv}`) ?? [];
      const index =
        q.aim.lastPrompt === null
          ? -1
          : prompts.findIndex((p) => p.id === q.aim.lastPrompt);
      const foreign = prompts
        .slice(index + 1)
        .filter((p) => p.device !== r.device);
      if (foreign.length && !q.aim.confirmMoved) {
        refuse("conversation_moved", {
          prompts: foreign.length,
          from: [
            ...new Set(
              foreign.map((p) =>
                p.device === "dev_laptop" ? "Work laptop" : "terminal",
              ),
            ),
          ],
          latest: prompts.at(-1)!.id,
        });
        return;
      }
    }
    if ((q.kind === "ask" || q.kind === "keys") && "dialog" in q.aim) {
      if (q.kind === "ask" && this.spent.has(q.aim.dialog)) {
        refuse("dialog_gone", this.spent.get(q.aim.dialog));
        return;
      }
      if (!a.ask || a.ask.state === "unknown") {
        refuse("dialog_gone", this.spent.get(q.aim.dialog));
        return;
      }
      if (a.ask.id !== q.aim.dialog) {
        refuse("dialog_changed", { dialog: a.ask.id });
        return;
      }
      if (q.kind === "ask") {
        if (q.aim.inputSha !== a.ask.inputSha || !a.ask.hold && q.aim.hash !== a.ask.hash) {
          refuse("dialog_changed", { dialog: a.ask.id });
          return;
        }
        const option = q.payload.answers && a.ask.tool?.kind === "question"
          ? { n: "", label: "your answers", needsText: false, clipped: false }
          : a.ask.options.find((o) => o.n === q.payload.option);
        if (!option || !!option.needsText !== (q.payload.text !== undefined) || option.needsText && (!a.capabilities?.typedAnswers || a.ask.kind !== "question" || !a.ask.parsed)
          || q.payload.answers?.some((answer) => answer.text !== undefined) && !a.capabilities?.typedAnswers) {
          refuse("not_supported");
          return;
        }
        if (option.needsText && option.clipped) { refuse("answer_field_busy"); return; }
        if (option.needsText) {
          const text = q.payload.text!;
          if (!text.trim() || /[\x00-\x08\x0b-\x1f\x7f]/.test(text)) { refuse("not_supported"); return; }
          if (new TextEncoder().encode(text).length > 16384) { refuse("too_large"); return; }
          // The mock typed-field TUI has a deterministic 60-column viewport.
          if (!answerVisible(text, 60)) { refuse("answer_not_visible"); return; }
          if (this.answerFailure) {
            const reason = this.answerFailure;
            if (reason === "answer_not_cleared" || reason === "answer_not_echoed" || reason === "answer_not_settled") {
              this.spent.set(a.ask.id, { by: "This phone", at: this.clock });
              this.finish(r, "unconfirmed", reason);
            } else refuse(reason);
            return;
          }
        }
        if (this.answerLost) {
          this.answerLost = false;
          this.finish(r, "unknown");
          return;
        }
        const ask = a.ask;
        if (this.spent.has(ask.id)) {
          refuse("dialog_gone", this.spent.get(ask.id));
          return;
        }
        this.spent.set(ask.id, {
          by: r.device === "dev_laptop" ? "Work laptop" : "This phone",
          at: this.clock,
        });
        delete a.ask;
        a.answered = {
          dialog: ask.id,
          by: r.device === "dev_laptop" ? "Work laptop" : "This phone",
          label: option.needsText ? "" : option.label,
          ...(option.needsText ? { typed: true } : {}),
          at: this.clock,
        };
        a.status = "working";
        if (ask.multi && ask.multi[0] < ask.multi[1]) {
          a.ask = { ...clone(ask), id: `${ask.id}_next`, hash: ask.hash.split("").reverse().join(""), multi: [ask.multi[0] + 1, ask.multi[1]] };
          a.status = "blocked";
        }
        this.delta(a);
      } else if ("exact" in q.aim && q.aim.exact !== a.ask.exact) {
        refuse("screen_changed");
        return;
      }
    }
    if (q.kind === "raw" || (q.kind === "keys" && "stable" in q.aim)) {
      if (a.ask) {
        refuse("dialog_open", { dialog: a.ask.id });
        return;
      }
      if (
        "stable" in q.aim &&
        q.aim.stable !==
          (
            this.fixtures.screens.find(
              (f) => f.m === q.m && f.term === q.term,
            ) ?? this.fixtures.screens[0]!
          ).stable
      ) {
        refuse("screen_changed");
        return;
      }
    }
    this.transition(r, { ...r.state, state: "sending" });
    if (q.kind === "text") {
      const promptId = this.append(q.m, q.aim.conv, q.payload.text, r.device);
      this.awaitsWorking.set(agentID(q), this.clock);
      r.state = { ...r.state, promptId };
      this.finish(r, "delivered");
    } else this.finish(r, "delivered");
    this.afterDelivery?.(a, q);
  }
  private release() {
    for (const a of this.agents) {
      const id = agentID(a);
      if (!["idle", "done"].includes(a.status)) continue;
      const wait = this.awaitsWorking.get(id);
      if (wait !== undefined) {
        if (this.clock - wait < 10000) continue;
        this.awaitsWorking.delete(id);
      }
      const queue = [...this.sends.values()].filter(
        (r) => r.state.state === "queued" && agentID(r.request) === id,
      );
      for (const r of queue) {
        if (
          a.completionSeq <= (r.queuedCompletion ?? a.completionSeq) &&
          this.clock - (this.settled.get(id) ?? this.clock) < 2000
        )
          break;
        this.decide(r, true);
        if (this.awaitsWorking.has(id)) break;
      }
    }
  }
}

export class MockTransport implements Transport {
  private listeners = new Set<Listener>();
  private connections = new Set<(online: boolean) => void>();
  online = true;
  authenticated = false;
  resumed = false;
  presence: Presence | undefined;
  presenceAt = 0;
  watches = new Set<string>();
  screens = new Set<string>();
  private hub: MockHub;
  readonly device: string;
  /** Why the hub closed the socket, when it did. */
  closed: CloseCode | undefined;
  constructor(hub: MockHub, device: string) {
    this.hub = hub;
    this.device = device;
  }
  subscribe(fn: Listener) {
    this.listeners.add(fn);
    return () => {
      this.listeners.delete(fn);
    };
  }
  onConnection(fn: (online: boolean) => void) {
    this.connections.add(fn);
    return () => {
      this.connections.delete(fn);
    };
  }
  /** Which hub process this socket is to. */
  life = 0;
  emit(m: HubMessage) {
    const life = this.life;
    if (this.online)
      queueMicrotask(() => {
        if (this.online && life === this.life) for (const fn of this.listeners) fn(m);
      });
  }
  connect() {
    this.online = true;
    for (const fn of this.connections) fn(true);
    this.hub.connected(this);
  }
  send(q: ClientMessage) {
    if (!this.online) throw Error("offline");
    this.hub.request(this, clone(q));
  }
  setOnline(value: boolean) {
    if (this.online === value) return;
    this.online = value;
    this.authenticated = false;
    this.resumed = false;
    this.presence = undefined;
    this.watches.clear();
    this.screens.clear();
    for (const fn of this.connections) fn(value);
    if (value) this.hub.connected(this);
  }
  close() {
    this.setOnline(false);
    this.hub.disconnect(this);
    this.listeners.clear();
    this.connections.clear();
  }
}

export async function loadFixtures(long = false): Promise<Fixtures> {
  const read = async (name: string) => {
    const r = await fetch(`/fixtures/${name}.json`);
    if (!r.ok) throw Error(`Fixture ${name}: ${r.status}`);
    return r.json() as Promise<unknown>;
  };
  const [agents, claude, codex, asks, screens, fetchData, longPage] =
    await Promise.all([
      read("agents"),
      read("claude"),
      read("codex"),
      read("asks"),
      read("screens"),
      read("fetch"),
      long ? read("long") : Promise.resolve(undefined),
    ]);
  return {
    agents,
    claude,
    codex,
    asks,
    screens,
    fetch: fetchData,
    ...(longPage ? { long: longPage } : {}),
  } as Fixtures;
}
/** Many ordinary turns plus tool-heavy turns like a real long Claude session. */
export function scrollConversation(page: Page, growing = false): Page {
  const events: TranscriptEvent[] = [];
  type NewEvent<T = TranscriptEvent> = T extends TranscriptEvent
    ? Omit<T, "id">
    : never;
  const add = (event: NewEvent) =>
    events.push({ ...event, id: `${events.length + 1}:0` } as TranscriptEvent);
  const turnCount = growing ? 12 : 28;
  for (let turn = 0; turn < turnCount; turn++) {
    add({
      kind: "user",
      source: "prompt",
      text: `Review module ${turn} and explain the changes.`,
    });
    add({
      kind: "thinking",
      text: "Check the implementation, callers and boundary cases first.",
    });
    const current = growing && turn === turnCount - 1;
    if (current)
      add({
        kind: "text",
        text:
          "Reviewing the current turn.\n\n" +
          "The agent is still checking modules and streaming its findings. ".repeat(
            100,
          ),
      });
    const calls = current ? 240 : turn % 4 === 0 ? 100 + (turn % 3) * 100 : 2;
    for (let call = 0; call < calls; call++) {
      const callId = `scroll-${turn}-${call}`;
      add({
        kind: "call",
        callId,
        tool: "read",
        name: "Read",
        title: `module-${turn}/file-${call}.ts`,
        path: `module-${turn}/file-${call}.ts`,
      });
      add({
        kind: "result",
        callId,
        status: "ok",
        text: "export function checked(value: number) {\n  return value > 0;\n}\n".repeat(
          5,
        ),
        lines: 15,
      });
    }
    if (!current)
      add({
        kind: "text",
        text:
          `Module ${turn} review\n\n` +
          Array.from(
            { length: 4 },
            (_, paragraph) =>
              `Finding ${paragraph + 1}: ` +
              "The implementation preserves event identity while the surrounding layout changes. Callers must retain their position through updates and loading earlier history. ".repeat(
                2,
              ),
          ).join("\n\n"),
      });
  }
  return {
    ...page,
    events,
    fromStart: true,
    start: "1:0",
    cursor: `scroll:${events.length}`,
  };
}

type ChatReplayBounds = { start: number; since?: number; storedOnly?: boolean };
/** `box.send.state` holds pushes alone, so a reply can overtake them as it can on the hub. */
type HeldChatReply = "conv.page" | "chat.page" | "chat.msg" | "box.send.state";

type JoinedMessage = Pick<Extract<TranscriptEvent, { kind: "user" }>, "uid" | "text" | "from">;

export interface MockControl {
  failNextBox(failure: BoxFailure): void;
  pageSnapshots(bytes: number): void;
  restartHub(): void;
  boxesOff(why: string): void;
  setMachine(m: string, state: "up" | "connecting" | "down"): void;
  restartEmpty(): void;
  listAgain(): void;
  /** Changes a listed agent's record, as from elsewhere. */
  patchAgent(m: string, term: string, patch: Partial<Agent>): void;
  recoverBoxes(): void;
  setFile(path: string, file: FileContents, download?: string, downloadTTL?: number, content?: string, machine?: string): void;
  answerFiles(when: "now" | "late" | "never"): void;
  setFetch(handle: string, key: string, text: string): void;
  startFreshConversation(kind: "claude" | "codex", prompt: string): void;
  chatReadiness(stage: "connecting" | "unrefreshed" | "ready"): void;
  setChatIdleWake(idleWake: boolean): void;
  failNextChat(): void;
  holdChatSwitchUpdates(hold: boolean): void;
  holdPageReplies(type: HeldChatReply, hold: boolean): void;
  failNextHistory(): void;
  holdHistoryWindows(hold: boolean): void;
  advanceChatTail(): void;
  appendChat(message: ChatMessage): void;
  replayChatTranscript(events: TranscriptEvent[], messages: ChatMessage[], bounds?: ChatReplayBounds): void;
  appendChatEvents(events: TranscriptEvent[]): void;
  growTurn(m: string, key: string): void;
  append(m: string, key: string, text: string, from?: Extract<TranscriptEvent, { kind: "user" }>["from"]): void;
  appendEvents(m: string, key: string, events: TranscriptEvent[]): void;
  appendJoined(m: string, key: string, messages: JoinedMessage[]): void;
  resetPage(m: string, key: string, reset?: { reason: string; joins?: true }): void;
  /** Changes how the long conversation of the "long-host" scenario answers. */
  setLong(control: LongControl): void;
  inputFailure(reason?: Reason): void;
  failNextManage(code: ErrorCode): void;
  setStatus(m: string, term: string, status: Status): void;
  setConversation(m: string, term: string, key: string, liveness?: "live" | "exited" | "missing"): void;
  removeAgent(m: string, term: string): void;
  holdSendRequests(hold: boolean): void;
  rejectHeldSend(text: string): boolean;
  errorFor(re: string): void;
  patchAsk(update: Partial<Ask> | null, m?: string, term?: string): void;
  online(value: boolean): void;
  advance(): void;
  refuseWaiting(): void;
  refuseAnswers(reason: Reason): void;
  tick(ms: number): void;
  stalePrompt(): void;
  replaceAsk(): void;
  raceAsk(): void;
  typedAnswerFailure(reason?: Reason): void;
  loseNextAnswer(): void;
  holdAskResults(hold: boolean): void;
  inspect(): ReturnType<MockHub["inspect"]>;
  /** Sends agents and boxes exactly as given: what a newer hub than the app might say. */
  upsert(agents: object[], boxes: object[]): void;
  /** Changes what the hub reports of the harnesses, and reconnects. */
  offerHarnesses(harnesses: object[]): void;
  /** Box requests wait, unanswered and undone, until let go. */
  holdBoxRequests(hold: boolean): void;
  /** What the next welcome offers for files; false as from a hub that takes none. */
  offerAttach(limits: Partial<AttachLimits> | false): void;
  /** What the next welcome offers for comments; false as from a hub that takes none. */
  offerComments(limits: CommentLimits | false): void;
  /** The hub no longer has what was uploaded. */
  loseBlobs(): void;
  /** An agent of `box` presents a change. */
  presentChange(box: string, presented: Presented): ReturnType<MockChanges["present"]>;
  /** As another device would. */
  deleteChange(box: string, change: string): void;
  /** Whether the next welcome says that the hub takes agents off the list. */
  offerRemove(offered: boolean): void;
  /** Whether the next welcome says that a send resumes. */
  offerSendResumes(offered: boolean): void;
  /** Whether the next welcome says that box agents present changes too. */
  offerBoxChanges(offered: boolean): void;
  /** Whether the next welcome says that the hub does changes. */
  offerChanges(offered: boolean): void;
  /** Whether the next welcome says that the hub lists and creates folders. */
  offerFolders(offered: boolean): void;
  /** Whether the next welcome says that the hub lists files too. */
  offerBrowse(offered: boolean): void;
  /** Whether the next welcome says that the hub lists boxes' folders too. */
  offerBoxFolders(offered: boolean): void;
  /** Another box, which the hub has from now on: `upsert` alone only tells the app. */
  addBox(box: Box): void;
  /** And an agent of one, with an empty conversation. */
  addAgent(agent: Agent): void;
  /** What a box has. */
  setBoxFolders(box: string, has: Folders): void;
  /** The next request about a box's folder is refused with this. */
  refuseBoxFolder(box: string, refusal: FolderRefusal): void;
  /** What the hub answers for a box's folders while it lists the box as running: that it's from
   * before noclip could list them, or isn't open yet. Without it, they're listed. `later`: only
   * for rows after some. */
  boxUnlisted(box: string, as?: "restart" | "recovering", later?: boolean): void;
  /** Whether the next welcome says that the hub mounts folders into boxes. */
  offerBindMounts(offered: boolean): void;
  /** The next request that names a folder to mount is refused with this. */
  refuseMount(why: Parameters<MockBoxes["refuseMount"]>[0]): void;
  /** What the host has. */
  setFolders(has: Folders): void;
  /** Rows to a page of `folder.listed`. */
  folderPage(rows: number): void;
  /** The next request about a folder is refused with this. */
  refuseFolder(refusal: FolderRefusal): void;
  holdFolders(hold: boolean): void;
  loseFolderCreate(): void;
  /** `change.list` has room for this many of a change's revisions, the newest. */
  listFits(revisions: number): void;
  /** Changes a box agent as the hub would on seeing something. */
  patchBox(id: string, patch: Partial<Box>): void;
  boxScene(term: string, change: Partial<Agent>): void;
  /** What the file of a subagent of this computer's has; without events there is none. */
  setSubagent(key: string, events?: TranscriptEvent[], subagent?: SubagentInfo, cleared?: Cleared): void;
  clear(term: string): void;
  /** What `elsewhere.fetch` answers: null where the hub can't give the words. */
  terminalSaid(said: MockBoxes["said"]): void;
}
declare global {
  interface Window {
    __mockHub?: MockControl;
  }
}
const exactBashFixture: Pick<Ask, "input" | "tool" | "options" | "questions"> = {
  tool: { name: "Bash", kind: "bash" },
  input: {
    command: ["set -euo pipefail", "go test ./auth/...", "go test ./login/...", "go test ./session/...",
      "go test ./refresh/...", "go test ./devices/...", "go test ./config/...", "go test ./storage/...",
      "go test ./server/...", "go test ./client/...", "git diff --check", "git diff --stat"].join("\n"),
    description: "Run the authentication tests?", cwd: "~/src/api", timeoutMs: 600000,
  },
  options: [{ n: "allow", label: "Yes", role: "approve" }, { n: "deny", label: "No", role: "deny", reason: true }],
};

const exactQuestionFixture: Pick<Ask, "input" | "tool" | "options" | "questions"> = {
  tool: { name: "AskUserQuestion", kind: "question" },
  input: {},
  options: [],
  questions: [
    { header: "Generator", question: "Which site generator should the docs use?", multiSelect: false, options: [
        { label: "Astro", description: "Islands, Markdown and MDX", preview: "// astro.config.mjs\nexport default {};" },
        { label: "Hugo", description: "One binary", preview: "# hugo.toml\nbaseURL = '/'" },
    ] },
    { header: "Extras", question: "Which extras should the first version have?", multiSelect: true, options: [
        { label: "Search", description: "A static index" }, { label: "Dark mode" }, { label: "Versioned docs" },
    ] },
  ],
};

export async function createMockTransport(): Promise<Transport> {
  const params = new URLSearchParams(location.search);
  const scenario = params.get("scenario");
  const fixtures = await loadFixtures(scenario === "long" || scenario === "host-long");
  if (boxPreview) Object.assign(fixtures, boxFixtures(fixtures));
  const agents = fixtures.agents.agents;
  if (scenario === "long" && fixtures.long) {
    const agent = agents.find((a) => a.m === "local" && a.term === "claude");
    if (agent) agent.conv = { key: fixtures.long.key, liveness: "live" };
  }
  if (scenario === "unknown-harness") {
    const agent = agents.find((a) => a.m === "devbox" && a.term === "question");
    if (agent) Object.assign(agent, { kind: "example", harnessName: "Example harness" });
  }
  const capabilities = params.get("capabilities");
  const question = agents.find((a) => a.m === "devbox" && a.term === "question");
  if (question) {
    if (capabilities === "missing") delete question.capabilities;
    if (capabilities === "no-typed-answers" && question.capabilities)
      question.capabilities.typedAnswers = false;
  }
  if (scenario === "agy") {
    const agent = agents.find((a) => a.m === "local" && a.term === "claude");
    if (agent) {
      Object.assign(agent, antigravity);
      agent.agyMode = "plain";
      delete agent.conv;
      agent.chat = { state: "unavailable", reason: "agy_chat", idleWake: false };
    }
  }
  const hub = new MockHub(fixtures);
  if (scenario?.startsWith("box-")) hub.boxes.load(scenario.slice(4) as Parameters<typeof hub.boxes.load>[0]);
  const scroll = scenario === "scroll" || scenario?.startsWith("scroll-");
  if (scroll || scenario === "host-transcript" || scenario === "host-long" || scenario === "host-midturn") {
    hub.boxes.load("host-mixed");
    const page = scroll ? scrollConversation(fixtures.claude, scenario === "scroll-growing") : fixtures.long ?? fixtures.claude;
    hub.appendEvents("box:host", "claude/a-2-idle", page.events);
    if (scenario === "host-midturn") hub.pageRows = 2;
  }
  hub.restoreSent();
  if (scenario === "fresh-agent" || scenario === "fresh-agent-transcript")
    hub.prepareFreshAgents(scenario === "fresh-agent-transcript");
  if (["chat", "chat-gap", "chat-earlier", "chat-no-transcript", "chat-retained", "chat-long-toggle", "chat-open-fails", "chat-no-transcript-paged", "chat-unreadable-scoped", "chat-empty-live"].includes(scenario ?? "")) hub.enableChat();
  if (scenario === "chat-gap") hub.prepareChatGap();
  if (scenario === "chat-peer-states") {
    hub.enableChat();
    hub.preparePeerChat();
  }
  if (scenario === "chat-peer-states-off") {
    hub.enableChat(false);
    hub.preparePeerChat();
  }
  if (scenario === "chat-earlier") hub.prepareChatEarlier();
  if (scenario === "chat-no-transcript") hub.prepareChatWithoutTranscript();
  if (scenario === "chat-retained") hub.prepareRetainedChat();
  if (scenario === "chat-unreadable-scoped") hub.prepareScopedUnreadableChat();
  if (scenario === "chat-empty-live") hub.prepareEmptyLiveChat();
  if (scenario === "chat-undated-short" || scenario === "chat-undated-full") {
    hub.enableChat();
    hub.prepareUndatedChat(scenario === "chat-undated-short" ? 5 : 52);
  }
  if (scenario === "chat-long-toggle") hub.prepareChatLong();
  if (scenario === "chat-open-fails") hub.failConversation();
  if (scenario === "chat-no-transcript-paged") {
    hub.prepareRetainedChat();
    hub.prepareChatWithoutTranscript();
  }
  if (scenario === "exact-bash") {
    const input = exactBashFixture.input!;
    hub.patchAsk({ ...exactBashFixture, input: { ...input, command: input.command!.split("\n").slice(0, 8).join("\n") },
      source: "hook", state: "pending", inputSha: "a".repeat(64), lines: 12, more: true, hold: { until: Date.now() + 600000 } });
  }
  if (scenario === "exact-question") {
    hub.patchAsk({ ...exactQuestionFixture, questions: exactQuestionFixture.questions!.map((q) =>
      ({ ...q, options: q.options.map(({ label, description }) => ({ label, ...(description ? { description } : {}) })) })),
      source: "hook", state: "pending", inputSha: "b".repeat(64), more: true, hold: { until: Date.now() + 3600000 } }, "devbox", "question");
  }
  if (boxPreview) simulateBoxes(hub);
  if (scenario === "scroll-growing") hub.setStatus("box:host", "a-2-idle", "working");
  if (scenario === "midturn") hub.pageRows = 2;
  if (scenario === "scroll-paged") hub.pageRows = 1400;
  if (scenario === "scroll-threshold") hub.pageRows = 100;
  if (scenario === "fold-paged") hub.pageRows = 40;
  // An agent with a conversation that takes many pages to read back: the host's working one,
  // or a terminal's.
  if (scenario === "long-host") {
    hub.boxes.load("host-mixed");
    hub.longConversation("box:host", "a-6-working");
  }
  if (scenario === "long-terminal") hub.longConversation("local", "claude");
  window.__mockHub = {
    failNextBox: (failure) => hub.boxes.failNext(failure),
    pageSnapshots: (bytes) => (hub.pageBytes = bytes),
    restartHub: () => hub.restart(),
    boxesOff: (why) => { hub.boxes.off = why; hub.restart(); },
    setMachine: (m, state) => hub.setMachine(m, state),
    restartEmpty: () => hub.restartEmpty(),
    listAgain: () => hub.listAgain(),
    patchAgent: (m, term, patch) => hub.patchAgent(m, term, patch),
    recoverBoxes: () => hub.boxes.recover(),
    setFile: (path, file, download, downloadTTL, content, machine) => hub.setFile(path, file, download, downloadTTL, content, machine),
    answerFiles: (when) => hub.answerFiles(when),
    setFetch: (handle, key, text) => hub.setFetch(handle, key, text),
    startFreshConversation: (kind, prompt) => hub.startFreshConversation(kind, prompt),
    chatReadiness: (stage) => hub.chatReadiness(stage),
    setChatIdleWake: (idleWake) => hub.setChatIdleWake(idleWake),
    failNextChat: () => hub.failNextChat(),
    failNextHistory: () => hub.failNextHistory(),
    holdHistoryWindows: (hold) => hub.holdHistoryWindows(hold),
    holdChatSwitchUpdates: (hold) => hub.holdChatSwitchUpdates(hold),
    holdPageReplies: (type, hold) => hub.holdPageReplies(type, hold),
    advanceChatTail: () => hub.advanceChatTail(),
    appendChat: (message) => hub.appendChat(message),
    replayChatTranscript: (events, messages, bounds) => hub.replayChatTranscript(events, messages, bounds),
    appendChatEvents: (events) => hub.appendChatEvents(events),
    growTurn: (m, key) => hub.growTurn(m, key),
    append: (m, key, text, from) => {
      hub.append(m, key, text, undefined, undefined, undefined, from);
    },
    appendJoined: (m, key, messages) => hub.appendJoined(m, key, messages),
    appendEvents: (m, key, events) => hub.appendEvents(m, key, events),
    resetPage: (m, key, reset) => hub.resetPage(m, key, reset),
    setLong: (control) => hub.setLong(control),
    inputFailure: reason => hub.inputFailure(reason),
    failNextManage: code => hub.failNextManage(code),
    setStatus: (m,term,status) => hub.setStatus(m,term,status),
    setConversation: (m, term, key, liveness) => hub.setConversation(m, term, key, liveness),
    removeAgent: (m, term) => hub.removeAgent(m, term),
    holdSendRequests: hold => hub.holdSendRequests(hold),
    rejectHeldSend: text => hub.rejectHeldSend(text),
    errorFor: re => hub.errorFor(re),
    patchAsk: (update, m, term) => hub.patchAsk(update, m, term),
    online: (v) => hub.online(v),
    advance: () => hub.advance(),
    refuseWaiting: () => hub.refuseWaiting(),
    refuseAnswers: (reason) => hub.refuseAnswers(reason),
    tick: (ms) => hub.tick(ms),
    stalePrompt: () => hub.stalePrompt(),
    replaceAsk: () => hub.replaceAsk(),
    raceAsk: () => hub.raceAsk(),
    typedAnswerFailure: (reason) => hub.typedAnswerFailure(reason),
    loseNextAnswer: () => hub.loseNextAnswer(),
    holdAskResults: (hold) => hub.holdAskResults(hold),
    inspect: () => hub.inspect(),
    upsert: (agents, boxes) => hub.upsert(agents as Agent[], boxes as Box[]),
    offerHarnesses: (list) => {
      hub.boxes.harnesses = list as BoxHarness[];
      hub.restart();
      hub.online(true);
      hub.boxes.recover();
    },
    holdBoxRequests: (hold) => hub.holdBoxRequests(hold),
    patchBox: (id, patch) => {
      const box = hub.boxes.boxes.find((b) => b.box === id)!;
      hub.upsert([], [Object.assign(box, patch)]);
    },
    boxScene: (term, change) => hub.boxes.scene(term, change),
    offerAttach: (limits) => hub.attach.offer(limits),
    offerComments: (limits) => (hub.comments = limits || null),
    loseBlobs: () => hub.attach.lose(),
    presentChange: (box, presented) => hub.presentChange(box, presented),
    deleteChange: (box, change) => void hub.deleteChange(box, change),
    offerChanges: (offered) => (hub.changes.offered = offered),
    offerBoxChanges: (offered) => (hub.changes.boxes = offered),
    offerRemove: (offered) => (hub.boxes.removes = offered),
    offerSendResumes: (offered) => (hub.boxes.sendResumes = offered),
    offerFolders: (offered) => (hub.folders.offered = offered),
    offerBrowse: (offered) => (hub.folders.browses = offered),
    offerBoxFolders: (offered) => (hub.offersBoxFolders = offered),
    addBox: (box) => {
      hub.boxes.boxes.push(box);
      hub.upsert([], [box]);
    },
    addAgent: (agent) => hub.addBoxAgent(agent),
    setBoxFolders: (box, has) => hub.inBox(box).set(has),
    refuseBoxFolder: (box, refusal) => hub.inBox(box).refuse(refusal),
    boxUnlisted: (box, as, later) =>
      void (as ? hub.unopened.set(box, { as, later: !!later }) : hub.unopened.delete(box)),
    offerBindMounts: (offered) => hub.boxes.offerBindMounts(offered),
    refuseMount: (why) => hub.boxes.refuseMount(why),
    setFolders: (has) => hub.folders.set(has),
    folderPage: (rows) => (hub.folders.page = rows),
    refuseFolder: (refusal) => hub.folders.refuse(refusal),
    holdFolders: (hold) => hub.holdFolders(hold),
    loseFolderCreate: () => hub.loseFolderCreate(),
    listFits: (revisions) => (hub.changes.fits = revisions),
    setSubagent: (key, events, subagent, cleared) => hub.setSubagent(key, events, subagent, cleared),
    clear: (term) => hub.clear(term),
    terminalSaid: (said) => (hub.boxes.said = said),
  };
  return hub.transport();
}
