import type { ClientMessage, HubMessage, Transport } from "../shared/protocol.ts";
import { credentials } from "./storage.ts";
import { updateShell } from "./update.ts";

// Exhaustive at compile time; new hub types must be explicitly adopted.
const hubTypes: Record<HubMessage["t"], true> = {
  hello: true, welcome: true, pong: true, err: true, ok: true,
  "agents.snapshot": true, "agents.page": true, "agents.delta": true, "sends.more": true, "send.state": true, "box.send.state": true,
  "ask.detail": true,
  "elsewhere.words": true,
  "conv.page": true, "conv.events": true, "conv.moved": true, "conv.text": true,
  "history.page": true, "history.summaries": true, "screen.frame": true, "screen.diff": true,
  rules: true, devices: true,
  "chat.msg": true, "chat.page": true, "chat.ready": true, "chat.more": true, "chat.peerRefs": true, "blob.ready": true, "blob.states": true, "file.content": true, "file.ticket": true, "change.listed": true, "change.content": true, "change.deleted": true, "folder.listed": true, "folder.created": true,
};

export type CloseAction = "reconnect" | "pair" | "revoke" | "update";
export function closeAction(code: number): CloseAction {
  return code === 4401 ? "pair" : code === 4403 ? "revoke" : code === 4426 ? "update" : "reconnect";
}
/** Equal jitter, bounded to 30 seconds, including at very high attempt counts. */
export function backoff(attempt: number, random = Math.random): number {
  return Math.min(30_000, 500 * 2 ** Math.min(6, Math.max(0, attempt))) * (0.5 + random() * 0.5);
}
export interface Health {
  state: "connecting" | "connected" | "reconnecting" | "offline" | "pairing" | "revoked" | "update" | "closed";
  rtt: number | undefined;
  median: number | undefined;
  p90: number | undefined;
  failures: number;
  closeCode: number | undefined;
  error: string | undefined;
}
interface Options {
  url?: string;
  socket?: (url: string, protocol: string) => WebSocket;
  online?: () => boolean;
  visible?: () => boolean;
  network?: EventTarget;
  visibility?: EventTarget;
  clear?: () => Promise<unknown>;
  update?: () => Promise<unknown>;
  random?: () => number;
  shell?: string;
}
export class RealTransport implements Transport {
  private messages = new Set<(m: HubMessage) => void>();
  private connections = new Set<(online: boolean) => void>();
  private healthListeners = new Set<(health: Health) => void>();
  private ws: WebSocket | undefined;
  private retry: ReturnType<typeof setTimeout> | undefined;
  private heartbeat: ReturnType<typeof setInterval> | undefined;
  private probe: { id: string; timer: ReturnType<typeof setTimeout> } | undefined;
  private pending = new Map<string, number>();
  private samples: number[] = [];
  private started = false;
  private terminal = false;
  private ready = false;
  private seq = 0;
  private options: Options;
  health: Health = { state: "closed", rtt: undefined, median: undefined, p90: undefined, failures: 0, closeCode: undefined, error: undefined };
  constructor(options: Options = {}) {
    this.options = options;
  }
  subscribe(fn: (m: HubMessage) => void) { this.messages.add(fn); return () => { this.messages.delete(fn); }; }
  onConnection(fn: (online: boolean) => void) { this.connections.add(fn); return () => { this.connections.delete(fn); }; }
  onHealth(fn: (health: Health) => void) { this.healthListeners.add(fn); return () => { this.healthListeners.delete(fn); }; }
  private report(state: Health["state"]) {
    this.health = { ...this.health, state };
    for (const fn of this.healthListeners) fn({ ...this.health });
  }
  private isOnline = () => this.options.online?.() ?? navigator.onLine;
  private isVisible = () => this.options.visible?.() ?? document.visibilityState !== "hidden";
  private network = () => this.options.network ?? window;
  private visibility = () => this.options.visibility ?? document;
  private environment = () => {
    if (!this.started || this.terminal) return;
    if (!this.isOnline()) {
      this.disconnect(); this.report("offline");
    } else if (!this.isVisible()) {
      clearTimeout(this.retry);
    } else if (this.isVisible() && !this.ws) {
      clearTimeout(this.retry); this.open();
    } else if (this.ws && this.ready && !this.probe) {
      const id = this.ping();
      if (id) this.probe = { id, timer: setTimeout(() => this.timeout("Visibility heartbeat timeout"), 5000) };
    }
  };
  connect() {
    if (this.started && !this.terminal) return;
    if (this.terminal) {
      this.health = { ...this.health, failures: 0, closeCode: undefined, error: undefined };
    }
    this.started = true;
    this.terminal = false;
    this.network().addEventListener("online", this.environment);
    this.network().addEventListener("offline", this.environment);
    this.visibility().addEventListener("visibilitychange", this.environment);
    if (this.isOnline()) this.open(); else this.report("offline");
  }
  private open() {
    if (!this.started || this.terminal || this.ws || !this.isOnline() || !this.isVisible()) return;
    this.report(this.health.failures >= 3 ? "offline" : this.health.failures ? "reconnecting" : "connecting");
    const url = this.options.url ?? new URL("/v1/ws", location.origin).href.replace(/^http/, "ws");
    let ws: WebSocket;
    try { ws = (this.options.socket ?? ((u, p) => new WebSocket(u, p)))(url, "hub.v1"); }
    catch { this.schedule(); return; }
    this.ws = ws;
    this.heartbeat = setInterval(() => this.beat(), 20_000);
    ws.onmessage = event => {
      if (this.ws !== ws) return;
      let m: HubMessage;
      try { m = JSON.parse(String(event.data)) as HubMessage; } catch { this.timeout("Invalid JSON"); return; }
      if (!m || typeof m.t !== "string" || !Object.hasOwn(hubTypes, m.t)) return;
      if (m.t === "welcome") {
        this.ready = true;
        this.health.failures = 0;
        this.report("connected");
        for (const fn of this.connections) fn(true);
      }
      if (m.t === "pong" && m.re && this.pending.has(m.re)) {
        if (this.probe?.id === m.re) { clearTimeout(this.probe.timer); this.probe = undefined; }
        const rtt = performance.now() - this.pending.get(m.re)!;
        this.pending.delete(m.re);
        this.samples = [...this.samples.slice(-19), rtt];
        const sorted = [...this.samples].sort((a, b) => a - b);
        this.health = { ...this.health, rtt, median: sorted[Math.ceil(sorted.length / 2) - 1], p90: sorted[Math.ceil(sorted.length * 0.9) - 1] };
        this.report("connected");
      }
      for (const fn of this.messages) fn(m);
    };
    ws.onclose = event => {
      if (this.ws !== ws) return;
      this.ws = undefined; this.stopHeartbeat();
      for (const fn of this.connections) fn(false);
      this.health.closeCode = event.code;
      const action = closeAction(event.code);
      if (action === "reconnect") { this.schedule(); return; }
      this.terminal = true;
      if (action === "revoke") {
        void (this.options.clear ?? credentials.clear)().then(() => this.report("revoked"), error => {
          this.health.error = `Could not clear local credentials: ${String(error)}`;
          this.report("revoked");
        });
      } else if (action === "pair") this.report("pairing");
      else {
        this.report("update");
        void (this.options.update ?? (() => updateShell(this.options.shell ?? [...document.scripts].map(s => s.src).join("|"))))().catch(error => {
          this.health.error = `Could not update the shell: ${String(error)}`;
          this.report("update");
        });
      }
    };
    ws.onerror = () => { /* The browser follows errors with close. */ };
  }
  private schedule() {
    if (!this.started || this.terminal) return;
    this.health.failures++;
    this.report(!this.isOnline() || this.health.failures >= 3 ? "offline" : "reconnecting");
    if (this.isOnline() && this.isVisible()) this.retry = setTimeout(() => this.open(), backoff(this.health.failures - 1, this.options.random));
  }
  private beat() {
    if (!this.ready) { this.timeout("Handshake timeout"); return; }
    if (this.pending.size >= 2) { this.timeout("Heartbeat timeout"); return; }
    this.ping();
  }
  private ping() {
    const id = `~h${++this.seq}`;
    this.pending.set(id, performance.now());
    try { this.send({ t: "ping", id }); return id; }
    catch { return undefined; }
  }
  private timeout(reason: string) {
    const ws = this.ws;
    if (!ws) return;
    this.ws = undefined;
    this.stopHeartbeat();
    this.health.closeCode = 4400;
    for (const fn of this.connections) fn(false);
    this.schedule();
    ws.close(4400, reason);
  }
  send(message: ClientMessage) {
    if (!this.ws || this.ws.readyState !== 1) { this.timeout("Socket is closing"); throw Error("offline"); }
    this.ws.send(JSON.stringify(message));
  }
  private stopHeartbeat() {
    clearInterval(this.heartbeat); clearTimeout(this.probe?.timer); this.probe = undefined;
    this.pending.clear(); this.ready = false;
  }
  private disconnect() {
    clearTimeout(this.retry); this.stopHeartbeat();
    const ws = this.ws; this.ws = undefined;
    ws?.close();
    for (const fn of this.connections) fn(false);
  }
  close() {
    this.started = false;
    this.network().removeEventListener("online", this.environment);
    this.network().removeEventListener("offline", this.environment);
    this.visibility().removeEventListener("visibilitychange", this.environment);
    this.disconnect(); this.report("closed");
  }
}
