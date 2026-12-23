import { Signal } from "signal-polyfill";
import type {
  AttachLimits,
  ChatFilter,
  ChatMessage,
  ChatRequest,
  ChatSlot,
  ChatWindow,
} from "../shared/chat.ts";
import type {
  Agent,
  ClientMessage,
  HubMessage,
  Page,
} from "../shared/protocol.ts";
import { uuid4 } from "../shared/uuid.ts";
import { transcriptRange, type HubStore } from "./model.ts";
import { notSent } from "./storage.ts";

export function chatDeliveryHint(
  m: HubStore,
  agent: Agent | undefined,
  label: string,
) {
  if (agent?.stale) {
    const machine =
      m.machines.find((machine) => machine.m === agent.m)?.label ?? agent.m;
    return `${label} gets it when ${machine} is back`;
  }
  if (agent?.status === "working" || agent?.status === "blocked")
    return `${label} gets it when its turn ends`;
  return agent?.chat?.idleWake
    ? `${label} gets it now`
    : `${label} gets it at its next turn`;
}

export interface UploadChip {
  id: string;
  file: File;
  state: "uploading" | "ready" | "error";
  progress: number;
  blob?: string;
  error?: string | undefined;
}

type ChatSend = Extract<ChatRequest, { t: "chat.send" }>;
interface HeldChat {
  request: Omit<ChatSend, "id">;
  local: ChatMessage;
  since?: number;
}

export const holdMillis = 30 * 60_000;

type RequestReply = Extract<HubMessage, { re?: string }>;
type HistoryReply = Extract<HubMessage, { t: "chat.page" }>;
type HistoryRequest = Omit<
  Extract<ChatRequest, { t: "chat.history" }>,
  "t" | "id" | "m" | "term"
>;
type HistoryCursor = { before?: string; more: boolean; messages: Set<string> };
const ordinaryPageSize = 50;
const historyScope = (id: string, conv?: string) =>
  JSON.stringify(conv === undefined ? [id] : [id, conv]);
function chatOrder(a: ChatMessage, b: ChatMessage) {
  return (
    a.createdAt - b.createdAt || (a.thread === b.thread ? a.seq - b.seq : 0)
  );
}
const limits: AttachLimits = {
  imageBytes: 10 << 20,
  textBytes: 1 << 20,
  messageBytes: 20 << 20,
  perMessage: 10,
};

export class ChatModel {
  private filters = new Signal.State<Record<string, ChatFilter>>({});
  private rows = new Signal.State(new Map<string, ChatMessage>());
  private pending = new Signal.State<ChatMessage[]>([]);
  private held = new Signal.State<HeldChat[]>([]);
  private heldSnapshot = false;
  private flushing = false;
  private sendAttempts = new Map<string, Omit<ChatSend, "id">>();
  private tray = new Signal.State<Record<string, UploadChip[]>>({});
  private attempts = new Map<string, AbortController>();
  private versions = new Map<string, number>();
  private fetches = new Signal.State(new Set<string>());
  private requests = new Map<string, (reply?: RequestReply) => void>();
  private seenUpTo = new Map<string, string>();
  private histories = new Signal.State<Record<string, HistoryCursor>>({});
  private historyRequests = new Map<
    string,
    Promise<HistoryReply | undefined>
  >();
  private liveRows = new Set<string>();
  private historyLoading = new Signal.State(new Set<string>());
  private tails = new Signal.State(new Map<string, Set<string>>());
  private tailRequests = new Map<string, Promise<boolean>>();
  private tailCursors = new Map<string, string>();
  private completedWindows = new Map<string, Set<string>>();
  private undatedWindows = new Map<
    string,
    { signature: string; remaining: number }
  >();
  private activeWindows = new Set<string>();
  private generation = 0;
  private contextSlots = new Signal.State(
    new Map<string, ChatSlot & { machine: string }>(),
  );
  private lastLink = "";
  private notices = new Signal.State<Record<string, string>>({});
  private switches = new Signal.State<
    Record<string, { target?: boolean; acknowledged?: boolean; error?: string }>
  >({});
  private switchTimeout: ReturnType<typeof setTimeout> | undefined;
  private device = "";
  private boundary = new Signal.State<number | undefined>(undefined);
  limits = limits;

