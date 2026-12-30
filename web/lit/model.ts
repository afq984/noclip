import { uuid4 } from "../shared/uuid.ts";
import { Signal } from "signal-polyfill";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
import {
  boxReadText,
  inputRecoveryText,
  readRecoveryText,
} from "../shared/recovery.ts";
import { canSendAgain } from "../shared/recovery.ts";
import type { FilePlace, PeerChat } from "../shared/chat.ts";
import { PushEntry } from "./push-entry.ts";
import { ChatModel } from "./chat-model.ts";
import { BoxAsks } from "./box-asks.ts";
import { TaskLists } from "./tasks.ts";
import {
  AgentStart,
  newAgent,
  type Choice,
  type Starting,
} from "./agent-start.ts";
import { failureSeen, firstList, resultsSeen } from "./boxes.ts";
import { BoxResumes, type Resume } from "./box-resume.ts";
import { LeftEnds } from "./left.ts";
import { AgentStops } from "./agent-stop.ts";
import { BoxLogins } from "./box-login.ts";
import { BoxCreate } from "./box-create.ts";
import type { Creating } from "./box-create.ts";
import { boxText, BoxSends } from "./box-send.ts";
import {
  asksByQuestions,
  below,
  BoxAnswers,
  type BoxAnswer,
} from "./box-answer.ts";
import { BoxStops } from "./box-stop.ts";
import type { SavedBoxSends } from "./box-send.ts";
import {
  BoxFiles,
  takesFiles,
  tooManyFiles,
  type SavedBoxFiles,
} from "./box-files.ts";
import {
  changeOf,
  fileOf,
  filesOf,
  backOf,
  depthOf,
  type FilesPlace,
  HubState,
  type BoxSupport,
  type ChangePlace,
} from "./state.ts";
import { takesModel, asksPicker, commandTrouble } from "./composer-line.ts";
import { endedAsking } from "./driver-word.ts";
import { Commands, goesAlone, isCommand } from "./commands.ts";
import {
  commentsOf,
  putBackComments,
  takeComments,
  takesComments,
  tooManyComments,
} from "./comments.ts";
import type {
  Agent,
  ApprovalDefault,
  Box,
  Ask,
  AskAnswer,
  ClientMessage,
  Device,
  Diff,
  EventID,
  Frame,
  HistoryRow,
  HubMessage,
  Key,
  Machine,
  Page,
  Rules,
  Send,
  SendInput,
  SendState,
  Status,
  TranscriptEvent,
  Transport,
} from "../shared/protocol.ts";
import { LocalData, notSent } from "./storage.ts";
import { Continues } from "./box-continue.ts";
import { CatchUps } from "./catch-up.ts";
import { sessionOf } from "./harness.ts";
import { TerminalWords } from "./terminal-words.ts";

export const identity = (a: { m: string; term: string }) => `${a.m}/${a.term}`;
/** How long an emptied `background` is still shown: a harness empties its list just before the
 * turn that a finished task starts (api.md §2.9, "Background work"). A guess at enough. */
const lull = 1000;
/** How long an unsent answer stays for an agent the list doesn't have. */
const answerWait = 24 * 60 * 60 * 1000;
/** The draft key for what is written on a prompt's card. No conversation's key starts so. */
export const answerKey = (
  a: { m: string; term: string },
  dialog: string,
  inputSha = "",
) => `ask:${identity(a)}/${dialog}/${inputSha}`;
export const conversationID = (m: string, key: string) => `${m}/${key}`;
export function transcriptRange(page: Pick<Page, "start" | "cursor">) {
  const start = Number(page.start.split(":").at(-1));
  const parts = page.cursor.split(":");
  const end = Number(parts[4]);
  if (
    parts.length === 6 &&
    Number.isSafeInteger(start) &&
    Number.isSafeInteger(end)
  )
    return { start, end };
  return undefined;
}
/** A page stored under the older seven-field cursor. Its range cannot be
 * compared with current pages, so it is dropped and the next tail replaces it. */
export function legacyPage(page: Pick<Page, "cursor">) {
  return page.cursor.startsWith("c2:");
}
export function lastPrompt(
  events: TranscriptEvent[],
  previousPrompt?: EventID,
): EventID | null {
  const visible = events.findLast(
    (e) => e.kind === "user" && e.source === "prompt",
  )?.id;
  return latestEventID(visible, previousPrompt) ?? null;
}
function latestEventID(a?: EventID, b?: EventID): EventID | undefined {
  return a && (!b || compareEventIDs(a, b) > 0) ? a : b;
}
export function compareEventIDs(a: EventID, b: EventID): number {
  const [aOff, aIndex] = a.split(":").map(BigInt);
  const [bOff, bIndex] = b.split(":").map(BigInt);
  const left = aOff === bOff ? aIndex! : aOff!;
  const right = aOff === bOff ? bIndex! : bOff!;
  return left < right ? -1 : left > right ? 1 : 0;
}
export function mergeEvents(
  previous: TranscriptEvent[],
  incoming: TranscriptEvent[],
): TranscriptEvent[] {
  const map = new Map(previous.map((e) => [e.id, e]));
  for (const event of incoming) map.set(event.id, event);
  return [...map.values()].sort((a, b) => compareEventIDs(a.id, b.id));
}

/** `mergeEvents` for what arrives while text is written: the page is in order already, and each
 * event grows its last entry or follows it, so nothing is sorted. */
function growEvents(events: TranscriptEvent[], incoming: TranscriptEvent[]) {
  const next = events.slice();
  for (const event of incoming) {
    const last = next.at(-1);
    if (last?.id === event.id) next[next.length - 1] = event;
    else if (!last || compareEventIDs(event.id, last.id) > 0) next.push(event);
    else return mergeEvents(events, incoming);
  }
  return next;
}
function mergePeerChat(
  previous: Page | undefined,
  events: TranscriptEvent[],
  incoming: PeerChat | undefined,
  omitted: string[] | undefined,
): Pick<Page, "peerChat" | "peerChatMissing"> {
  if (!previous) return { peerChat: incoming, peerChatMissing: omitted };
  const facts = { ...previous.peerChat };
  const missing = new Set(previous.peerChatMissing);
  for (const event of events)
    if (event.kind === "result")
      for (const ref of event.channel?.msgs ?? [])
        if (!ref.owner) {
          delete facts[ref.msg];
          missing.delete(ref.msg);
        }
  for (const msg of omitted ?? []) missing.add(msg);
  return { peerChat: { ...facts, ...incoming }, peerChatMissing: [...missing] };
}

/** A reading of History's rows: its words, how many pages it's to have, how many it has and
 * what's in them, and where the next one begins. */
type HistoryRead = {
  id: string;
  words: string;
  pages: number;
  read: number;
  rows: HistoryRow[];
  before?: string;
};
type HistoryPage = Extract<HubMessage, { t: "history.page" }>;
function peerRefKey(
  m: { m: string; key: string },
  cursor: string,
  re?: string,
) {
  return JSON.stringify([m.m, m.key, cursor, re ?? ""]);
}
export type InputOrigin = "stop" | "keys" | "ask";
export type ListOrigin = { id: string; needs: boolean };
/** What a box agent without a name is called: its folder's (api.md §2.9). */
export const folderName = (a: Agent) =>
  a.cwd?.split("/").findLast((part) => part && part !== "~") ??
  a.harnessName ??
  a.kind;
const named = (a: Agent): Agent =>
  a.name || !a.box ? a : { ...a, name: folderName(a) };
function originOf(state: unknown): ListOrigin | undefined {
  const origin = (state as { origin?: Partial<ListOrigin> } | null)?.origin;
  return typeof origin?.id === "string" && typeof origin.needs === "boolean"
    ? { id: origin.id, needs: origin.needs }
    : undefined;
}
export interface InputNotice {
  origin: InputOrigin;
  label: string;
  reason: string;
}
export interface Pending {
  request: Send;
  label: string;
  /** The labels this device sent for an Ask, so its receipt can name them. */
  chose?: string[];
  createdAt: number;
  state: "held" | "sending" | "queued" | "done";
  result?: SendState;
  echo?: EventID;
  transcript?: { key: string; gen?: string };
  echoSuperseded?: boolean;
  dismissed?: boolean;
  wasOffline?: boolean;
  /** An answer whose failure is old news once its card has gone (see retireAnswers). */
  retired?: boolean;
  /** The device it was sent as: the hub keeps sends by device. */
  sentAs?: string;
  /** Sent as the device this phone was before it paired again, and where it was then. */
  oldDevice?: "queued" | "sent";
}
export function echoCovered(pending: Pending, page: Page | undefined): boolean {
  if (!pending.echo) return false;
  if (pending.echoSuperseded) return true;
  if (!page) return false;
  const source = pending.transcript;
  if (
    source &&
    (source.key !== page.stream.key ||
      (source.gen && page.stream.gen && source.gen !== page.stream.gen))
  )
    return true;
  const latest = page.events.at(-1);
  return !!latest && compareEventIDs(pending.echo, latest.id) <= 0;
}

/** The refusals of a box's conv.open that can pass by themselves (api.md, "Conversations").
 * After box_unavailable or box_failed the hub sends the page once it can. */
const passingRefusals = new Set(["queue_full", "not_found", "rate_limited"]);

