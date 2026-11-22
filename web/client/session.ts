import type { ClientMessage, HubMessage, Transport } from "../shared/protocol.ts";
import type { Authenticate } from "./auth.ts";

type Resume = Omit<Extract<ClientMessage, { t: "resume" }>, "t" | "id">;
/** Owns only the handshake. Apps retain their stores, outbox and view subscriptions. */
export class Session implements Transport {
  private messages = new Set<(m: HubMessage) => void>();
  private connections = new Set<(online: boolean) => void>();
  private unlisten: (() => void)[] = [];
  private generation = 0;
  private seq = 0;
  private ready = false;
  private started = false;
  private agents: Resume["agents"];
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
      if (!online) { this.generation++; this.ready = false; for (const fn of this.connections) fn(false); }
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
  send(m: ClientMessage) { if (!this.ready) throw Error("Session is not ready"); this.transport.send(m); }
  close() {
    this.started = false; this.ready = false; this.generation++;
    for (const off of this.unlisten) off();
    this.unlisten = []; this.transport.close();
    for (const fn of this.connections) fn(false);
  }
}