  private readonly host: HubStore;
  constructor(host: HubStore) {
    this.host = host;
  }
  get hasHeld() {
    return this.held.get().length > 0;
  }
  get since() {
    return this.boundary.get();
  }
  get deviceId() {
    return this.device;
  }
  get messages() {
    return this.rows.get();
  }
  get conversation() {
    const key = this.host.key ?? "";
    return this.agentRows.filter((row) => (row.conversation ?? "") === key);
  }
  get tailReady() {
    return (
      this.tails
        .get()
        .get(this.agentID)
        ?.has(this.host.key ?? "") ?? false
    );
  }
  private get agentRows() {
    const agent = this.agentID;
    return [...this.messages.values()]
      .filter((row) => row.peer.addr === agent)
      .sort(chatOrder);
  }
  get on() {
    return this.host.agent?.chat?.state === "on";
  }
  get filter() {
    return this.on ? (this.filters.get()[this.agentID] ?? "all") : "all";
  }
  get route() {
    return this.on && this.host.view === "transcript" && this.filter !== "log";
  }
  get chips() {
    return this.tray.get()[this.agentID] ?? [];
  }
  get notice() {
    return this.notices.get()[this.agentID] ?? "";
  }
  get switching() {
    return this.switches.get()[this.agentID];
  }
  private get chatScope() {
    return historyScope(this.agentID);
  }
  private get allScope() {
    return historyScope(this.agentID, this.host.key ?? "");
  }
  get history() {
    const page = this.histories.get()[this.chatScope];
    return page ? this.loadedHistory(this.agentRows, page) : [];
  }
  get allHistory() {
    return this.loadedHistory(
      this.conversation,
      this.histories.get()[this.allScope],
      true,
    );
  }
  private loadedHistory(
    rows: ChatMessage[],
    page?: HistoryCursor,
    includeTail = false,
  ) {
    const first = page?.before && this.messages.get(page.before);
    return rows.filter(
      (row) =>
        page?.messages.has(row.msg) ||
        (includeTail && row.dir === "out" && row.delivery.state !== "read") ||
        (this.liveRows.has(row.msg) &&
          (!page?.more || !first || chatOrder(first, row) <= 0)),
    );
  }
  get historyMore() {
    return this.histories.get()[this.chatScope]?.more ?? false;
  }
  get historyReady() {
    return this.histories.get()[this.chatScope] !== undefined;
  }
  get loadingHistory() {
    return this.historyLoading.get().has(this.chatScope);
  }
  get allHistoryMore() {
    return this.histories.get()[this.allScope]?.more ?? false;
  }
  get allHistoryReady() {
    return this.histories.get()[this.allScope] !== undefined;
  }
  get loadingAllHistory() {
    return this.historyLoading.get().has(this.allScope);
  }
  get agentID() {
    const a = this.host.agent;
    return a ? `${a.m}/${a.term}` : "";
  }
  get pendingCards() {
    return [
      ...this.agentRows.filter(
        (row) =>
          row.dir === "out" &&
          !row.deleted &&
          (row.delivery.state === "queued" ||
            row.delivery.state === "delivered"),
      ),
      ...this.localPending,
    ].sort(chatOrder);
  }
  get localPending() {
    return [
      ...this.pending
        .get()
        .filter(
          (m) => m.peer.addr === this.agentID && m.delivery.state === "sending",
        ),
      ...this.held
        .get()
        .flatMap((entry) =>
          entry.local.peer.addr === this.agentID &&
          !this.pending.get().some((row) => row.msg === entry.local.msg)
            ? [entry.local]
            : [],
        ),
    ].sort(chatOrder);
  }
  get localReceipts() {
    return this.pending
      .get()
      .filter(
        (m) => m.peer.addr === this.agentID && m.delivery.state !== "sending",
      );
  }
  async restore() {
    this.held.set((await this.host.storage.get<HeldChat[]>("heldChat")) ?? []);
    this.filters.set(
      (await this.host.storage.get<Record<string, ChatFilter>>(
        "chatFilters",
      )) ?? {},
    );
  }
  reset() {
    this.sendAttempts.clear();
    clearTimeout(this.switchTimeout);
    this.switches.set({});
    this.rows.set(new Map());
    this.pending.set([]);
    this.held.set([]);
    this.tray.set({});
    this.filters.set({});
    this.versions.clear();
    this.seenUpTo.clear();
    this.boundary.set(undefined);
    this.histories.set({});
    this.liveRows.clear();
    this.generation++;
    this.historyRequests.clear();
    this.historyLoading.set(new Set());
    this.tails.set(new Map());
    this.tailRequests.clear();
    this.tailCursors.clear();
    this.completedWindows.clear();
    this.undatedWindows.clear();
    this.activeWindows.clear();
    this.contextSlots.set(new Map());
    this.disconnect();
  }
  disconnect() {
    this.heldSnapshot = false;
    const attempts = this.attempts;
    for (const abort of attempts.values()) abort.abort();
    if (attempts.size) {
      const tray = this.tray.get();
      this.tray.set(
        Object.fromEntries(
          Object.entries(tray).map(([key, chips]) => [
            key,
            chips.map((chip) =>
              attempts.has(chip.id)
                ? { ...chip, state: "error", error: "failed" }
                : chip,
            ),
          ]),
        ),
      );
    }
    for (const resolve of this.requests.values()) resolve();
    this.requests.clear();
    this.fetches.set(new Set());
    this.seenUpTo.clear();
  }
  setFilter(filter: ChatFilter) {
    if (!this.on || this.filter === filter) return;
    this.filters.set({ ...this.filters.get(), [this.agentID]: filter });
    void this.host.storage.set("chatFilters", this.filters.get());
    this.host.openRoute();
  }
  openFromLink() {
    if (typeof location === "undefined" || !this.host.agent) return;
    const msg = new URLSearchParams(location.search).get("msg");
    if (!msg) return;
    const key = `${this.host.entryVersion}:${this.agentID}:${msg}`;
    if (key === this.lastLink) return;
    this.lastLink = key;
    if (this.filter === "log") this.setFilter("all");
    this.ensure([msg]);
  }
  receive(m: HubMessage): boolean {
    if ("re" in m && m.re) {
      const resolve = this.requests.get(m.re);
      if (resolve) {
        this.requests.delete(m.re);
        resolve(m);
        if (
          m.t === "err" ||
          m.t === "ok" ||
          m.t === "blob.ready" ||
          m.t === "file.content" ||
          m.t === "file.ticket" ||
          m.t === "elsewhere.words"
        )
          return true;
      }
    }
    switch (m.t) {
      case "welcome":
        this.limits = m.limits.attach ?? limits;
        this.device = m.device.id;
        return false;
      case "chat.msg":
        this.liveRows.add(m.msg.msg);
        this.put([m.msg], m.version);
        if (!m.re) this.boundary.set(Math.max(m.version, this.since ?? 0));
        return true;
      case "chat.page":
        if (m.msgs.length) this.put(m.msgs);
        return true;
      case "chat.ready":
        this.boundary.set(m.since);
        return true;
      case "chat.more":
        this.boundary.set(m.since);
        this.host.send({
          t: "resume",
          id: this.host.id(),
          ...this.host.resume(),
        });
        return true;
      default:
        return false;
    }
  }
  private put(msgs: ChatMessage[], version?: number) {
    const map = new Map(this.messages);
    for (const m of msgs) {
      const incoming = version ?? m.version;
      const previous = this.versions.get(m.msg);
      // HTTP capabilities may be refreshed by a fetch. A tombstone is final.
      if (map.get(m.msg)?.deleted && !m.deleted) continue;
      if (
        incoming !== undefined &&
        previous !== undefined &&
        previous > incoming
      )
        continue;
      if (incoming !== undefined) this.versions.set(m.msg, incoming);
      map.set(m.msg, m);
    }
    this.rows.set(map);
  }
  request(
    message:
      | (ChatRequest & { id: string })
      | Extract<ClientMessage, { t: "elsewhere.fetch" | "elsewhere.dismiss" }>,
  ): Promise<RequestReply | undefined> {
    if (!this.host.online) return Promise.resolve(undefined);
    return new Promise((resolve) => {
      const timeout = setTimeout(() => {
        this.requests.delete(message.id);
        resolve(undefined);
      }, 10_000);
      this.requests.set(message.id, (reply) => {
        clearTimeout(timeout);
        resolve(reply);
      });
      this.host.send(message);
    });
  }
  ensure(ids: string[]) {
    const fetching = this.fetches.get();
    const missing = [...new Set(ids)].filter(
      (id) => !this.messages.has(id) && !fetching.has(id),
    );
    if (!missing.length || !this.host.online) return;
    this.fetches.set(new Set([...fetching, ...missing]));
    for (let i = 0; i < missing.length; i += 50) {
      const msgs = missing.slice(i, i + 50);
      void this.request({ t: "chat.get", id: this.host.id(), msgs }).then(
        (reply) => {
          const next = new Set(this.fetches.get());
          for (const id of msgs) next.delete(id);
          this.fetches.set(next);
          if (reply?.t === "chat.page" && reply.more)
            this.ensure(
              msgs.filter((id) => !reply.msgs.some((m) => m.msg === id)),
            );
        },
      );
    }
  }
  syncAgent() {
    const a = this.host.agent;
    for (const [key, change] of Object.entries(this.switches.get())) {
      if (change.target === undefined) continue;
      const state = a?.chat?.state;
      if (
        key !== this.agentID ||
        state === undefined ||
        state === "unavailable" ||
        (change.acknowledged && (state === "on") === change.target)
      )
        this.finishSwitch(key);
    }
  }
  syncPage(page: Page) {
    const calls = new Map(
      page.events.flatMap((e) =>
        e.kind === "call" ? [[e.callId, e.id] as const] : [],
      ),
    );
    const current = this.contextSlots.get();
    const next = new Map(
      [...current].filter(
        ([, slot]) => slot.key !== page.key || slot.machine !== page.m,
      ),
    );
    for (const e of page.events) {
      if (e.kind !== "result" || !e.channel) continue;
      const event = calls.get(e.callId) ?? e.id;
      for (const row of e.channel.msgs) {
        if (row.owner)
          next.set(row.msg, { key: page.key, event, machine: page.m });
      }
    }
    if (
      current.size !== next.size ||
      [...next].some(
        ([id, slot]) =>
          current.get(id)?.event !== slot.event ||
          current.get(id)?.key !== slot.key ||
          current.get(id)?.machine !== slot.machine,
      )
    )
      this.contextSlots.set(next);
  }
  contextSlot(row: ChatMessage) {
    const slot = this.contextSlots.get().get(row.msg);
    const machine = row.peer.addr.slice(0, row.peer.addr.lastIndexOf("/"));
    return slot?.key === row.conversation && slot?.machine === machine
      ? slot
      : row.slot;
  }
  private fetchHistory(a: Agent, options: HistoryRequest) {
    return this.request({
      t: "chat.history",
      id: this.host.id(),
      m: a.m,
      term: a.term,
      ...options,
    });
  }
  private async fillTail(
    a: Agent,
    id: string,
    conv: string,
    generation: number,
  ) {
    const scope = historyScope(id, conv);
    if (this.tails.get().get(id)?.has(conv)) return true;
    const existing = this.tailRequests.get(scope);
    if (existing) return existing;
    const fetch = async () => {
      let before = this.tailCursors.get(scope);
      for (;;) {
        const reply = await this.fetchHistory(a, {
          tail: true,
          conv,
          ...(before ? { before } : {}),
        });
        if (generation !== this.generation || reply?.t !== "chat.page")
          return false;
        if (!reply.more) break;
        const next = reply.msgs.at(-1)?.msg;
        if (!next || before === next) return false;
        this.tailCursors.set(scope, next);
        if (this.agentID !== id || (this.host.key ?? "") !== conv) return false;
        before = next;
      }
      this.tailCursors.delete(scope);
      const tails = new Map(this.tails.get());
      tails.set(id, new Set([...(tails.get(id) ?? []), conv]));
      this.tails.set(tails);
      return true;
    };
    const request = fetch();
    this.tailRequests.set(scope, request);
    try {
      return await request;
    } finally {
      if (this.tailRequests.get(scope) === request)
        this.tailRequests.delete(scope);
    }
  }
  async loadAllHistory() {
    const a = this.host.agent,
      id = this.agentID;
    if (
      !a ||
      !this.host.online ||
      !this.host.authenticated ||
      !this.route ||
      this.filter !== "all" ||
      this.activeWindows.has(id)
    )
      return;
    const conv = this.host.key ?? "";
    const active = () =>
      this.agentID === id &&
      this.route &&
      this.filter === "all" &&
      (this.host.key ?? "") === conv;
    const generation = this.generation;
    this.activeWindows.add(id);
    let retry = false;
    try {
      if (!(await this.fillTail(a, id, conv, generation))) {
        retry = true;
        return;
      }
      while (active() && generation === this.generation && this.host.online) {
        const page = this.host.page;
        const scope = historyScope(id, conv);
        const history = this.histories.get()[scope];
        if (this.host.chatWithoutTranscript) {
          if (history) return;
          if (
            !(await this.pageHistory(a, scope, { conv, skipTails: [conv] }))
          ) {
            retry = true;
            return;
          }
          continue;
        }
        if (!page) return;
        const range = transcriptRange(page);
        const window: ChatWindow = {
          conv,
          start: range?.start ?? 0,
          end: range?.end ?? 0,
          fromStart: page.fromStart,
          ...(page.startTime !== undefined ? { since: page.startTime } : {}),
        };
        const signature = JSON.stringify([
          page.stream.gen,
          window.start,
          window.since,
          window.fromStart,
        ]);
        const completed = this.completedWindows.get(scope);
        if (history?.more === false || completed?.has(signature)) {
          this.ensure(
            page.events.flatMap((event) =>
              event.kind === "result"
                ? (event.channel?.msgs ?? [])
                    .filter((row) => row.owner)
                    .map((row) => row.msg)
                : [],
            ),
          );
          return;
        }
        const undated = !window.fromStart && window.since === undefined;
        const outstanding = this.undatedWindows.get(scope);
        const remaining = undated
          ? outstanding?.signature === signature
            ? outstanding.remaining
            : ordinaryPageSize
          : undefined;
        const reply = await this.pageHistory(a, scope, {
          window,
          skipTails: [conv],
          ...(remaining !== undefined ? { limit: remaining } : {}),
        });
        if (!reply) {
          retry = true;
          return;
        }
        const owed =
          remaining === undefined ? undefined : remaining - reply.msgs.length;
        if (reply.bounded || !reply.more || owed === 0) {
          this.undatedWindows.delete(scope);
          const done = completed ?? new Set<string>();
          done.add(signature);
          this.completedWindows.set(scope, done);
        } else if (owed !== undefined) {
          this.undatedWindows.set(scope, { signature, remaining: owed });
        }
      }
    } finally {
      if (generation === this.generation) this.activeWindows.delete(id);
      if (retry || (!active() && this.agentID === id))
        setTimeout(
          () => {
            if (this.agentID === id && this.generation === generation)
              void this.loadAllHistory();
          },
          retry ? 1000 : 0,
        );
    }
  }
  async loadHistory(earlier = false): Promise<boolean> {
    const a = this.host.agent;
    if (
      !a ||
      !this.host.online ||
      (earlier ? !this.historyMore : this.historyReady)
    )
      return false;
    return !!(await this.pageHistory(a, this.chatScope, {}));
  }
  async loadAllEarlier(): Promise<boolean> {
    const a = this.host.agent;
    const conv = this.host.key ?? "";
    if (!a || !this.host.online || !this.allHistoryMore) return false;
    return !!(await this.pageHistory(a, this.allScope, {
      conv,
      skipTails: [conv],
    }));
  }
  private pageHistory(
    a: Agent,
    scope: string,
    options: HistoryRequest,
  ): Promise<HistoryReply | undefined> {
    const active = this.historyRequests.get(scope);
    if (active) return active;
    const generation = this.generation;
    const page = this.histories.get()[scope];
    const before = page?.before;
    this.historyLoading.set(new Set([...this.historyLoading.get(), scope]));
    const request = this.fetchHistory(a, {
      ...options,
      ...(before ? { before } : {}),
    })
      .then((reply) => {
        if (generation !== this.generation || reply?.t !== "chat.page") return;
        const last = reply.msgs.at(-1)?.msg;
        if (reply.more && !reply.bounded && (!last || last === before)) return;
        const cursor = last ?? before;
        this.histories.set({
          ...this.histories.get(),
          [scope]: {
            ...(cursor ? { before: cursor } : {}),
            more: reply.more,
            messages: new Set([
              ...(page?.messages ?? []),
              ...reply.msgs.map((row) => row.msg),
            ]),
          },
        });
        return reply;
      })
      .finally(() => {
        if (this.historyRequests.get(scope) !== request) return;
        const loading = new Set(this.historyLoading.get());
        loading.delete(scope);
        this.historyLoading.set(loading);
        this.historyRequests.delete(scope);
      });
    this.historyRequests.set(scope, request);
    return request;
  }
  async setOn(on: boolean) {
    const a = this.host.agent,
      key = this.agentID;
    if (
      !a?.chat ||
      !this.host.online ||
      a.chat.state === "unavailable" ||
      this.switching?.target !== undefined
    )
      return;
    const change = { target: on };
    this.switches.set({ ...this.switches.get(), [key]: change });
    const reply = await this.request({
      t: "chat.set",
      id: this.host.id(),
      m: a.m,
      term: a.term,
      on,
    });
    if (this.switches.get()[key] !== change) return;
    if (reply?.t !== "ok") {
      this.finishSwitch(
        key,
        reply?.t === "err"
          ? (reply.detail?.reason ?? reply.code).replaceAll("_", " ")
          : "the hub did not respond",
      );
      return;
    }
    this.switches.set({
      ...this.switches.get(),
      [key]: { ...change, acknowledged: true },
    });
    this.switchTimeout = setTimeout(() => this.finishSwitch(key), 5000);
    this.syncAgent();
  }
  private finishSwitch(key: string, error?: string) {
    clearTimeout(this.switchTimeout);
    const next = { ...this.switches.get() };
    if (error) next[key] = { error };
    else delete next[key];
    this.switches.set(next);
  }
  seen(m: ChatMessage) {
    const a = this.host.agent;
    if (
      !a ||
      !this.on ||
      this.filter === "log" ||
      !this.host.online ||
      m.dir !== "in" ||
      m.peer.addr !== this.agentID ||
      m.delivery.state !== "queued" ||
      this.seenUpTo.get(this.agentID) === m.msg ||
      (typeof document !== "undefined" && document.hidden)
    )
      return;
    this.seenUpTo.set(this.agentID, m.msg);
    this.host.send({ t: "chat.seen", m: a.m, term: a.term, upTo: m.msg });
  }
  async send(a: Agent, body: string, attach: UploadChip[]) {
    const agent = `${a.m}/${a.term}`;
    if (
      (!body.trim() && attach.length === 0) ||
      attach.some((x) => x.state !== "ready")
    )
      return;
    const cid = uuid4();
    const local: ChatMessage = {
      msg: cid,
      thread: "",
      seq: 0,
      dir: "out",
      peer: { addr: agent, label: a.label || a.name },
      createdAt: Date.now(),
      body,
      attachments: [],
      awaitsReply: false,
      autoReply: false,
      delivery: { state: "sending", cancellable: false },
    };
    const request: Omit<ChatSend, "id"> = {
      t: "chat.send",
      cid,
      m: a.m,
      term: a.term,
      body,
      attachments: attach.flatMap((x) => (x.blob ? [x.blob] : [])),
    };
    const inField = this.host.draft === body;
    if (await this.submit(request, local, a.chat?.since, inField))
      this.finishDraft(agent, body, attach);
  }
  async retryMessage(message: ChatMessage) {
    const original = this.sendAttempts.get(message.msg);
    if (!original) return;
    this.sendAttempts.delete(message.msg);
    this.pending.set(
      this.pending.get().filter((row) => row.msg !== message.msg),
    );
    const cid = uuid4();
    const target = this.host.agents.find(
      (a) => a.m === original.m && a.term === original.term,
    );
    await this.submit(
      { ...original, cid },
      { ...message, msg: cid, createdAt: Date.now() },
      target?.chat?.since,
    );
  }
  private async submit(
    request: Omit<ChatSend, "id">,
    local: ChatMessage,
    since?: number,
    inField = false,
  ) {
    const cid = request.cid;
    this.host.retireAnswers(request);
    if (!this.host.online || !this.host.authenticated) {
      const saved = await this.persistHeld([
        ...this.held.get().filter((entry) => entry.request.cid !== cid),
        {
          request,
          local: { ...local, delivery: { state: "held", cancellable: true } },
          ...(since !== undefined ? { since } : {}),
        },
      ]);
      // Neither saved nor able to go: it isn't held, so its field keeps it.
      const offline = !this.host.online || !this.host.authenticated;
      if (saved === false && inField && offline) {
        void this.discardHeld(cid);
        this.host.error = notSent(this.host.online);
        return false;
      }
      return true;
    }
    local.delivery = { state: "sending", cancellable: false };
    this.pending.set([
      ...this.pending.get().filter((m) => m.msg !== cid),
      local,
    ]);
    const reply = await this.request({ ...request, id: this.host.id() });
    if (!this.pending.get().some((row) => row.msg === cid)) return false;
    if (reply?.t === "chat.msg") {
      this.pending.set(this.pending.get().filter((m) => m.msg !== cid));
      return true;
    } else {
      this.sendAttempts.set(cid, request);
      local.delivery = {
        state: "refused",
        reason: reply?.t === "err" ? reply.code : "connection_lost",
        cancellable: false,
      };
      this.pending.set(
        this.pending.get().map((m) => (m.msg === cid ? { ...local } : m)),
      );
      return false;
    }
  }
  private finishDraft(agent: string, body: string, attach: UploadChip[]) {
    const used = new Set(attach.map((chip) => chip.id));
    this.setChips(
      agent,
      (this.tray.get()[agent] ?? []).filter((x) => !used.has(x.id)),
    );
    if (this.agentID === agent && this.host.draft === body)
      this.host.setDraft("");
  }
  private persistHeld(rows: HeldChat[]) {
    this.held.set(rows);
    return this.host.storage.set("heldChat", rows);
  }
  private discardHeld(cid: string) {
    return this.persistHeld(
      this.held.get().filter((entry) => entry.request.cid !== cid),
    );
  }
  agentsSnapshot() {
    this.heldSnapshot = true;
    void this.flushHeld();
  }
  async flushHeld() {
    if (
      this.flushing ||
      !this.heldSnapshot ||
      !this.host.online ||
      !this.host.authenticated
    )
      return;
    this.flushing = true;
    try {
      for (const entry of this.held.get()) {
        if (!this.host.online || !this.host.authenticated) break;
        if (!this.held.get().includes(entry)) continue;
        const cid = entry.request.cid;
        const agent = this.host.agents.find(
          (a) => `${a.m}/${a.term}` === entry.local.peer.addr,
        );
        let reason = "",
          state: "expired" | "failed" | "refused" = "refused";
        if (Date.now() - entry.local.createdAt > holdMillis) {
          state = "expired";
          reason = "held_too_long";
        } else if (
          !agent?.chat ||
          agent.stale ||
          !this.host.machines.some(
            (machine) =>
              machine.m === entry.request.m && machine.state === "up",
          )
        ) {
          continue;
        } else if (agent.chat.state !== "on") {
          reason = "chat_off";
        } else if (entry.since !== agent.chat.since) {
          state = "failed";
          reason = "agent_restarted";
        } else {
          this.pending.set([
            ...this.pending.get(),
            {
              ...entry.local,
              delivery: { state: "sending", cancellable: false },
            },
          ]);
          const reply = await this.request({
            ...entry.request,
            id: this.host.id(),
          });
          this.pending.set(this.pending.get().filter((m) => m.msg !== cid));
          if (reply?.t === "chat.msg") {
            await this.discardHeld(cid);
            continue;
          }
          if (!reply || !this.host.online) break;
          reason = reply.t === "err" ? reply.code : "connection_lost";
        }
        if (state === "refused") this.sendAttempts.set(cid, entry.request);
        this.pending.set([
          ...this.pending.get(),
          { ...entry.local, delivery: { state, reason, cancellable: false } },
        ]);
        await this.discardHeld(cid);
      }
    } finally {
      this.flushing = false;
    }
  }
  async answer(msg: string, picks: number[], text: string) {
    const reply = await this.request({
      t: "chat.answer",
      id: this.host.id(),
      cid: uuid4(),
      msg,
      picks,
      text,
    });
    if (reply?.t === "chat.msg") return "";
    if (reply?.t === "err" && reply.code === "too_late") {
      await this.request({ t: "chat.get", id: this.host.id(), msgs: [msg] });
      return "Already answered";
    }
    return "Couldn't send answer. Try again.";
  }
  cancel(msg: string) {
    if (this.held.get().some((entry) => entry.request.cid === msg))
      return this.discardHeld(msg);
    return this.request({ t: "chat.cancel", id: this.host.id(), msg });
  }
  private setChips(key: string, chips: UploadChip[]) {
    this.tray.set({ ...this.tray.get(), [key]: chips });
  }
  private patchChip(key: string, id: string, patch: Partial<UploadChip>) {
    this.setChips(
      key,
      (this.tray.get()[key] ?? []).map((x) =>
        x.id === id ? { ...x, ...patch } : x,
      ),
    );
  }
  add(files: File[]) {
    const key = this.agentID;
    if (!key || !this.route) return;
    const available = this.limits.perMessage - this.chips.length;
    const next = files.slice(0, available).map((file) => ({
      id: uuid4(),
      file,
      progress: 0,
      state: "uploading" as const,
    }));
    if (files.length > available) {
      this.notices.set({
        ...this.notices.get(),
        [key]: `up to ${this.limits.perMessage} files per message`,
      });
      setTimeout(
        () => this.notices.set({ ...this.notices.get(), [key]: "" }),
        4000,
      );
    }
    this.setChips(key, [...this.chips, ...next]);
    for (const chip of next) void this.upload(key, chip);
  }
  remove(chip: UploadChip) {
    this.attempts.get(chip.id)?.abort();
    this.setChips(
      this.agentID,
      this.chips.filter((x) => x.id !== chip.id),
    );
  }
  retry(chip: UploadChip) {
    void this.upload(this.agentID, chip);
  }
  private async upload(key: string, chip: UploadChip) {
    const file = chip.file,
      abort = new AbortController();
    this.attempts.set(chip.id, abort);
    this.patchChip(key, chip.id, {
      state: "uploading",
      progress: 0,
      error: undefined,
    });
    try {
      const max = file.type.startsWith("text/")
        ? this.limits.textBytes
        : this.limits.imageBytes;
      if (
        file.size > max ||
        (this.tray.get()[key] ?? []).reduce((n, x) => n + x.file.size, 0) >
          this.limits.messageBytes
      )
        throw new Error("too_large");
      const sha256 = Array.from(
        new Uint8Array(
          await crypto.subtle.digest("SHA-256", await file.arrayBuffer()),
        ),
        (n) => n.toString(16).padStart(2, "0"),
      ).join("");
      if (abort.signal.aborted) return;
      const reply = await this.request({
        t: "blob.begin",
        id: this.host.id(),
        name: file.name,
        media: file.type,
        bytes: file.size,
        sha256,
      });
      if (abort.signal.aborted) return;
      if (reply?.t !== "blob.ready")
        throw new Error(reply?.t === "err" ? reply.code : "failed");
      if (!/^\/v1\/blob\/blb_[a-z2-7]{16}\?u=/.test(reply.put))
        throw new Error("failed");
      const url = reply.put;
      await new Promise<void>((resolve, reject) => {
        const xhr = new XMLHttpRequest();
        const stop = () => xhr.abort();
        abort.signal.addEventListener("abort", stop, { once: true });
        xhr.open("PUT", url);
        xhr.upload.onprogress = (ev) => {
          if (ev.lengthComputable)
            this.patchChip(key, chip.id, {
              progress: Math.round((ev.loaded / ev.total) * 100),
            });
        };
        xhr.onload = () => {
          if (xhr.status === 201) resolve();
          else {
            let code = "failed";
            try {
              code = JSON.parse(xhr.responseText).code ?? code;
            } catch {
              /* failed response */
            }
            reject(new Error(code));
          }
        };
        xhr.onerror = xhr.onabort = () => reject(new Error("failed"));
        xhr.onloadend = () => abort.signal.removeEventListener("abort", stop);
        xhr.send(file);
      });
      this.patchChip(key, chip.id, {
        state: "ready",
        progress: 100,
        blob: reply.blob,
      });
    } catch (err) {
      const error = err instanceof Error ? err.message : "failed";
      this.patchChip(key, chip.id, { state: "error", error });
    } finally {
      if (this.attempts.get(chip.id) === abort) this.attempts.delete(chip.id);
    }
  }
}