/** One protocol/state path for every view; the controller owns all subscriptions. */
export class HubStore extends HubState {
  readonly storage = new LocalData();
  readonly push = new PushEntry();
  readonly chat = new ChatModel(this);
  private agentsCursor: { epoch: string; v: number } | undefined;
  private sendsSince = 0;
  private device: string | undefined;
  /** A phone paired again is a new device, and the hub answers "none" for what the old one sent,
   * which would send it again. That is unconfirmed instead, for the user to send again. */
  asDevice(device: string) {
    const before = this.device;
    // A row that names no device is older than that, and was sent as the recorded one.
    const elsewhere = (p: Pending) => {
      const sent = p.sentAs ?? before;
      return (
        !!sent &&
        sent !== device &&
        (p.state === "sending" ||
          p.state === "queued" ||
          (p.result?.state === "done" && p.result.outcome === "unknown"))
      );
    };
    this.device = device;
    // The hub keeps a Create's key per device: sent again by a new one, it makes a second box.
    if (before && before !== device) {
      this.boxCreate.reset();
      this.boxLogins.reset();
      void this.storage.set("boxCreate", undefined);
      // As much holds for a start, which would be a second agent.
      this.agentStart.elsewhere(this);
      this.boxResumes.reset();
      this.continues.reset();
      this.catchUps.reset();
      this.terminalWords.reset();
      this.agentStops.reset();
      void this.storage.set("agentResume", undefined);
    }
    this.boxSends.asDevice(this, device);
    if (before === device && !this.pending.some(elsewhere)) return;
    this.sendsSince = 0;
    // No answer comes for these any more.
    for (const p of this.pending.filter(elsewhere)) {
      this.inputRequests.delete(p.request.rid);
      if (p.request.kind === "interrupt")
        this.interruptDone(identity(p.request));
    }
    this.pending = this.pending
      // Keys mean something only on the screen they were aimed at.
      .filter(
        (p) =>
          !elsewhere(p) ||
          (p.request.kind !== "keys" && p.request.kind !== "interrupt"),
      )
      .map((p) =>
        elsewhere(p)
          ? {
              ...p,
              state: "done",
              oldDevice: p.state === "queued" ? "queued" : "sent",
              result: {
                t: "send.state",
                rid: p.request.rid,
                version: 0,
                at: Date.now(),
                state: "done",
                outcome: "unconfirmed",
              },
            }
          : p,
      );
    // The device is recorded only once the rows are: until then a restart does this again.
    void this.persistPending().then(
      (saved) => saved && this.storage.set("device", device),
    );
  }
  resume = () => ({
    ...(!this.push.pending &&
    !this.chat.hasHeld &&
    !this.boxSends.unsent &&
    this.agentsCursor
      ? { agents: this.agentsCursor }
      : {}),
    sends: { since: this.sendsSince },
    ...(this.chat.since !== undefined
      ? { chat: { since: this.chat.since } }
      : {}),
    boxSends: { since: this.boxSends.cursor },
  });
  /** The earlier page asked for, until it comes. `refused` is the hub's no, kept until the
   * page is replaced or the earlier one is asked for again. `left`: how many more to read after
   * it, for as long as they have no message. */
  private before = new Signal.State<
    | {
        re: string;
        conv: string;
        start: Page["start"];
        left: number;
        refused?: string;
      }
    | undefined
  >(undefined);
  private refusals = new Signal.State(0);
  /** How many earlier pages the hub has refused. */
  get earlierFailures() {
    return this.refusals.get();
  }
  private get earlierPending() {
    const asked = this.before.get();
    return !!asked && !asked.refused;
  }
  /** What was asked for of the page on screen. */
  private get askedEarlier() {
    const asked = this.before.get(),
      page = this.page;
    return asked && page && asked.conv === conversationID(page.m, page.key)
      ? asked
      : undefined;
  }
  get readingEarlier() {
    const asked = this.askedEarlier;
    return !!asked && !asked.refused;
  }
  /** Why the hub didn't give the page before the one on screen. */
  get earlierRefusal() {
    const code = this.askedEarlier?.refused;
    if (!code) return undefined;
    const m = this.page!.m;
    return isBoxTarget(m)
      ? boxReadText(code, m === boxMachine("host"))
      : readRecoveryText(code);
  }
  /** Not before the hub has answered this connection's opening of the conversation: until then
   * the page on screen may be one it no longer knows. Nor while an earlier page is on its way. */
  get canReadEarlier() {
    return this.online && !!this.opened?.answered && !this.earlierPending;
  }
  /** Whether the hub has answered the opening of the conversation on screen: what was there
   * before may be kept from an earlier one. */
  get answeredOpen() {
    return !!this.opened?.answered;
  }
  /** The boxes whose stopped agents this page has shown unasked (showsStopped). */
  readonly stoppedKeptOpen = new Set<string>();
  /** What the reader has opened, by `uid`, to stay open when a page replaces another. */
  readonly unfolded = new Set<string>();
  /** Keeps what was opened or closed. Without a `uid` the page alone remembers it. */
  unfold(
    what: "tool" | "details" | "steps" | "message",
    uid?: string,
    open?: boolean,
  ) {
    if (uid) this.unfolded[open ? "add" : "delete"](`${what}:${uid}`);
  }
  private peerRefs = new Map<string, string[]>();
  private peerChatRequest: ReturnType<ChatModel["request"]> | undefined;
  private peerChatRetry: ReturnType<typeof setTimeout> | undefined;
  /** What Copy has read of cut texts, so that a second press has it at once. */
  private copied = new Map<string, string>();
  fetching = new Map<
    string,
    {
      handle: string;
      m: string;
      key: string;
      /** For Copy: takes the part, or nothing if it couldn't be read. */
      take?: (
        part: { text: string; end: number; total: number } | void,
      ) => void;
    }
  >();
  private inputRequests = new Map<
    string,
    { agent: string; status: Status; origin: InputOrigin; label: string }
  >();
  private inputStatuses = new Map<string, Status>();
  private interruptTimers = new Map<string, ReturnType<typeof setTimeout>>();
  get interruptPending() {
    return !!this.agent && !!this.interrupting[identity(this.agent)];
  }
  get inputNotice() {
    return this.agent ? this.inputNotices[identity(this.agent)] : undefined;
  }
  dismissInputNotice() {
    if (this.agent) this.clearInputNotice(identity(this.agent));
  }
  private clearInputNotice(id: string) {
    const next = { ...this.inputNotices };
    delete next[id];
    this.inputNotices = next;
  }
  private interruptDone(id: string) {
    clearTimeout(this.interruptTimers.get(id));
    this.interruptTimers.delete(id);
    const next = { ...this.interrupting };
    delete next[id];
    this.interrupting = next;
  }
  private reconcileInputStatus() {
    const current = new Map(this.agents.map((a) => [identity(a), a.status]));
    for (const [id, status] of this.inputStatuses)
      if (current.get(id) !== status) {
        this.clearInputNotice(id);
        this.interruptDone(id);
        for (const [rid, request] of this.inputRequests)
          if (request.agent === id) this.inputRequests.delete(rid);
      }
    this.inputStatuses = current;
  }
  /** Marks this device's answers to an agent as old news: something newer has gone to it, or,
   * with `receipt`, a later prompt was answered. The mark is kept, since the rows and receipts
   * that showed it was newer do not last. */
  retireAnswers(to: { m: string; term: string }, receipt?: Agent["answered"]) {
    let retired = false;
    this.pending = this.pending.map((p) => {
      if (
        p.retired ||
        p.request.kind !== "ask" ||
        identity(p.request) !== identity(to) ||
        (receipt &&
          !(
            p.result?.state === "done" &&
            receipt.at > p.result.at &&
            receipt.dialog !== p.request.aim.dialog
          ))
      )
        return p;
      retired = true;
      return { ...p, retired };
    });
    if (retired) void this.persistPending();
  }
  private retireAnswered(agents: Agent[]) {
    for (const a of agents) if (a.answered) this.retireAnswers(a, a.answered);
  }
  private finishInput(p: Pending, result: SendState) {
    const source = this.inputRequests.get(p.request.rid);
    this.inputRequests.delete(p.request.rid);
    this.pending = this.pending.filter(
      (row) => row.request.rid !== p.request.rid,
    );
    if (!source || result.state !== "done") return;
    const agent = this.agents.find((a) => identity(a) === source.agent);
    if (!agent || agent.status !== source.status) return;
    if (result.outcome !== "delivered") {
      this.inputNotices = {
        ...this.inputNotices,
        [source.agent]: {
          origin: source.origin,
          label: source.label,
          reason: inputRecoveryText(result),
        },
      };
      if (p.request.kind === "interrupt") this.interruptDone(source.agent);
    } else if (p.request.kind === "interrupt") {
      this.interruptTimers.set(
        source.agent,
        setTimeout(() => this.interruptDone(source.agent), 5000),
      );
    }
  }
  private seq = 0;
  private transport: Transport | undefined;
  private cleanup: (() => void)[] = [];
  /** The conversation asked of the hub. `lost`: ask again when its machine is up. */
  private opened:
    | {
        m: string;
        key: string;
        id: string;
        lost?: boolean;
        answered?: true;
        /** How often it was asked again after a refusal. */
        tries?: number;
      }
    | undefined;
  private reopen: ReturnType<typeof setTimeout> | undefined;
  private unavailableTranscript = new Signal.State<string | undefined>(
    undefined,
  );
  /** Why the hub didn't open a box agent's conversation. The page says it where the
   * conversation would be, not in the banner: where the box can't be read yet, the hub
   * sends the page by itself once it can. */
  private boxRefusal = new Signal.State<
    { id: string; code: string } | undefined
  >(undefined);
  get refusal() {
    const r = this.boxRefusal.get();
    if (
      !r ||
      !this.machine ||
      !this.key ||
      r.id !== conversationID(this.machine, this.key)
    )
      return undefined;
    const host = this.machine === boxMachine("host");
    // A host agent whose conversation the hub reads, with no session ID, has no conversation
    // yet: nothing failed.
    const a = this.agent;
    if (
      host &&
      r.code === "box_failed" &&
      a?.conv?.key === this.key &&
      a.transcript !== false &&
      !sessionOf(a)
    )
      return "Nothing written yet.";
    return boxReadText(r.code, host);
  }
  /** Asks once more for a box conversation the hub refused for now, after a pause that
   * doubles, for as long as it is the one on screen. */
  private askAgain(opened: NonNullable<HubStore["opened"]>) {
    const tries = opened.tries ?? 0;
    opened.tries = tries + 1;
    clearTimeout(this.reopen);
    this.reopen = setTimeout(
      () => {
        if (this.opened !== opened || !this.online) return;
        opened.id = this.id();
        this.opening.add(opened.id);
        const { m, key, id } = opened;
        this.send({ t: "conv.open", id, m, key });
      },
      Math.min(30_000, 1000 * 2 ** tries),
    );
  }
  /** Set while the stored pages are the hub's that is signed in to: until unpairing. */
  private signedIn: object | undefined;
  /** The machine last found away: a retry lists it as connecting again. */
  private awayMachine: string | undefined;
  /** Why the conversation's machine can't be asked, as its name and what is wrong with it. Nothing
   * while the hub first connects, or before its list is here. */
  away(): [name: string, wrong: string] | undefined {
    const id = this.machine,
      machine = this.machines.find((x) => x.m === id),
      away =
        machine?.state === "down" ||
        machine?.state === "incompatible" ||
        (machine?.state === "connecting" && this.awayMachine === id);
    this.awayMachine = away ? id : undefined;
    // This computer's conversations are read from their files while no terminal is connected
    // (api.md): away only where the hub couldn't give this one. An old one that's already on
    // screen misses nothing.
    if (
      away &&
      id === "local" &&
      (this.page
        ? this.page.liveness.reason === "unwatched" ||
          this.route.startsWith("/c/")
        : !this.key ||
          this.unavailableTranscript.get() !== conversationID(id, this.key))
    )
      return undefined;
    if (away) return [machine!.label || machine!.m, "is unreachable"];
    // A box is no machine, and is never in the list.
    if (this.ready && id && !machine && !isBoxTarget(id))
      return [id, "isn't connected to this hub"];
    return undefined;
  }
  /** The conv.open requests still unanswered. The app sends them on its own, and the page says why
   * one can't load, so a machine out of reach raises no banner for them. */
  private opening = new Set<string>();
  private contextKey: string | undefined;
  private screenAgent: Agent | undefined;
  private persistTimer: ReturnType<typeof setTimeout> | undefined;
  private flushing = false;
  private pop = () => {
    const over = this.over;
    this.file = fileOf(history.state);
    const change = changeOf(history.state);
    // An entry may name a change that went with its box.
    this.change =
      change && this.deleted.has(boxMachine(change.box)) ? undefined : change;
    this.files = filesOf(history.state);
    this.overBack = backOf(history.state);
    this.closingOver = false;
    // Only what stands over the screen came or went: the screen under it stays as it was.
    if ((over || this.over) && location.pathname === this.route) return;
    this.entryVersion++;
    this.agentStops.quiet();
    this.contextKey = undefined;
    this.returnOrigin = this.listOrigin;
    this.listOrigin = originOf(history.state);
    this.route = location.pathname;
    this.view =
      new URLSearchParams(location.search).get("view") === "screen"
        ? "screen"
        : "transcript";
    this.openRoute();
  };
  private visibility = () => {
    // A hidden app may be closed without another word.
    if (document.visibilityState === "hidden") this.savePages();
    else {
      this.agentStart.watch(this);
      // What finished while the app was away is on screen now.
      this.seeResults();
    }
    this.syncScreen();
  };
  /** Pages with text the device's copy hasn't got yet. */
  private unsaved = new Map<string, Page>();
  private saveTimer: ReturnType<typeof setTimeout> | undefined;
  private savedAt = 0;
  private storePage(id: string, page: Page) {
    this.unsaved.delete(id);
    void this.storage.set(`page:${id}`, page);
  }
  /** Storing copies the whole page, so while text arrives it is done at most every 2 s. */
  private storeGrowingPage(id: string, page: Page) {
    this.unsaved.set(id, page);
    const wait = this.savedAt + 2000 - Date.now();
    if (wait <= 0 || globalThis.document?.visibilityState === "hidden")
      this.savePages();
    else this.saveTimer ??= setTimeout(() => this.savePages(), wait);
  }
  private savePages() {
    clearTimeout(this.saveTimer);
    this.saveTimer = undefined;
    if (!this.unsaved.size) return;
    this.savedAt = Date.now();
    for (const [id, page] of this.unsaved) this.storePage(id, page);
  }
  /** How many unsaved pages belong to an agent in a turn. */
  private writing() {
    return [...this.unsaved.values()].filter((page) =>
      this.agents.some(
        (a) =>
          a.m === page.m && a.conv?.key === page.key && a.status === "working",
      ),
    ).length;
  }
  // A request ID is at most 16 characters (api.md, Envelope) and unique per connection. The outbox
  // outlives a page load and replays its requests under their old IDs, so a new load must not
  // reuse one: an error names the exact attempt it answers. An ID is eight hex characters chosen
  // per load, then the counter in base 36, which has room for 36^8 requests in one load.
  private readonly load = uuid4().slice(0, 8);
  id() {
    return `${this.load}${(++this.seq).toString(36)}`;
  }
  /** The agents that the list shows and counts: all but those taken off it, which `agents`
   * still has, to be opened. */
  get listed() {
    return this.agents.filter((a) => !a.removed);
  }
  get agent() {
    const [, type, m, term] = this.route.split("/");
    return type === "a"
      ? (this.agents.find((a) => a.m === m && a.term === term) ??
          this.push.preview(this.route))
      : undefined;
  }
  get key() {
    if (this.route.startsWith("/c/"))
      return this.route.split("/").slice(3).join("/");
    return this.contextKey ?? this.agent?.conv?.key;
  }
  get machine() {
    return (
      this.agent?.m ??
      (this.route.startsWith("/c/") ? this.route.split("/")[2] : undefined)
    );
  }
  get page() {
    return this.machine && this.key
      ? this.pages.get(conversationID(this.machine, this.key))
      : undefined;
  }
  get chatWithoutTranscript() {
    return (
      this.chat.on &&
      this.chat.filter === "all" &&
      (this.agent?.transcript === false ||
        !this.key ||
        (!this.page?.events.length &&
          (!!this.page || this.unavailableTranscript.get() === this.draftKey)))
    );
  }
  get draftKey() {
    return this.machine && this.key
      ? conversationID(this.machine, this.key)
      : this.route;
  }
  get draft() {
    // New agent's words are part of its own record, which an app from before it doesn't read.
    return this.route === newAgent
      ? this.agentStart.words
      : (this.drafts[this.draftKey] ?? "");
  }
  get frame() {
    return this.agent ? this.frames.get(identity(this.agent)) : undefined;
  }
  get sends() {
    return this.pending.filter(
      (p) =>
        !p.dismissed &&
        p.request.m === this.machine &&
        (p.request.kind === "text"
          ? p.request.aim.conv === this.key
          : p.request.term === this.agent?.term),
    );
  }
  get askLocked() {
    return this.sends.some(
      (p) => p.request.kind === "ask" && p.state !== "done",
    );
  }
  get sendLabel() {
    return !this.online
      ? "Hold"
      : this.agent?.ask
        ? "Queue"
        : // A box agent has no terminal to type into.
          (this.agent?.status === "unknown" && !this.agent.box) ||
            this.terminalInput
          ? "Type"
          : this.agent?.status === "working" ||
              (this.agent?.status === "blocked" && !endedAsking(this.agent)) ||
              // A starting box agent takes a message, which waits until it's ready.
              this.agent?.driver?.state === "starting" ||
              this.agent?.driver?.state === "initializing"
            ? "Queue"
            : "Send";
  }
  listen() {
    if (typeof window !== "undefined") {
      window.addEventListener("popstate", this.pop);
      window.addEventListener("storage", this.writtenElsewhere);
      document.addEventListener("visibilitychange", this.visibility);
    }
  }
  /** Takes on what another tab writes in a draft, so that what is written here next goes on top
   * of it. Not what is written on a prompt's card: the card open here holds its own, and would
   * delete the other's as something taken out here. */
  private writtenElsewhere = (event: StorageEvent) => {
    const removed = this.storage.removedElsewhere(event);
    if (removed.length) {
      this.boxSends.removedElsewhere(this, removed);
      this.boxFiles.removedElsewhere(this, removed);
      return;
    }
    const theirs = this.storage
      .draftsElsewhere(event)
      .filter(([key]) => !key.startsWith("ask:"));
    if (!theirs.length) return;
    const drafts = { ...this.drafts };
    for (const [key, value] of theirs)
      if (value === undefined) delete drafts[key];
      else drafts[key] = value;
    this.drafts = drafts;
  };
  /** Has what must outlast this page written, and waits for that. */
  async keep() {
    // A draft waits a moment after the last key, and a page that is growing for longer.
    if (this.persistTimer !== undefined) {
      clearTimeout(this.persistTimer);
      void this.storage.set("drafts", this.drafts);
    }
    this.savePages();
    await this.boxFiles.saved;
    // A read is answered after the writes asked for before it.
    await this.storage.get("drafts").catch(() => {});
  }
  dispose() {
    clearTimeout(this.reopen);
    this.forgetLulls();
    this.savePages();
    this.boxCreate.stop();
    this.boxSends.stop();
    this.boxAnswers.stop();
    this.boxFiles.stop();
    this.stopScreen();
    this.stopPeerChat();
    this.chat.disconnect();
    this.push.dispose();
    for (const fn of this.cleanup) fn();
    this.transport?.close();
    clearTimeout(this.persistTimer);
    clearTimeout(this.lostTimer);
    for (const timer of this.interruptTimers.values()) clearTimeout(timer);
    if (typeof window !== "undefined") {
      window.removeEventListener("popstate", this.pop);
      window.removeEventListener("storage", this.writtenElsewhere);
      document.removeEventListener("visibilitychange", this.visibility);
    }
    this.agentStart.stop();
  }
  async start(transport: Transport) {
    this.listen();
    this.transport = transport;
    this.signedIn = {};
    const [
      drafts,
      pending,
      read,
      folded,
      hidden,
      cached,
      boxSupport,
      device,
      creating,
      starting,
      draft,
      older,
      boxSends,
      resumes,
      recordsShown,
      answers,
      terminalWords,
      files,
    ] = await Promise.all([
      this.storage.get<Record<string, string>>("drafts"),
      this.storage.get<Pending[]>("pending"),
      this.storage.get<Record<string, number>>("read"),
      this.storage.get<Record<string, boolean>>("folded"),
      this.storage.get<boolean>("thinkingHidden"),
      this.storage.get<{
        agents: Agent[];
        machines: Machine[];
        boxes?: Box[];
        approvalDefaults?: ApprovalDefault[];
      }>("agents"),
      this.storage.get<BoxSupport>("boxSupport"),
      this.storage.get<string>("device"),
      this.storage.get<Creating>("boxCreate"),
      this.storage.get<Starting[]>("newStarts"),
      this.storage.get<Choice>("newForm"),
      this.storage.get<Starting>("agentStart"),
      this.storage.get<SavedBoxSends>("boxSends"),
      this.storage.get<Resume[]>("agentResume"),
      this.storage.get<boolean>("recordsShown"),
      this.storage.get<BoxAnswer[]>("boxAnswers"),
      this.storage.get<Parameters<TerminalWords["restore"]>[0]>(
        "terminalWords",
      ),
      this.storage.get<SavedBoxFiles>("boxFiles"),
    ]);
    this.device = device;
    this.drafts = this.storage.draftJournal() ?? drafts ?? {};
    this.pending = (pending ?? []).filter(
      (p) => p.request.kind !== "interrupt" && p.request.kind !== "keys",
    );
    await this.persistPending();
    this.read = read ?? {};
    this.folded = { managed: true, ...folded };
    this.thinkingHidden = hidden ?? false;
    this.recordsShown = recordsShown ?? false;
    await this.chat.restore();
    this.boxSupport = boxSupport;
    this.boxCreate.restore(creating);
    this.boxFiles.restore(files);
    // What an earlier app kept is taken over, and tried again while it's still there.
    const kept =
      older ||
      this.drafts[newAgent] ||
      drafts?.[newAgent] ||
      this.boxFiles.of(newAgent).length;
    if (draft && !kept) this.agentStart.restore(this, draft, starting);
    else if (
      await this.agentStart.takeOver(
        this,
        this.drafts[newAgent],
        draft,
        starting,
      )
    )
      this.dropDraft(newAgent);
    // Before the messages: one restored as taken may carry the words.
    this.terminalWords.restore(terminalWords);
    this.boxResumes.restore(this, resumes);
    this.boxSends.restore(this, boxSends);
    this.boxAnswers.restore(this, answers);
    if (cached) {
      this.agents = cached.agents;
      this.machines = cached.machines;
      this.boxes = cached.boxes ?? [];
      this.approvalDefaults = cached.approvalDefaults ?? [];
    }
    if (this.machine && this.key)
      await this.restorePage(this.machine, this.key);
    this.awaitConnection();
    this.cleanup.push(
      transport.subscribe((m) => this.receive(m)),
      transport.onConnection((online) => {
        if (online !== this.online) {
          this.lostAt = online ? undefined : Date.now();
          if (online) {
            clearTimeout(this.lostTimer);
            this.lostLong = false;
          } else this.awaitConnection();
        }
        this.online = online;
        if (!online) {
          this.authenticated = false;
          this.screenAgent = undefined;
          this.opened = undefined;
          this.opening.clear();
          this.readHistory(undefined);
          this.tasks.offline();
          this.before.set(undefined);
          this.stopPeerChat();
          this.chat.disconnect();
        }
      }),
    );
    transport.connect();
  }
  private lostTimer: ReturnType<typeof setTimeout> | undefined;
  private awaitConnection() {
    clearTimeout(this.lostTimer);
    this.lostTimer = setTimeout(() => (this.lostLong = true), 2000);
  }
  send(message: ClientMessage) {
    if (this.online) this.transport?.send(message);
  }
  /** What stands in History's search field. */
  private historySearch = "";
  /** The reading of History's rows that isn't complete. The hub gives them page by page. */
  private historyRead: HistoryRead | undefined;
  /** How many pages `history` is of. */
  private historyPages = 1;
  /** Asks for History's rows: those with the words `q`, by default the ones in its field.
   * Asked again for what's there or on its way, as many pages are read as were asked for.
   * Offline nothing is asked; the words wait for the hub. */
  searchHistory(q = this.historySearch) {
    this.historySearch = q;
    if (!this.online) return;
    const words = q.trim();
    const pages =
      words === this.historyRead?.words
        ? this.historyRead.pages
        : words === this.historyFor
          ? this.historyPages
          : 1;
    this.readHistory({ words, pages, read: 0, rows: [] });
  }
  /** Reads the page after the last one of History. */
  moreHistory() {
    if (!this.online || this.historyRead || !this.historyNext) return;
    this.readHistory({
      words: this.historyFor,
      pages: this.historyPages + 1,
      read: this.historyPages,
      rows: this.history,
      before: this.historyNext,
    });
  }
  /** Ends a reading: a later one makes it moot, and offline none is answered. */
  private readHistory(read: Omit<HistoryRead, "id"> | undefined) {
    this.historyRead = read && { ...read, id: this.id() };
    this.historyReading = !!read;
    if (!this.historyRead) return;
    const { id, words, before } = this.historyRead;
    this.send({
      t: "history.query",
      id,
      ...(words ? { q: words } : {}),
      ...(before ? { before } : {}),
    });
  }
  private historyPage({ re, rows, next }: HistoryPage) {
    const read = this.historyRead;
    if (read?.id !== re) return;
    // A conversation that moved between two pages is one row still. One without a key goes by
    // its agent.
    const all = new Map(
      [...read.rows, ...rows].map((r) => [
        `${r.m} ${r.key || ` ${r.term}`}`,
        r,
      ]),
    );
    const done = read.read + 1;
    if (next && done < read.pages)
      return this.readHistory({
        ...read,
        read: done,
        rows: [...all.values()],
        before: next,
      });
    this.readHistory(undefined);
    this.history = [...all.values()];
    this.historyFor = read.words;
    this.historyNext = next ?? "";
    this.historyPages = done;
  }
  /** What this app has asked of boxes and not yet seen answered. */
  readonly boxAsks = new BoxAsks();
  readonly tasks = new TaskLists();
  readonly boxCreate = new BoxCreate();
  readonly boxLogins = new BoxLogins();
  readonly agentStart = new AgentStart();
  readonly boxResumes = new BoxResumes();
  readonly continues = new Continues();
  readonly catchUps = new CatchUps();
  readonly terminalWords = new TerminalWords();
  readonly agentStops = new AgentStops();
  readonly leftEnds = new LeftEnds();
  readonly boxSends = new BoxSends();
  readonly boxAnswers = new BoxAnswers();
  readonly boxFiles = new BoxFiles();
  readonly commands = new Commands();
  readonly boxStops = new BoxStops();
  /** The agent whose model picker is open, as `m/term`. */
  readonly picking = new Signal.State<string | undefined>(undefined);
  waitingForBoxes = false;
  private deleted = new Map<string, string>();
  get deletedBox() {
    const m = this.route.split("/")[2];
    if (!m?.startsWith("box:b-")) return;
    const b = this.boxes.find((b) => boxMachine(b.box) === m);
    if (b?.phase === "deleting" && b.deletion)
      return `Box ${b.label} wasn't fully deleted. Its conversations are gone. Try again from the list of agents.`;
    if (b?.phase === "deleting")
      return `Box ${b.label} is being deleted. Its conversations are gone.`;
    const name = this.deleted.get(m);
    if (name) return `${name} was deleted.`;
    if (this.ready && this.boxSupport?.delete && !b)
      return "This box was deleted.";
  }
  private boxesListed(next: Box[], removed?: string[]) {
    const before = this.boxes;
    this.boxes = next;
    if (this.boxSupport?.delete) {
      const ids = new Set(
        removed ?? [...before, ...this.boxSends.all].map((b) => b.box),
      );
      for (const b of next) if (b.phase === "deleting") ids.add(b.box);
      for (const key of removed ? [] : Object.keys(this.drafts)) {
        const id = /^(?:ask:|comments:|\/[ac]\/)?box:(b-[a-z0-9-]+)\//.exec(
          key,
        )?.[1];
        if (id) ids.add(id);
      }
      for (const id of ids) {
        const b = next.find((b) => b.box === id);
        if (id === "host" || (b && b.phase !== "deleting")) continue;
        const label = b?.label ?? before.find((b) => b.box === id)?.label;
        const machine = boxMachine(id);
        const mine = this.boxAsks.takeDelete(id, b);
        if (this.route.split("/")[2] === machine) {
          this.push.clear();
          if (mine) this.navigate("/", true);
          else if (!this.deleted.has(machine)) {
            this.file = undefined;
            this.entryVersion++;
          }
        }
        // Its changes went with it.
        if (this.change?.box === id) this.change = undefined;
        if (!this.deleted.has(machine))
          void this.forgetBox(id, machine, label ? "Box " + label : "This box");
      }
    }
    this.boxAsks.listed(this.boxes);
    this.boxCreate.listed(this);
  }
  private async forgetBox(id: string, machine: string, name: string) {
    this.deleted.set(machine, name);
    const prefix = machine + "/";
    const drafts = { ...this.drafts };
    for (const key of Object.keys(drafts))
      if (key.replace(/^(ask:|comments:|\/[ac]\/)/, "").startsWith(prefix))
        delete drafts[key];
    this.writeDrafts(drafts);
    for (const k of this.pages.keys())
      if (k.startsWith(prefix)) {
        this.pages.delete(k);
        this.unsaved.delete(k);
      }
    void this.storage.removePages(machine);
    this.boxSends.forget(this, id, name);
    this.boxAnswers.forget(this, id);
    try {
      const sw = await globalThis.navigator?.serviceWorker?.getRegistration();
      for (const n of (await sw?.getNotifications()) ?? [])
        if (n.tag.startsWith("agent:" + machine + ":")) n.close();
    } catch {}
  }
  private askReplies = new Map<string, (m?: HubMessage) => void>();
  askRequest(message: ClientMessage & { id: string }) {
    return new Promise<HubMessage | undefined>((resolve) => {
      if (!this.online) {
        resolve(undefined);
        return;
      }
      // The hub answers a box request within 30 s, a start in a silent box after 10 s.
      const wait =
        message.t.startsWith("box.") ||
        message.t.startsWith("folder.") ||
        message.t === "agent.start" ||
        message.t === "agent.resume" ||
        message.t === "agent.stop" ||
        message.t === "agent.endLeft"
          ? 35_000
          : 10_000;
      const timeout = setTimeout(() => {
        this.askReplies.delete(message.id);
        resolve(undefined);
      }, wait);
      this.askReplies.set(message.id, (response) => {
        clearTimeout(timeout);
        resolve(response);
      });
      try {
        this.send(message);
      } catch {
        // A socket that's closing, not yet noticed: as good as no reply.
        clearTimeout(timeout);
        this.askReplies.delete(message.id);
        resolve(undefined);
      }
    });
  }
  private receive(m: HubMessage) {
    const writing = this.writing();
    this.receiveMessage(m);
    this.dropStaleNote();
    // A turn has ended: its page is whole.
    if (this.writing() < writing) this.savePages();
  }
  private receiveMessage(m: HubMessage) {
    if (this.chat.receive(m)) return;
    if ("re" in m && m.re) {
      const finish = this.askReplies.get(m.re);
      if (finish) {
        this.askReplies.delete(m.re);
        finish(m);
        return;
      }
    }
    switch (m.t) {
      case "change.deleted": {
        const key = `${m.box}/${m.change}`;
        this.deletedChanges = new Set(this.deletedChanges).add(key);
        this.goneElsewhere = new Set(this.goneElsewhere).add(key);
        break;
      }
      case "welcome":
        // Before anything asks about or sends what is pending.
        this.asDevice(m.device.id);
        this.authenticated = true;
        this.signedIn ??= {};
        this.now = m.now;
        this.tasks.back();
        this.boxSupport = m.boxes;
        void this.storage.set("boxSupport", m.boxes);
        void this.boxCreate.send(this);
        this.waitingForBoxes = !!m.boxes?.delete && !!this.boxSends.unsent;
        this.boxSends.welcome(
          this,
          m.boxes?.off ? undefined : m.boxes?.sendVersion,
        );
        this.boxAnswers.welcome(this);
        this.boxFiles.welcome(this);
        void this.agentStart.send(this);
        this.boxResumes.welcome(this);
        this.continues.welcome(this);
        this.terminalWords.welcome();
        this.agentStops.welcome(this);
        this.openRoute();
        if (
          this.pending.some(
            (p) =>
              !p.dismissed && (p.state === "sending" || p.state === "queued"),
          )
        )
          this.send({
            t: "send.query",
            id: this.id(),
            rids: this.pending
              .filter(
                (p) =>
                  !p.dismissed &&
                  (p.state === "sending" || p.state === "queued"),
              )
              .map((p) => p.request.rid),
          });
        if (this.ready) void this.flush();
        break;
      case "agents.snapshot":
        this.forgetLulls();
        this.followMoves(m.agents);
        this.agents = m.agents.map(named);
        this.tasks.seen(this.agents, this.now);
        this.seeFirstList();
        this.reconcileInputStatus();
        this.retireAnswered(m.agents);
        this.closeAnswers();
        this.machines = m.machines;
        this.waitingForBoxes = false;
        this.boxesListed(m.boxes ?? []);
        this.agentStart.listed(this);
        this.agentStops.listed(this);
        this.catchUps.listed(this);
        this.terminalWords.listed(this);
        this.boxSends.listed(this);
        this.continues.listed(this);
        this.approvalDefaults = m.approvalDefaults ?? [];

        this.push.reconcile(this.agents);
        this.ready = true;
        this.chat.openFromLink();
        this.openRoute();
        this.reopenOnReturn();
        this.chat.syncAgent();
        this.chat.agentsSnapshot();
        void this.storage
          .set("agents", {
            agents: this.agents,
            machines: this.machines,
            boxes: this.boxes,
            approvalDefaults: this.approvalDefaults,
          })
          .then(() => {
            this.agentsCursor = { epoch: m.epoch, v: m.v };
          });
        void this.flush();
        this.boxSends.pump(this);
        break;
      case "agents.delta": {
        const upsert = (m.upsert ?? []).map((a) => this.overLull(named(a))),
          remove = m.remove ?? [],
          previousKey = this.key,
          previousFilter = this.chat.filter,
          previousChatOn = this.chat.on;
        this.followMoves(upsert);
        // History has a row for an agent taken off the list, and none for one that's gone: the
        // hub says which, so it's asked again. A later question replaces one that's under way.
        const historyStale =
          this.route === "/history" &&
          (remove.length > 0 ||
            upsert.some(
              (a) =>
                a.removed &&
                !this.agents.find((b) => identity(a) === identity(b))?.removed,
            ));
        this.agents = this.agents
          .map((a) => upsert.find((b) => identity(a) === identity(b)) ?? a)
          .filter((a) => !remove.some((b) => identity(a) === identity(b)));
        for (const a of upsert)
          if (!this.agents.some((b) => identity(a) === identity(b)))
            this.agents = [...this.agents, a];
        if (m.lines) {
          const lines = new Map(m.lines.map((l) => [identity(l), l.line2]));
          this.agents = this.agents.map((a) => {
            const line2 = lines.get(identity(a));
            if (line2 === undefined) return a;
            const { line2: _, ...rest } = a;
            return line2 ? { ...rest, line2 } : rest;
          });
        }
        this.tasks.seen(upsert, this.now);
        // One that finishes while it's on screen is seen.
        this.seeResults();
        this.reconcileInputStatus();
        this.retireAnswered(upsert);
        this.closeAnswers(remove);
        if (m.machines) {
          // Only the ones that changed (api.md §2.3).
          const machines = new Map(this.machines.map((x) => [x.m, x]));
          const known = machines.size;
          for (const machine of m.machines) machines.set(machine.m, machine);
          this.machines = [...machines.values()];
          // A snapshot lists them by ID: a new one goes to its place there.
          if (machines.size > known)
            this.machines.sort((a, b) => (a.m < b.m ? -1 : 1));
        }
        if (m.boxUpsert || m.boxRemove) {
          // Each comes whole (api.md §2.9) and keeps its place; a new one goes last (protocol.ts).
          const boxes = new Map(this.boxes.map((b) => [b.box, b]));
          for (const box of m.boxUpsert ?? []) {
            boxes.set(box.box, box);
            if (box.phase !== "running") this.boxLogins.forgetRestart(box.box);
          }
          for (const id of m.boxRemove ?? []) boxes.delete(id);
          this.boxesListed([...boxes.values()], m.boxRemove ?? []);
        }
        if (m.approvalDefaults) this.approvalDefaults = m.approvalDefaults;
        if (historyStale) this.searchHistory();
        if (
          (this.opened && this.deletedBox) ||
          this.key !== previousKey ||
          this.chat.filter !== previousFilter ||
          this.chat.on !== previousChatOn
        )
          this.openRoute();
        this.reopenOnReturn();
        this.chat.openFromLink();
        this.chat.syncAgent();
        void this.chat.flushHeld();

        this.push.reconcile(this.agents);
        this.agentStart.listed(this);
        this.agentStops.listed(this);
        this.catchUps.listed(this);
        this.terminalWords.listed(this);
        this.boxSends.listed(this);
        this.continues.listed(this);
        void this.flush();
        this.boxSends.pump(this);
        void this.storage
          .set("agents", {
            agents: this.agents,
            machines: this.machines,
            boxes: this.boxes,
            approvalDefaults: this.approvalDefaults,
          })
          .then(() => {
            this.agentsCursor = { epoch: m.epoch, v: m.v };
          });
        break;
      }
      case "chat.peerRefs": {
        const key = peerRefKey(m, m.forCursor, m.forRequest);
        this.peerRefs.set(key, [...(this.peerRefs.get(key) ?? []), ...m.msgs]);
        break;
      }
      case "conv.page": {
        if (this.deleted.has(m.m)) break;
        if (m.re) this.opening.delete(m.re);
        const omitted = this.takePeerRefs(m, m.cursor, m.re);
        const id = conversationID(m.m, m.key),
          previous = this.pages.get(id);
        if (this.unavailableTranscript.get() === id)
          this.unavailableTranscript.set(undefined);
        if (this.boxRefusal.get()?.id === id) this.boxRefusal.set(undefined);
        const asked = this.before.get();
        const earlier = !!asked && !asked.refused && m.re === asked.re;
        if (earlier) this.before.set(undefined);
        if (this.opened && this.opened.id === m.re) this.opened.answered = true;
        const generationChanged =
          !!previous?.stream.gen && previous.stream.gen !== m.stream.gen;
        // Another parser version maps the same rows differently (D7).
        const versionChanged = !!previous && previous.stream.pv !== m.stream.pv;
        const oldRange = previous && transcriptRange(previous);
        const newRange = transcriptRange(m);
        const gap = !!(
          oldRange &&
          newRange &&
          (oldRange.end < newRange.start || newRange.end < oldRange.start)
        );
        if (earlier && (generationChanged || versionChanged || gap)) break;
        const replace = !!m.reset || generationChanged || versionChanged || gap;
        if (
          previous &&
          (m.reset?.reason === "truncated" || m.reset?.reason === "rewritten")
        ) {
          const receipts = this.pending.filter(
            (p) =>
              !p.echoSuperseded &&
              p.request.m === m.m &&
              (p.transcript?.key ??
                (p.request.kind === "text"
                  ? p.request.aim.conv
                  : undefined)) === m.key &&
              echoCovered(p, previous),
          );
          if (receipts.length) {
            const superseded = new Set(receipts);
            this.pending = this.pending.map((p) =>
              superseded.has(p) ? { ...p, echoSuperseded: true } : p,
            );
            void this.persistPending();
          }
        }
        const oldStartsFirst =
          oldRange && newRange ? oldRange.start <= newRange.start : !earlier;
        // `joins`: what the app has before the new page's start is still so.
        const from = Number(m.start.split(":").at(-1));
        const older =
          m.reset?.joins &&
          previous &&
          Number(previous.start.split(":").at(-1)) < from
            ? previous
            : undefined;
        const keep = replace ? older : previous;
        const page: Page = {
          ...m,
          start: keep && oldStartsFirst ? keep.start : m.start,
          startTime: keep && oldStartsFirst ? keep.startTime : m.startTime,
          fromStart: m.fromStart || !!keep?.fromStart,
          cursor: earlier ? (previous?.cursor ?? m.cursor) : m.cursor,
          more: earlier ? (previous?.more ?? m.more) : m.more,
          previousPrompt: replace
            ? m.previousPrompt
            : latestEventID(previous?.previousPrompt, m.previousPrompt),
          agents: { ...keep?.agents, ...m.agents },
          subagent: m.subagent ?? previous?.subagent,
          cleared: m.cleared ?? previous?.cleared,
          ...mergePeerChat(keep, m.events, m.peerChat, omitted),
          events: !replace
            ? mergeEvents(previous?.events ?? [], m.events)
            : older
              ? mergeEvents(
                  older.events.filter((e) => Number(e.id.split(":")[0]) < from),
                  m.events,
                )
              : m.events,
        };
        this.pages = new Map(this.pages).set(id, page);
        this.storePage(id, page);
        this.chat.syncPage(page);
        if (earlier) {
          // A page of nothing but steps brings no message: the one before it is asked for.
          if (
            asked.left > 0 &&
            !page.fromStart &&
            !m.events.some((e) => e.kind === "user" || e.kind === "text")
          )
            this.askEarlier(page, asked.left - 1);
        } else if (
          replace &&
          !m.reset?.joins &&
          asked?.refused &&
          asked.conv === id
        )
          // What was refused of the old page says nothing of this one.
          this.before.set(undefined);
        if (id === this.draftKey) {
          void this.chat.loadAllHistory();
          void this.loadPeerChat();
        }
        break;
      }
      case "conv.events": {
        if (!m.cursor) break;
        const omitted = this.takePeerRefs(m, m.cursor);
        const id = conversationID(m.m, m.key),
          page = this.pages.get(id);
        if (page) {
          const next = {
            ...page,
            stream: m.stream ?? page.stream,
            events: growEvents(page.events, m.events),
            cursor: m.cursor,
            agents: { ...page.agents, ...m.agents },
            subagent: m.subagent ?? page.subagent,
            ...mergePeerChat(page, m.events, m.peerChat, omitted),
            liveness: m.liveness ?? page.liveness,
          };
          this.pages = new Map(this.pages).set(id, next);
          this.storeGrowingPage(id, next);
          this.chat.syncPage(next);
          if (id === this.draftKey) {
            void this.chat.loadAllHistory();
            void this.loadPeerChat();
          }
        }
        break;
      }
      case "send.state": {
        const p = this.pending.find((p) => p.request.rid === m.rid);
        if (
          p &&
          m.state === "done" &&
          (p.request.kind === "interrupt" || p.request.kind === "keys")
        ) {
          this.finishInput(p, m);
          this.sendsSince = Math.max(this.sendsSince, m.version);
          void this.persistPending();
        } else if (p && m.state === "none") {
          // Crash between persisting and posting: retry the same identity and aim.
          this.updatePending(p, { state: "held" });
          void this.persistPending().then(() => this.flush());
        } else if (p && (!p.result || p.result.version <= m.version)) {
          this.updatePending(p, {
            result: m,
            state:
              m.state === "accepted" || m.state === "none"
                ? "sending"
                : m.state,
            ...(m.promptId ? { echo: m.promptId } : {}),
          });
          void this.persistPending().then(() => {
            this.sendsSince = Math.max(this.sendsSince, m.version);
          });
        }
        break;
      }
      case "box.send.state":
        this.boxSends.receive(this, m);
        this.boxStops.receive(m);
        this.boxAnswers.receive(this, m);
        break;
      case "screen.frame":
        this.frames = new Map(this.frames).set(identity(m), m);
        break;
      case "screen.diff": {
        const frame = this.frames.get(identity(m));
        if (frame?.rev === m.base) {
          const lines = [...frame.lines];
          for (const [row, runs] of m.set) lines[row] = runs;
          this.frames = new Map(this.frames).set(identity(m), { ...m, lines });
        } else
          this.send({
            t: "screen.refresh",
            id: this.id(),
            m: m.m,
            term: m.term,
          });
        break;
      }
      case "conv.text": {
        const request = this.fetching.get(m.re);
        if (request?.take) {
          this.fetching.delete(m.re);
          request.take(
            m.diff
              ? undefined
              : {
                  text: m.text,
                  end: m.offset + new TextEncoder().encode(m.text).length,
                  total: m.total,
                },
          );
        } else if (request) {
          const prior = this.fetched.get(request.handle);
          if (m.diff)
            this.fetched = new Map(this.fetched).set(request.handle, {
              diff: m.diff,
            });
          // Only what goes on from where the text here ends is added: a part asked for twice
          // comes twice.
          else if (m.offset === (prior?.loaded ?? 0))
            this.fetched = new Map(this.fetched).set(request.handle, {
              text: (m.offset ? (prior?.text ?? "") : "") + m.text,
              total: m.total,
              loaded: m.offset + new TextEncoder().encode(m.text).length,
            });
          this.fetching.delete(m.re);
        }
        break;
      }
      case "history.page":
        this.historyPage(m);
        break;
      case "devices":
        this.devices = m.devices;
        break;
      case "rules":
        this.rules = m.rules;
        break;

      case "err":
        if (m.re) {
          if (this.historyRead?.id === m.re) this.readHistory(undefined);
          const asked = this.before.get();
          if (asked && !asked.refused && m.re === asked.re) {
            // Said at the button, unless the page it was asked of has been replaced since.
            if (this.pages.get(asked.conv)?.start !== asked.start)
              this.before.set(undefined);
            else {
              this.before.set({ ...asked, refused: m.code });
              this.refusals.set(this.refusals.get() + 1);
            }
            break;
          }
          const fetched = this.fetching.get(m.re);
          this.fetching.delete(m.re);
          // Copy says at its button that it failed.
          if (fetched?.take) {
            fetched.take();
            break;
          }
          // A box's or the host's file is read for this, and refused as its opening is.
          if (fetched && isBoxTarget(fetched.m)) {
            this.error = boxReadText(m.code, fetched.m === boxMachine("host"));
            break;
          }
          const box = this.opened?.id === m.re && isBoxTarget(this.opened.m);
          if (this.opened?.id === m.re) {
            // Not for a machine the list still shows up: that would ask at every update. If
            // the link is gone, the list says so next, and that marks it.
            if (
              m.code === "machine_unreachable" &&
              !this.machineUp(this.opened.m)
            )
              this.opened.lost = true;
            this.unavailableTranscript.set(
              conversationID(this.opened.m, this.opened.key),
            );
            void this.chat.loadAllHistory();
            if (box)
              this.boxRefusal.set({
                id: conversationID(this.opened.m, this.opened.key),
                code: m.code,
              });
            if (box && passingRefusals.has(m.code)) this.askAgain(this.opened);
          }
          if (this.opening.delete(m.re) && m.code === "machine_unreachable")
            break;
          if (box) break;
        }
        if (
          m.code === "verification_pending" ||
          m.code === "verification_required"
        ) {
          const p = this.pending.find((p) => p.request.id === m.re);
          if (p) {
            this.updatePending(p, {
              state: "done",
              result: {
                t: "send.state",
                rid: p.request.rid,
                version: p.result?.version ?? 0,
                at: Date.now(),
                state: "done",
                outcome: "refused",
                reason: m.code,
              },
            });
            void this.persistPending();
          }
        }
        const restored =
          m.code !== "verification_pending" &&
          m.code !== "verification_required"
            ? this.restoreRejected(m.re)
            : undefined;
        // A rejected send whose text is back in the draft you are looking at says so at the
        // composer, until the next edit or switch. Anything else is the page's banner.
        if (
          restored &&
          restored !== "unplaced" &&
          restored === this.draftKey &&
          this.composerShown
        )
          this.sendNoteState.set({
            id: restored,
            entry: this.entryVersion,
            code: m.code,
          });
        else
          this.error =
            m.code === "verification_pending" ||
            m.code === "verification_required"
              ? "Check the original message’s delivery before sending it again."
              : restored === "unplaced"
                ? `${readRecoveryText(m.code)} Its conversation is gone, so the text couldn't go back to a draft; it stays in the send log.`
                : restored
                  ? `Not sent (${m.code}). Your text is back in its draft.`
                  : readRecoveryText(m.code);
        break;
    }
  }

  /** A send the hub rejected outright never happened: drop it, and give its text back to its
   * conversation's draft, below anything typed since (ux.md §5.3), so it is never lost. */
  private rejected = new Set<string>();
  private sendNoteState = new Signal.State<
    { id: string; entry: number; code: string } | undefined
  >(undefined);
  /** Whether the composer for the conversation on screen is there to edit its draft: an agent's
   * page with a live transcript, or one with chat or a push in hand. Not a read-only conversation. */
  get composerShown() {
    const a = this.agent;
    return (
      !!a &&
      (!!this.chat.route ||
        this.push.pending ||
        // A box agent's conversation is there after it ends, and the composer says why
        // nothing can be sent.
        isBoxTarget(a.m) ||
        (a.conv?.liveness !== "exited" && a.conv?.liveness !== "missing"))
    );
  }
  /** The note belongs to one draft: any change of the active conversation ends it. */
  private dropStaleNote() {
    const note = this.sendNoteState.get();
    if (!note) return;
    if (note.id !== this.draftKey) this.sendNoteState.set(undefined);
    else if (!this.composerShown) {
      // The same draft lost its composer after the rejection: the page says it instead.
      this.sendNoteState.set(undefined);
      this.error = `Not sent (${note.code}). Your text is back in its draft.`;
    }
  }
  /** The composer's note about a rejected send, while it still applies. */
  get sendNote() {
    const note = this.sendNoteState.get();
    return note &&
      note.entry === this.entryVersion &&
      note.id === this.draftKey &&
      this.composerShown
      ? `Not sent (${note.code}). Your text is back in the box.`
      : "";
  }
  /** "unplaced" when the text had nowhere to go back to; else the draft it went back to. */
  private restoreRejected(re: string | undefined): string | undefined {
    // Only the attempt in flight: a queued send was accepted, whatever an error now says.
    const p = this.pending.find(
      (p) =>
        p.request.id === re &&
        p.state === "sending" &&
        (p.request.kind === "text" || p.request.kind === "raw"),
    );
    if (!p || !("text" in p.request.payload)) return;
    this.rejected.add(p.request.rid);
    const { m } = p.request;
    // The conversation it was written in, captured at enqueue, even if the agent has moved on.
    const key =
      p.request.kind === "text" ? p.request.aim.conv : p.transcript?.key;
    if (!key) {
      // Nowhere to put it back: keep it in the send log, refused, with Edit.
      this.updatePending(p, {
        state: "done",
        result: {
          t: "send.state",
          rid: p.request.rid,
          version: p.result?.version ?? 0,
          at: Date.now(),
          state: "done",
          outcome: "refused",
        },
      });
      void this.persistPending();
      return "unplaced";
    }
    this.pending = this.pending.filter((row) => row !== p);
    void this.persistPending();
    const id = conversationID(m, key);
    const draft = this.drafts[id] ?? "";
    const text = p.request.payload.text;
    if (draft.includes(text)) return id;
    this.drafts = { ...this.drafts, [id]: draft ? `${draft}\n${text}` : text };
    this.storage.journalDrafts(this.drafts, [id]);
    void this.storage.set("drafts", this.drafts);
    return id;
  }
  private takePeerRefs(
    m: { m: string; key: string },
    cursor: string,
    re?: string,
  ) {
    const key = peerRefKey(m, cursor, re);
    const refs = this.peerRefs.get(key);
    this.peerRefs.delete(key);
    return refs;
  }

  private stopPeerChat() {
    this.peerRefs.clear();
    this.peerChatRequest = undefined;
    clearTimeout(this.peerChatRetry);
    this.peerChatRetry = undefined;
  }

  private async loadPeerChat() {
    const page = this.page;
    if (
      !page?.peerChatMissing?.length ||
      !this.authenticated ||
      !this.online ||
      this.peerChatRequest ||
      this.peerChatRetry
    )
      return;
    const id = conversationID(page.m, page.key);
    const msgs = page.peerChatMissing.slice(0, 50);
    const request = this.chat.request({
      t: "chat.get",
      id: this.id(),
      msgs,
      peer: { m: page.m, key: page.key },
    });
    this.peerChatRequest = request;
    const reply = await request;
    if (this.peerChatRequest !== request) return;
    this.peerChatRequest = undefined;

    const current = this.pages.get(id);
    if (
      !current?.peerChatMissing?.length ||
      current.stream.gen !== page.stream.gen
    ) {
      void this.loadPeerChat();
      return;
    }
    const result = reply?.t === "chat.page" ? reply : undefined;
    const records = result?.peerChat;
    const resolved = new Set(
      records
        ? msgs.filter((msg) => !result.more || Object.hasOwn(records, msg))
        : [],
    );
    if (resolved.size) {
      const facts = { ...current.peerChat };
      for (const msg of current.peerChatMissing)
        if (resolved.has(msg) && records?.[msg]) facts[msg] = records[msg];
      const next = {
        ...current,
        peerChat: facts,
        peerChatMissing: current.peerChatMissing.filter(
          (msg) => !resolved.has(msg),
        ),
      };
      this.pages = new Map(this.pages).set(id, next);
      this.storePage(id, next);
      void this.loadPeerChat();
    } else {
      this.peerChatRetry = setTimeout(() => {
        this.peerChatRetry = undefined;
        void this.loadPeerChat();
      }, 1_000);
    }
  }
  refreshPush() {
    const current = this.push.value;
    if (current)
      this.push.open({
        t: "push.open",
        url: typeof location === "undefined" ? current.route : location.href,
        ask: current.ask,
      });
    if (this.online)
      this.send({
        t: "resume",
        id: this.id(),
        ...this.resume(),
      });
    else this.transport?.connect();
  }
  private picturesRenewed = 0;
  /** Asks for the open conversation again, as its pictures' addresses expire. */
  renewPictures() {
    const since = Date.now() - this.picturesRenewed;
    if (!this.opened || !this.online || since < 30_000) return;
    this.picturesRenewed = Date.now();
    this.opened = undefined;
    this.openRoute();
  }
  private closingOver = false;
  /** Shows a file over the screen, in a history entry of its own. */
  openFile(file: FilePlace) {
    this.openUpon({ file });
  }
  /** Shows a presented change there. */
  openChange(change: ChangePlace) {
    this.openUpon({ change });
  }
  /** A folder that's browsed stays under what's opened: it lies on top, one step above the
   * folder, and another that's opened takes its place. */
  private openUpon(what: { file?: FilePlace; change?: ChangePlace }) {
    const files = this.files;
    if (!files) this.openOver(what);
    else
      this.openOver({ ...what, files, back: true }, !this.file && !this.change);
  }
  /** Browses a folder there. `step`: Back returns from it to what's there now. A folder gone to
   * from a folder is always a step. */
  openFiles(files: FilesPlace, step = false) {
    this.openOver(
      { files },
      step || (!!this.files && !this.file && !this.change),
    );
  }
  /** The folder that's browsed turned out to be another: a link led to it. */
  foundFolder(folder: string) {
    const files = this.files;
    if (files && !this.file && !this.change && files.folder !== folder)
      this.openOver({ files: { ...files, folder } });
  }
  /** One thing at a time is there: another takes its entry, or with `step` one on top of it. */
  private openOver(
    what: {
      file?: FilePlace;
      change?: ChangePlace;
      files?: FilesPlace;
      back?: boolean;
    },
    step = false,
  ) {
    const depth = this.over ? depthOf(history.state) : 0;
    const push = !depth || step;
    const { file, change, files, back } = what;
    history[push ? "pushState" : "replaceState"](
      {
        ...history.state,
        file,
        change,
        files,
        back,
        depth: push ? depth + 1 : depth,
      },
      "",
      location.href,
    );
    this.file = file;
    this.change = change;
    this.files = files;
    this.overBack = !!back;
  }
  /** How many history entries what's over the screen has: none with nothing there. */
  get overDepth() {
    return this.over ? depthOf(history.state) : 0;
  }
  /** Closes all that's over the screen. */
  closeOver() {
    this.goBack(this.overDepth);
  }
  /** Takes one step back there: from a file to its folder, or to the folder before. */
  backOver() {
    this.goBack(this.over ? 1 : 0);
  }
  private goBack(entries: number) {
    // Back happens a moment later. A second press until then would go back twice.
    if (!entries || this.closingOver) return;
    this.closingOver = true;
    history.go(-entries);
  }
  /** `replace` is for a screen that has become another: Back doesn't return to it. */
  navigate(path: string, replace = false) {
    // With a file or a change open, its entry becomes the new screen's: Back goes to what was
    // under it. The agent already on screen only has that to close.
    const over = this.over;
    if (over && path === this.route) return this.closeOver();
    this.file = this.change = this.files = undefined;
    this.entryVersion++;
    this.agentStops.quiet();
    this.contextKey = undefined;
    if (path !== this.route) this.push.clear();
    const params = new URLSearchParams(
      typeof location === "undefined" ? "" : location.search,
    );
    const scenario = params.get("scenario");
    const query =
      params.get("mock") === "1"
        ? `?mock=1${scenario ? `&scenario=${encodeURIComponent(scenario)}` : ""}`
        : "";
    this.returnOrigin = this.listOrigin;
    const next = this.nextOrigin;
    this.nextOrigin = undefined;
    this.listOrigin = next && `/a/${next.id}` === path ? next : undefined;
    history[replace || over ? "replaceState" : "pushState"](
      this.listOrigin ? { origin: this.listOrigin } : null,
      "",
      `${path}${query}`,
    );
    this.route = path;
    this.view = "transcript";
    if (this.agent?.unreadChat && this.chat.filter === "log")
      this.chat.setFilter("all");
    else this.openRoute();
  }
  /** The list row the current history entry's agent was opened from. It is kept in the entry,
   * so Back and Forward bring back their own. It decides the selected row. */
  listOrigin: ListOrigin | undefined =
    typeof history === "undefined" ? undefined : originOf(history.state);
  /** The origin of the entry just left, for returning focus to its row. */
  returnOrigin: ListOrigin | undefined;
  /** Set by a list row or shortcut just before it navigates. */
  nextOrigin: ListOrigin | undefined;
  resumeAgent(a: Agent) {
    if (a.box) this.send({ t: "agent.resume", id: this.id(), box: a.box });
  }
  setChatContext(key: string | undefined) {
    this.contextKey = key;
  }
  private machineUp(m: string) {
    return this.machines.find((x) => x.m === m)?.state === "up";
  }
  /** The hub reads a conversation only over a link to its machine, and a lost link ends the
   * watch without a word: ask again once the machine is back. */
  private reopenOnReturn() {
    const opened = this.opened;
    if (!opened) return;
    if (!this.machineUp(opened.m)) opened.lost = true;
    else if (opened.lost) {
      this.opened = undefined;
      this.openRoute();
    }
  }
  /** Reads the page this phone keeps of a conversation, so that it shows while its machine is
   * away. A page the hub sends meanwhile is newer, and stays. */
  private async restorePage(m: string, key: string) {
    const id = conversationID(m, key),
      signedIn = this.signedIn;
    if (!signedIn || this.pages.has(id)) return;
    const page = await this.storage.get<Page>(`page:${id}`);
    if (signedIn !== this.signedIn || this.pages.has(id)) return;
    if (!page || this.deleted.has(m) || legacyPage(page)) return;
    this.pages = new Map(this.pages).set(id, page);
    this.chat.syncPage(page);
    if (id !== this.draftKey) return;
    void this.chat.loadAllHistory();
    void this.loadPeerChat();
  }
  /** The waits for an agent's next record, its background work held meanwhile. */
  private lulls = new Map<string, ReturnType<typeof setTimeout>>();
  private forgetLulls() {
    for (const timer of this.lulls.values()) clearTimeout(timer);
    this.lulls.clear();
  }
  /** The record to show for an agent's new one: an idle agent whose background work has just
   * gone keeps it for a moment, so that nothing flashes before the turn that follows. */
  private overLull(a: Agent) {
    const id = identity(a);
    clearTimeout(this.lulls.get(id));
    this.lulls.delete(id);
    const before = this.agents.find((b) => identity(b) === id);
    if (!a.box || a.background || a.status !== "idle" || !before?.background)
      return a;
    this.lulls.set(
      id,
      setTimeout(() => {
        this.lulls.delete(id);
        // Only the held work goes: the agent may have changed meanwhile without a new record.
        this.agents = this.agents.map((b) => {
          if (identity(b) !== id) return b;
          const { background: _, ...rest } = b;
          this.tasks.seen([rest], this.now);
          return rest;
        });
        this.seeResults();
      }, lull),
    );
    return { ...a, background: before.background };
  }
  /** What a device's first list holds counts as seen: else all that ever finished reads Done. */
  private seeFirstList() {
    if (this.read[firstList]) return;
    const seen = this.agents
      .filter((a) => a.box)
      .map((a) => [resultsSeen(a), a.completionSeq] as const);
    this.read = {
      ...this.read,
      ...Object.fromEntries(seen),
      [firstList]: 1,
    };
    void this.storage.set("read", this.read);
  }
  /** The box's or host agent on screen has shown what it finished. */
  private seeResults() {
    const a = this.agent;
    if (!a?.box || !this.online) return;
    if (globalThis.document?.visibilityState === "hidden") return;
    const key = resultsSeen(a);
    const failed =
      a.driver?.state === "failed" && !this.read[failureSeen(a)]
        ? { [failureSeen(a)]: 1 }
        : undefined;
    if ((this.read[key] ?? 0) >= a.completionSeq && !failed) return;
    this.read = { ...this.read, [key]: a.completionSeq, ...failed };
    void this.storage.set("read", this.read);
  }
  openRoute() {
    // The conversation that was open may be left here.
    this.savePages();
    if (this.agent?.box && super.view === "screen") {
      this.setView("transcript");
      return;
    }
    this.chat.syncAgent();
    const m = this.deletedBox ? undefined : this.machine;
    const chat = this.view === "transcript" && this.chat.filter === "chat";
    const key = chat || this.agent?.transcript === false ? undefined : this.key;
    if (this.opened && (this.opened.m !== m || this.opened.key !== key)) {
      this.send({ t: "conv.close", m: this.opened.m, key: this.opened.key });
      this.opened = undefined;
      this.before.set(undefined);
    }
    if (chat) void this.chat.loadHistory();
    else void this.chat.loadAllHistory();
    if (m && key) void this.restorePage(m, key);
    if (m && key && this.online) {
      if (!this.opened || !this.ready) {
        const id = this.id();
        this.opened = { m, key, id };
        this.boxRefusal.set(undefined);
        this.opening.add(id);
        this.send({ t: "conv.open", id, m, key });
      }
      this.read = { ...this.read, [conversationID(m, key)]: this.now };
      void this.storage.set("read", this.read);
      void this.loadPeerChat();
    }
    // Also an agent with no conversation: a start that failed may have none.
    this.seeResults();
    if (this.route === "/history") this.searchHistory();
    else if (this.route.startsWith("/c/") && m && this.key && this.online)
      void this.continues.look(this, m, this.key);
    if (this.route === "/settings") {
      this.send({ t: "rules.get", id: this.id() });
      this.send({ t: "devices.list", id: this.id() });
    }
    this.syncScreen();
  }
  // A box agent has no terminal screen: its view is always the transcript,
  // whatever the URL, a shortcut or history asked for.
  override get view() {
    return this.agent?.box ? "transcript" : super.view;
  }
  override set view(value: "transcript" | "screen") {
    super.view = value;
  }
  setView(view: "transcript" | "screen") {
    if (view === "screen" && this.agent?.box) view = "transcript";
    this.view = view;
    const query = new URLSearchParams(location.search);
    if (view === "screen") query.set("view", "screen");
    else query.delete("view");
    history.replaceState(history.state, "", `${location.pathname}?${query}`);
    this.openRoute();
  }
  private stopScreen() {
    if (this.screenAgent)
      this.send({
        t: "screen.view",
        m: this.screenAgent.m,
        term: this.screenAgent.term,
        on: false,
        rate: "normal",
      });
    this.screenAgent = undefined;
  }
  private syncScreen() {
    this.stopScreen();
    const a = this.agent;
    const hidden = typeof document !== "undefined" && document.hidden;
    if (a && this.online && this.view === "screen" && !hidden) {
      this.screenAgent = a;
      this.send({
        t: "screen.view",
        m: a.m,
        term: a.term,
        on: true,
        rate: this.slow ? "slow" : "normal",
      });
    }
    this.send({
      t: "presence",
      ...(a ? { m: a.m, term: a.term, view: this.view } : {}),
      visible: !hidden,
      active: !hidden,
    });
  }
  setScreenRate() {
    this.syncScreen();
  }
  clearLocal() {
    this.signedIn = undefined;
    clearTimeout(this.persistTimer);
    clearTimeout(this.saveTimer);
    this.saveTimer = undefined;
    this.unsaved.clear();
    this.stopPeerChat();
    this.agentsCursor = undefined;
    this.sendsSince = 0;
    this.device = undefined;
    this.chat.reset();
    this.drafts = {};
    this.held.clear();
    this.pending = [];
    this.inputNotices = {};
    this.interrupting = {};
    this.inputRequests.clear();
    this.inputStatuses.clear();
    for (const timer of this.interruptTimers.values()) clearTimeout(timer);
    this.interruptTimers.clear();
    this.forgetLulls();
    this.agents = [];
    this.approvalDefaults = [];
    this.machines = [];
    this.deleted.clear();
    this.boxAsks.reset();
    this.boxes = [];
    this.boxSupport = undefined;
    this.boxCreate.reset();
    this.boxLogins.reset();
    this.boxSends.reset();
    this.boxAnswers.reset();
    this.boxFiles.reset();
    this.commands.reset();
    this.pages = new Map();
    this.frames = new Map();
    this.ready = false;
    this.read = {};
    this.folded = { managed: true };
    this.stoppedKeptOpen.clear();
    this.fetched = new Map();
    this.copied.clear();
    this.history = [];
    this.historyFor = "";
    this.historyNext = "";
    this.historyPages = 1;
    this.readHistory(undefined);
    this.devices = [];
    this.rules = undefined;
    this.error = "";
    this.push.clear();
    this.agentStart.reset();
    this.boxResumes.reset();
    this.continues.reset();
    this.catchUps.reset();
    this.terminalWords.reset();
    this.agentStops.reset();
  }
  setDraft(text: string) {
    this.sendNoteState.set(undefined);
    this.agentStops.quiet();
    if (this.route === newAgent) this.agentStart.write(this, text);
    else this.writeDrafts({ ...this.drafts, [this.draftKey]: text });
  }
  /** A box agent that is told to be in another conversation than before takes along what is being
   * written to it, and the page of a subagent that still runs. What was written before its
   * conversation was known is under its page's address (`draftKey`), and comes along whenever
   * it's found there. */
  private followMoves(told: Agent[]) {
    for (const a of told) {
      const key = a.box && a.conv?.key,
        was = this.agents.find((b) => identity(b) === identity(a))?.conv?.key;
      if (!key) continue;
      const to = conversationID(a.m, key),
        address = `/a/${a.m}/${a.term}`;
      if (this.drafts[address]) this.moveDraft(address, to);
      this.boxFiles.move(this, address, to);
      if (!was || key === was) continue;
      const from = conversationID(a.m, was);
      this.moveDraft(from, to);
      this.boxFiles.move(this, from, to);
      const id = this.route.startsWith(`/c/local/${was}/`)
        ? this.route.split("/").at(-1)
        : undefined;
      if (id && a.background?.tasks?.some((task) => task.id === id)) {
        this.route = `/c/local/${key}/${id}`;
        history.replaceState(
          history.state,
          "",
          `${this.route}${location.search}`,
        );
      }
    }
  }
  /** Another tab may have heard first, and have moved, changed or sent what was written: what is
   * stored says so. What is still under `from` was written after, and goes to the end. */
  private moveDraft(from: string, to: string) {
    const stored = this.storage.draftJournal() ?? this.drafts;
    const { [from]: _, [to]: __, ...drafts } = this.drafts;
    const text = stored[from],
      there = stored[to];
    if (!text) {
      this.drafts = there === undefined ? drafts : { ...drafts, [to]: there };
      return;
    }
    this.writeDrafts(
      { ...drafts, [to]: [there, text].filter(Boolean).join("\n") },
      [from, to],
    );
  }
  /** Text put back into a conversation's field that isn't on screen. */
  putDraft(key: string, text: string) {
    this.writeDrafts({ ...this.drafts, [key]: text });
  }
  /** Changes a draft without writing it: what it takes out comes back if the app ends before
   * `keepDrafts`. */
  holdDraft(key: string, text: string) {
    this.held.add(key);
    this.drafts = { ...this.drafts, [key]: text };
  }
  keepDrafts() {
    this.writeDrafts(this.drafts, [...this.held]);
    this.held.clear();
  }
  private held = new Set<string>();
  /** Keeps, with the time, what is written on a prompt's card, or forgets it. */
  keepAnswer(key: string, written?: object) {
    // A card can write once more just after its question has gone, and the words with it.
    const a =
      written && this.agents.find((a) => key.startsWith(`ask:${identity(a)}/`));
    if (
      a &&
      asksByQuestions(a) &&
      this.boxAnswers.card(a, key.split("/").at(-2)!) !== "open"
    )
      return;
    const { at, ...kept } = JSON.parse(this.drafts[key] ?? "{}");
    if (JSON.stringify(kept) === JSON.stringify(written ?? {})) return;
    const drafts = { ...this.drafts };
    if (written) drafts[key] = JSON.stringify({ ...written, at: Date.now() });
    else delete drafts[key];
    this.writeDrafts(drafts);
  }
  /** What's written on a prompt's card is kept while the prompt is open. When a box agent's
   * question goes without having used it, the words go into that agent's field at once, below
   * what's there. A terminal's prompt takes them with it, as does an agent that is removed. An
   * agent the list only lacks may be late, as after a hub restart: its answers wait a day. */
  closeAnswers(removed: { m: string; term: string }[] = []) {
    const drafts = { ...this.drafts };
    for (const [key, value] of Object.entries(this.drafts)) {
      if (!key.startsWith("ask:")) continue;
      const of = (a: { m: string; term: string }) =>
        key.startsWith(`ask:${identity(a)}/`);
      const agent = this.agents.find(of);
      const { at, said } = JSON.parse(value) as { at: number; said?: string };
      if (removed.some(of)) delete drafts[key];
      else if (!agent) {
        if (Date.now() - at >= answerWait) delete drafts[key];
      } else if (!asksByQuestions(agent)) {
        if (!agent.ask || !key.startsWith(answerKey(agent, agent.ask.id)))
          delete drafts[key];
      } else {
        const id = key.split("/").at(-2)!;
        const card = this.boxAnswers.card(agent, id);
        if (card === "open") continue;
        delete drafts[key];
        if (card === "used" || !said) continue;
        const to = agent.conv?.key
          ? conversationID(agent.m, agent.conv.key)
          : `/a/${agent.m}/${agent.term}`;
        drafts[to] = below(drafts[to], said);
        this.boxAnswers.putThere(agent, id);
      }
    }
    if (
      Object.keys(this.drafts).some((key) => drafts[key] !== this.drafts[key])
    )
      this.writeDrafts(drafts);
  }
  private writeDrafts(
    drafts: Record<string, string>,
    keys = Object.keys({ ...this.drafts, ...drafts }).filter(
      (key) => this.drafts[key] !== drafts[key],
    ),
  ) {
    this.drafts = drafts;
    this.storage.journalDrafts(drafts, keys);
    clearTimeout(this.persistTimer);
    this.persistTimer = setTimeout(() => {
      void this.storage.set("drafts", this.drafts);
    }, 300);
  }
  /** A draft that has been sent from a screen that isn't a conversation's. */
  dropDraft(key: string) {
    const { [key]: _, ...rest } = this.drafts;
    this.drafts = rest;
    this.storage.journalDrafts(rest, [key]);
    void this.storage.set("drafts", rest);
  }
  private updatePending(p: Pending, changes: Partial<Pending>) {
    this.pending = this.pending.map((row) =>
      row.request.rid === p.request.rid ? { ...row, ...changes } : row,
    );
  }
  private persistPending() {
    return this.storage.set(
      "pending",
      this.pending.filter(
        (p) => p.request.kind !== "interrupt" && p.request.kind !== "keys",
      ),
    );
  }
  private async enqueue(
    input: SendInput,
    label: string,
    a = this.agent,
    resendOf?: string,
    origin: InputOrigin = "keys",
    chose?: string[],
    /** What's sent stands in a field, which keeps it if this answers nothing. */
    inField = false,
  ) {
    if (!a) return;
    const rid = uuid4();
    // An option answer names its option; a typed answer names nothing; answers to questions
    // arrive with the labels the card showed.
    if (
      !chose &&
      input.kind === "ask" &&
      !input.payload.answers &&
      input.payload.text === undefined
    )
      chose = [label];
    if (input.kind === "interrupt" || input.kind === "keys") {
      const id = identity(a);
      this.clearInputNotice(id);
      this.inputRequests.set(rid, {
        agent: id,
        status: a.status,
        origin,
        label: origin === "stop" ? "Stop" : label,
      });
      if (input.kind === "interrupt")
        this.interrupting = { ...this.interrupting, [id]: true };
    }
    const request: Send = {
      t: "send",
      id: this.id(),
      rid,
      m: a.m,
      term: a.term,
      clientAt: this.now,
      heldMs: 0,
      ...input,
      ...(resendOf ? { resendOf } : {}),
    };
    const key =
      input.kind === "text"
        ? input.aim.conv
        : input.kind === "raw"
          ? this.key
          : undefined;
    const gen = key
      ? this.pages.get(conversationID(a.m, key))?.stream.gen
      : undefined;
    const p: Pending = {
      request,
      label,
      ...(chose ? { chose } : {}),
      createdAt: Date.now(),
      state: "held",
      wasOffline: !this.online || this.push.pending,
      ...(key ? { transcript: { key, ...(gen ? { gen } : {}) } } : {}),
    };
    this.retireAnswers(request);
    this.pending = [...this.pending, p];
    const saved = await this.persistPending();
    // Neither saved nor able to go: queued, it would be sent later with its text still in the
    // field.
    const stays =
      saved === false &&
      inField &&
      (!this.online || !this.authenticated || this.push.pending) &&
      this.pending.some((x) => x.request.rid === rid && x.state === "held");
    if (stays) {
      this.pending = this.pending.filter((x) => x.request.rid !== rid);
      void this.persistPending();
      this.error = notSent(this.online);
      return;
    }

    void this.flush();
    return p;
  }
  // The field keeps its words until they are saved. Two presses before then must
  // send them once, without blocking a different draft or another agent.
  private submitting = new Set<string>();
  async compose(text = this.draft, resendOf?: string, preserveDraft = false) {
    const a = this.agent;
    if (!a) return;
    // The agent keeps its identity when /clear moves the draft.
    const key = JSON.stringify([identity(a), text]);
    if (this.submitting.has(key)) return;
    this.submitting.add(key);
    try {
      this.sendNoteState.set(undefined);
      this.agentStops.quiet();
      if (this.error === notSent(true) || this.error === notSent(false))
        this.error = "";
      if (this.chat.route) {
        if (new TextEncoder().encode(text).length > 16384) {
          this.error = "Too long to send from here, max 16 KB";
          return;
        }
        return this.chat.send(a, text, this.chat.chips);
      }
      // `/model` or `/effort` alone opens the picker, also while a question is open.
      if (
        !preserveDraft &&
        text === this.draft &&
        asksPicker(text) &&
        takesModel(this, a)
      ) {
        this.picking.set(`${a.m}/${a.term}`);
        return this.clearSent(this.draftKey, text);
      }
      // A message takes the agent's comments and, on Host, the draft's files. It can be only
      // those. A command of the harness's takes neither.
      const commands = this.commands.taken(this, a);
      const whole =
        a.box &&
        !preserveDraft &&
        text === this.draft &&
        !goesAlone(text, commands);
      // The line under the field says why.
      if (
        !preserveDraft &&
        this.boxAnswers.mode(a, text) !== "answer" &&
        commandTrouble(this, a, text)?.off
      )
        return;
      const files = whole ? this.boxFiles.of(this.draftKey) : [];
      const written = whole ? commentsOf(this, a) : [];
      if (files.length && (!takesFiles(this, a) || tooManyFiles(this, files)))
        return;
      if (
        written.length &&
        (!takesComments(this, a) || tooManyComments(this, text, written))
      )
        return;
      if (!this.key || (!text.trim() && !files.length && !written.length))
        return;
      if (new TextEncoder().encode(text).length > 16384) {
        this.error = "Too long to send from here, max 16 KB";
        return;
      }
      // A box agent's message is a `box.send`, with a list of its own (api.md §2.9).
      if (isBoxTarget(a.m)) {
        const draftKey = this.draftKey;
        const inField = !preserveDraft && this.drafts[draftKey] === text;
        // With a question open, what's written since it came answers it. A file or a comment
        // can't be part of an answer: with one, it's a message, which waits. So is a command.
        if (
          inField &&
          !isCommand(text, commands) &&
          !files.length &&
          !written.length &&
          this.boxAnswers.mode(a, text) === "answer"
        ) {
          const said = boxText(text);
          if (
            said.trim() &&
            this.boxAnswers.press(this, a, this.boxAnswers.current(a)!, {
              text: said,
            })
          )
            return this.clearSent(draftKey, text, a);
          return;
        }
        // Taken before anything is awaited: a second press finds them gone.
        const sent = files.length
          ? this.boxFiles.take(this, draftKey)
          : undefined;
        if (files.length && !sent) return;
        const comments = written.length ? takeComments(this, a) : undefined;
        if (
          !(await this.boxSends.press(
            this,
            a,
            text,
            inField || !!sent || !!comments,
            undefined,
            sent,
            comments,
          ))
        ) {
          if (sent) this.boxFiles.putBack(this, draftKey, sent);
          if (comments) putBackComments(this, a, comments);
          return;
        }
        // The message is saved, comments and all: the draft gives them up.
        if (comments) this.keepDrafts();
        if (!preserveDraft) return this.clearSent(draftKey, text, a);
        return;
      }
      let input: SendInput;
      if ((a.status === "unknown" || this.terminalInput) && !a.ask) {
        if (!this.frame) {
          this.setView("screen");
          this.error = "Check the screen, then tap Type.";
          return;
        }
        // The terminal takes one line at a time; keep the draft so it can be edited.
        if (/[\r\n]/.test(text)) {
          // Closing Keys only helps when it turns Type back into Send.
          this.error =
            this.terminalInput && a.status !== "unknown"
              ? "Type sends one line. Remove the line breaks, or close Keys to send it as a message."
              : "Type sends one line. Remove the line breaks.";
          return;
        }
        input = {
          kind: "raw",
          aim: { stable: this.frame.stable },
          payload: { text, submit: false },
        };
      } else
        input = {
          kind: "text",
          aim: {
            conv: this.key,
            lastPrompt: lastPrompt(
              this.page?.events ?? [],
              this.page?.previousPrompt,
            ),
            dialog: a.ask?.id ?? null,
          },
          payload: { text },
        };
      const draftKey = this.draftKey;
      const inField = !preserveDraft && this.drafts[draftKey] === text;
      // Capture the aim before the asynchronous durable write.
      const pending = await this.enqueue(
        input,
        text,
        a,
        resendOf,
        undefined,
        undefined,
        inField,
      );
      if (!pending) return;
      // A send already rejected while it was being written keeps its draft.
      const rejected = !!pending && this.rejected.has(pending.request.rid);
      if (!preserveDraft && !rejected)
        return this.clearSent(draftKey, text).then(() => pending);
      return pending;
    } finally {
      // Return clearSent without awaiting it. The field is already empty while
      // storage saves that change, so the next press is a new message.
      this.submitting.delete(key);
    }
  }
  /** Empties the field a message was sent from, also where the agent `a` has gone on in another
   * conversation meanwhile, and the field with it (followMoves). */
  private async clearSent(draftKey: string, text: string, a?: Agent) {
    const now =
      a && this.agents.find((b) => identity(a) === identity(b))?.conv?.key;
    if (now && this.drafts[draftKey] === undefined)
      draftKey = conversationID(a.m, now);
    if (this.drafts[draftKey] !== text) return;
    this.drafts = { ...this.drafts, [draftKey]: "" };
    this.storage.journalDrafts(this.drafts, [draftKey]);
    await this.storage.set("drafts", this.drafts);
  }
  answer(ask: Ask, option: string, label: string, text?: string) {
    if (text !== undefined) text = text.trim();
    const row = ask.options.find((o) => o.n === option);
    if (!row || !!row.needsText !== (text !== undefined)) return;
    if (
      text !== undefined &&
      (!text ||
        text.includes("\n") ||
        text.includes("\r") ||
        new TextEncoder().encode(text).length > 16384)
    ) {
      this.error = "Enter an answer, max 16 KB";
      return;
    }
    if (!this.push.checking && !this.askLocked)
      return this.enqueue(
        {
          kind: "ask",
          aim: { dialog: ask.id, hash: ask.hash },
          payload: { option, ...(text !== undefined ? { text } : {}) },
        },
        label,
      );
  }
  answerExact(
    ask: Ask,
    payload: Extract<SendInput, { kind: "ask" }>["payload"],
    label: string,
    chose?: string[],
  ) {
    if (!ask.inputSha || this.push.checking || this.askLocked) return;
    return this.enqueue(
      {
        kind: "ask",
        aim: {
          dialog: ask.id,
          inputSha: ask.inputSha,
          ...(ask.hold ? {} : { hash: ask.hash }),
        },
        payload,
      },
      label,
      undefined,
      undefined,
      "ask",
      chose,
    );
  }
  answerQuestions(ask: Ask, answers: AskAnswer[], chose: string[]) {
    return this.answerExact(ask, { answers }, "Send answers", chose);
  }
  /** The words of an answer receipt, without its time. "You" is this client's own record of
   * sending the answer, never a device name; the hub labels a structured answer "your answers"
   * (internal/hub/approvals/service.go, questionReceipt), which names nothing. */
  receipt(answered: NonNullable<Agent["answered"]>): {
    lead: string;
    label?: string;
  } {
    if (answered.elsewhere) return { lead: "Answered at the terminal" };
    const own = this.ownAnswer(answered.dialog);
    if (own) {
      if (own.typed) return { lead: "You typed an answer" };
      return own.chose.length
        ? { lead: "You chose", label: own.chose.join(", ") }
        : { lead: "You answered" };
    }
    if (answered.typed) return { lead: `${answered.by} typed an answer` };
    if (answered.label === "your answers")
      return { lead: `${answered.by} answered` };
    return { lead: `${answered.by} chose`, label: answered.label };
  }
  /** What this device sent for an Ask, if the hub took it: the labels it chose, or that it typed.
   * Only the hub's own word counts: `sending` (its input is in flight) or a delivered or
   * unconfirmed result. Our local "sending" also covers `accepted`, which a refusal can still
   * follow, and a cancelled, held, refused or expired attempt never answered. The hub's record
   * names no sender (service.go labels every structured answer "your answers"), so nothing in it
   * can stand in for that evidence. A finished attempt wins over one still sending. */
  private ownAnswer(
    dialog: string,
  ): { chose: string[]; typed: boolean } | undefined {
    const taken = this.pending.filter(
      (p) =>
        p.request.kind === "ask" &&
        p.request.aim.dialog === dialog &&
        !p.dismissed &&
        (p.result?.state === "sending" ||
          (p.result?.state === "done" &&
            (p.result.outcome === "delivered" ||
              p.result.outcome === "unconfirmed"))),
    );
    const p =
      taken.find((p) => p.result?.state === "done") ?? taken[taken.length - 1];
    if (!p || p.request.kind !== "ask") return;
    const { payload } = p.request;
    const typed = payload.answers
      ? payload.answers.every((a) => !a.picks.length)
      : payload.text !== undefined;
    return { chose: p.chose ?? [], typed };
  }
  private async flush() {
    if (
      this.flushing ||
      !this.online ||
      !this.authenticated ||
      this.push.pending
    )
      return;
    this.flushing = true;
    try {
      while (this.online) {
        const p = this.pending.find((p) => p.state === "held" && !p.dismissed);
        if (!p) break;
        const request = {
          ...p.request,
          heldMs: p.wasOffline ? Math.max(0, Date.now() - p.createdAt) : 0,
        };
        if (
          (p.request.kind === "keys" || p.request.kind === "interrupt") &&
          p.wasOffline
        ) {
          this.pending = this.pending.filter(
            (row) => row.request.rid !== p.request.rid,
          );
          this.inputRequests.delete(p.request.rid);
          this.interruptDone(identity(p.request));
          this.error =
            "Keys need a live connection. Check the screen and tap again.";
          continue;
        }
        this.updatePending(p, {
          state: "sending",
          request,
          ...(this.device === undefined ? {} : { sentAs: this.device }),
        });
        await this.persistPending();
        if (!this.online) {
          this.updatePending(p, { state: "held", wasOffline: true });
          await this.persistPending();
          break;
        }
        this.send(request);
      }
    } finally {
      this.flushing = false;
    }
  }
  checkDelivery(p: Pending) {
    p = this.pending.find((row) => row.request.rid === p.request.rid) ?? p;
    if (this.online)
      this.send({ t: "send.verify", id: this.id(), rid: p.request.rid });
  }
  async resend(p: Pending, confirmed = false) {
    p = this.pending.find((row) => row.request.rid === p.request.rid) ?? p;
    if (
      !confirmed ||
      !canSendAgain(p.result) ||
      p.request.kind !== "text" ||
      !this.agent ||
      identity(this.agent) !== identity(p.request) ||
      this.key !== p.request.aim.conv
    )
      return;
    await this.compose(
      p.request.payload.text,
      p.result?.state === "done" && p.result.outcome === "unknown"
        ? p.request.rid
        : undefined,
    );
  }
  retry(p: Pending) {
    const current = this.pending.find(
      (row) => row.request.rid === p.request.rid,
    );
    const a = this.agents.find(
      (agent) => identity(agent) === identity(p.request),
    );
    if (
      a &&
      current &&
      !current.dismissed &&
      current.request.kind === "text" &&
      current.result?.state === "done" &&
      current.result.outcome === "refused" &&
      current.result.reason === "conversation_moved"
    ) {
      const { aim, payload } = current.request;
      this.updatePending(current, { dismissed: true });
      void this.enqueue(
        {
          kind: "text",
          aim: {
            conv: aim.conv,
            lastPrompt: current.result.detail?.latest ?? aim.lastPrompt,
            dialog: null,
            confirmMoved: true,
          },
          payload,
        },
        payload.text,
        a,
      );
    }
  }
  cancel(p: Pending) {
    p = this.pending.find((row) => row.request.rid === p.request.rid) ?? p;
    if (p.state === "held") {
      this.updatePending(p, { dismissed: true, state: "done" });
      void this.persistPending();
    } else this.send({ t: "send.cancel", id: this.id(), rid: p.request.rid });
  }
  edit(p: Pending) {
    p = this.pending.find((row) => row.request.rid === p.request.rid) ?? p;
    this.setDraft([this.draft, p.label].filter(Boolean).join("\n"));
    this.updatePending(p, { dismissed: true });
    void this.persistPending();
  }
  fetchMore(handle: string) {
    if (!this.machine || !this.key || !this.online) return;
    const id = this.id();
    this.fetching.set(id, { handle, m: this.machine, key: this.key });
    this.send({
      t: "conv.fetch",
      id,
      m: this.machine,
      key: this.key,
      handle,
      offset: this.fetched.get(handle)?.loaded ?? 0,
      limit: 20480,
    });
  }
  /** All of a text the hub cut, for Copy. It's asked for in parts, and what's on screen stays as
   * it is. Never only a part of it: that is an error. */
  async wholeText(handle: string) {
    const had = this.readText(handle);
    if (had !== undefined) return had;
    const { machine: m, key } = this;
    let text = "",
      offset = 0;
    for (;;) {
      if (!m || !key || !this.online) throw new Error("offline");
      const id = this.id();
      const part = await new Promise<{
        text: string;
        end: number;
        total: number;
      } | void>((take) => {
        this.fetching.set(id, { handle, m, key, take });
        setTimeout(() => {
          this.fetching.delete(id);
          take();
        }, 20_000);
        this.send({
          t: "conv.fetch",
          id,
          m,
          key,
          handle,
          offset,
          limit: 20480,
        });
      });
      if (!part || (part.end <= offset && part.end < part.total))
        throw new Error("not read");
      text += part.text;
      offset = part.end;
      if (offset >= part.total) break;
    }
    this.copied.set(handle, text);
    return text;
  }
  /** All of a cut text, if it has been read. */
  readText(handle: string) {
    const shown = this.fetched.get(handle);
    return shown?.text !== undefined && shown.loaded! >= shown.total!
      ? shown.text
      : this.copied.get(handle);
  }
  /** Reads what is before the page on screen, unless that is on its way. A page with only
   * steps is followed at once by the one before it, five of them at most. */
  /** Reads the messages before those loaded. A reply that holds only steps is followed by up to
   * `more` further reads. */
  earlier(more = 4) {
    if (this.chat.filter === "chat") {
      void this.chat.loadHistory(true);
      return;
    }
    if (this.chatWithoutTranscript) {
      void this.chat.loadAllEarlier();
      return;
    }
    const page = this.page;
    if (page && this.online && !page.fromStart && !this.earlierPending)
      this.askEarlier(page, more);
  }
  private askEarlier(page: Page, left: number) {
    const id = this.id();
    this.before.set({
      re: id,
      conv: conversationID(page.m, page.key),
      start: page.start,
      left,
    });
    this.send({
      t: "conv.before",
      id,
      m: page.m,
      key: page.key,
      before: page.start,
      budget: { bytes: 65536, turns: 3 },
    });
  }
  keypress(
    key: Key,
    origin: InputOrigin = "keys",
    label = key === "Escape" ? "Esc" : key === "ctrl+c" ? "^C" : key,
  ) {
    const a = this.agent;
    if (!a || !this.online) return;
    if (key === "Escape" || key === "ctrl+c") {
      if (this.interruptPending) return;
      return this.enqueue(
        {
          kind: "interrupt",
          aim: { ...(a.conv ? { conv: a.conv.key } : {}) },
          payload: { key },
        },
        label,
        a,
        undefined,
        origin,
      );
    } else if (a.ask?.state !== "unknown" && (a.ask || this.frame)) {
      return this.enqueue(
        {
          kind: "keys",
          aim: a.ask
            ? { dialog: a.ask.id, exact: a.ask.exact }
            : { stable: this.frame!.stable },
          payload: { keys: [key], count: 1 },
        },
        label,
        a,
        undefined,
        origin,
      );
    }
  }
  toggleMachine(m: string) {
    this.setFold(m, !this.folded[m]);
  }
  /** Keeps how the user left a part of the list, or forgets it. */
  setFold(key: string, value: boolean | undefined) {
    const { [key]: _, ...rest } = this.folded;
    this.folded = value === undefined ? rest : { ...rest, [key]: value };
    void this.storage.set("folded", this.folded);
  }
  setRules(rules: Partial<Rules>) {
    this.send({ t: "rules.set", id: this.id(), rules });
  }
  setRecords(shown: boolean) {
    this.recordsShown = shown;
    void this.storage.set("recordsShown", shown);
  }
  setThinking(hidden: boolean) {
    this.thinkingHidden = hidden;
    void this.storage.set("thinkingHidden", hidden);
  }
}
