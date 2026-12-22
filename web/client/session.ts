import type { ClientMessage, HubMessage, Transport } from "../shared/protocol.ts";
import type { Authenticate } from "./auth.ts";

type Resume = Omit<Extract<ClientMessage, { t: "resume" }>, "t" | "id">;
type Snapshot = Extract<HubMessage, { t: "agents.snapshot" }>;
type Page = Extract<HubMessage, { t: "agents.page" }>;
/** Owns the handshake and puts a paged list together, so apps only see whole ones. Apps retain their
 * stores, outbox and view subscriptions. */
export class Session implements Transport {
  private messages = new Set<(m: HubMessage) => void>();
  private connections = new Set<(online: boolean) => void>();
  private unlisten: (() => void)[] = [];
  private generation = 0;
  private seq = 0;
  private ready = false;
  private started = false;
  private agents: Resume["agents"];
  /** The pages of a list, held until its last one. */
  private list: Snapshot | undefined;
  private transport: Transport;
  private authenticate: Authenticate;
  private resume: () => Resume;
  private onError: (error: unknown) => void;
  constructor(transport: Transport, authenticate: Authenticate, resume: () => Resume = () => ({}), onError: (error: unknown) => void = () => {}) {
    this.transport = transport; this.authenticate = authenticate; this.resume = resume; this.onError = onError;
  }
  subscribe(fn: (m: HubMessage) => void) { this.messages.add(fn); return () => { this.messages.delete(fn); }; }
  onConnection(fn: (online: boolean) => void) { this.connections.add(fn); return () => { this.connections.delete(fn); }; }
  connect() {
    if (this.started) { if (!this.ready) this.transport.connect(); return; }
    this.started = true;
    this.unlisten = [this.transport.subscribe(m => this.receive(m)), this.transport.onConnection(online => {
      if (!online) { this.generation++; this.ready = false; this.list = undefined; for (const fn of this.connections) fn(false); }
    })];
    this.transport.connect();
  }
  private receive(m: HubMessage) {
    if (m.t === "hello") {
      const generation = ++this.generation;
      void this.authenticate(m).then(auth => {
        if (generation === this.generation && this.started) {
          try { this.transport.send(auth); } catch { /* A closing socket reconnects through the transport. */ }
        }
      }, error => {
        if (generation === this.generation && this.started) { this.close(); this.onError(error); }
      });
      return;
    }
    if (m.t === "welcome") {
      const resume = this.resume();
      this.agents = resume.agents;
      try { this.transport.send({ t: "resume", id: `~r${++this.seq}`, ...resume }); }
      catch { return; }
      this.ready = true;
      for (const fn of this.connections) fn(true);
      for (const fn of this.messages) fn(m);
      return;
    }
    if (m.t === "agents.snapshot" || m.t === "agents.page") {
      const whole = this.whole(m);
      if (!whole) return;
      m = whole;
    }
    if (m.t === "agents.snapshot" || m.t === "agents.delta") this.agents = { epoch: m.epoch, v: m.v };
    if (this.ready && m.t === "sends.more") {
      const resume = this.resume();
      // The hub resets *both* cursors on resume; retain the latest agents position.
      this.transport.send({ ...resume, ...(this.agents ? { agents: this.agents } : {}),
        t: "resume", id: `~r${++this.seq}`, sends: { since: m.since } });
      return;
    }
    if (this.ready) for (const fn of this.messages) fn(m);
  }
  /** The whole list, once its last page is in (api.md §2.9). A new snapshot starts over, and a page
   * of any other list is dropped. */
  private whole(m: Snapshot | Page): Snapshot | undefined {
    if (m.t === "agents.snapshot") this.list = { ...m };
    else if (this.list && m.epoch === this.list.epoch && m.v === this.list.v) {
      this.list.machines = this.list.machines.concat(m.machines ?? []);
      this.list.boxes = (this.list.boxes ?? []).concat(m.boxes ?? []);
      this.list.agents = this.list.agents.concat(m.agents ?? []);
    } else return;
    if (m.more) return;
    const list = this.list;
    this.list = undefined;
    delete list.more;
    return list;
  }
  send(m: ClientMessage) { if (!this.ready) throw Error("Session is not ready"); this.transport.send(m); }
  close() {
    this.started = false; this.ready = false; this.generation++; this.list = undefined;
    for (const off of this.unlisten) off();
    this.unlisten = []; this.transport.close();
    for (const fn of this.connections) fn(false);
  }
}
