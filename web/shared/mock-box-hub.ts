import { boxMachine } from "./box-address.ts";
import type {
  Agent, Box, BoxHarness, BoxReason, ClientMessage, ErrorCode, HubMessage, Reason, Send,
} from "./protocol.ts";

/** The mock hub's box messages (docs/design/api.md §2.9). Nothing here runs. */
export type BoxReply =
  | Omit<Extract<HubMessage, { t: "ok" }>, "re">
  | Omit<Extract<HubMessage, { t: "err" }>, "re">;
export type BoxFailure =
  | "incomplete" | "pending_install" | "no_login" | "start_failed" | "start_unconfirmed"
  | "stop_unconfirmed" | "session_held" | "scan_incomplete";
export interface BoxHost {
  agents(): Agent[];
  now(): number;
  /** Adds an agent with an empty conversation. */
  add(agent: Agent): void;
  changed(agent: Agent): void;
  boxChanged(box: Box): void;
  resumed(agent: Agent): void;
}
type Request = Extract<ClientMessage,
  { t: "box.create" | "box.start" | "box.stop" | "agent.start" | "agent.stop" | "agent.resume" | "agent.discard" }>;
type Scene = { box: Pick<Box, "phase" | "router" | "reason">; agent?: Partial<Agent> };

const running = { phase: "running" } as const;
const driver = (state: NonNullable<Agent["driver"]>["state"], more: Partial<NonNullable<Agent["driver"]>> = {}) =>
  ({ driver: { state, run: "j-scenario", ...more } });
/** `?mock=1&scenario=box-<name>`: one box, and for `agent-` names one agent in it. */
export const boxScenarios = {
  preparing: { box: { phase: "creating" } },
  incomplete: { box: { phase: "creating", reason: "incomplete" } },
  pending: { box: { phase: "stopped", reason: "pending_install" } },
  stopped: { box: { phase: "stopped" } },
  failed: { box: { phase: "stopped", reason: "start_failed" } },
  exited: { box: { phase: "stopped", reason: "exited" } },
  starting: { box: { phase: "starting" } },
  "start-unconfirmed": { box: { phase: "starting", reason: "start_unconfirmed" } },
  running: { box: running },
  recovering: { box: { ...running, router: "recovering" } },
  stalled: { box: { ...running, router: "recovering", reason: "stalled" } },
  restart: { box: { ...running, router: "restart" } },
  stopping: { box: { phase: "stopping" } },
  "stop-unconfirmed": { box: { phase: "stopping", reason: "stop_unconfirmed" } },
  "agent-question": { box: running, agent: { ...driver("live"), status: "blocked", turn: "t-scenario",
    questions: ["Which generator?", "Which theme?"].map((question, i) =>
      ({ id: `q-scenario-${i}`, since: 0, parts: [{ question, options: [{ label: "One" }, { label: "Two" }] }] })) } },
  "agent-starting": { box: running, agent: driver("starting") },
  "agent-failed": { box: running, agent: driver("failed", { reason: "start_failed" }) },
  "agent-unconfirmed": { box: running, agent: driver("unconfirmed", { reason: "start_unconfirmed" }) },
  "agent-exit-unknown": { box: running, agent: driver("unconfirmed", { reason: "exit_unknown" }) },
  "agent-stopping": { box: running, agent: driver("stopping") },
  "agent-outcome-unknown": { box: running, agent: { ...driver("stopped", { resume: true }), outcome: "unknown" } },
  "agent-session-moved": { box: running, agent: { status: "idle", ...driver("live", { reason: "session_moved" }) } },
  "agent-stalled": { box: { ...running, router: "recovering", reason: "stalled" }, agent: driver("live", { reason: "stalled" }) },
  "agent-loss": { box: running, agent: driver("stopping", { loss: { id: "l-scenario", stdout: 4096, stderr: "unknown" } }) },
} satisfies Record<string, Scene>;

const fail = (code: ErrorCode, detail?: { reason?: string; box?: string }): BoxReply =>
  ({ t: "err", code, msg: code, ...(detail ? { detail } : {}) });
const ok = (result: { box?: string; agent?: string; noLogin?: string[] } = {}): BoxReply => ({ t: "ok", ...result });

export class MockBoxes {
  boxes: Box[];
  /** Undefined is a hub without box support. */
  harnesses: BoxHarness[] | undefined = [
    { kind: "claude", name: "Claude Code", agents: true },
    { kind: "codex", name: "Codex", agents: false },
  ];
  private host: BoxHost;
  private keys = new Map<string, { sig: string; box: string; agent?: string }>();
  private discarded = new Set<string>();
  private failure: BoxFailure | undefined;
  private n = 0;
  constructor(host: BoxHost, boxes: Box[]) {
    this.host = host;
    this.boxes = boxes;
  }
  /** Makes the next box request that can end this way do so. */
  failNext(failure: BoxFailure) {
    this.failure = failure;
  }
  private take(...wanted: BoxFailure[]) {
    const failure = this.failure;
    if (!failure || !wanted.includes(failure)) return;
    this.failure = undefined;
    return failure;
  }
  load(name: keyof typeof boxScenarios | "old-hub") {
    if (name === "old-hub") {
      this.harnesses = undefined;
      return;
    }
    const scene: Scene = boxScenarios[name];
    const box: Box = { box: "b-scenario", label: name, harnesses: ["claude"], ...scene.box };
    this.boxes.push(box);
    this.host.boxChanged(box);
    if (scene.agent) this.host.add({ ...this.agent(box.box, "a-scenario", "claude"), ...scene.agent });
  }
  private agent(box: string, term: string, kind: string): Agent {
    const now = this.host.now();
    return {
      m: boxMachine(box), term, box: { box, agent: term }, kind, name: term,
      harnessName: this.harnesses?.find((h) => h.kind === kind)?.name ?? kind,
      conv: { key: `${kind}/${term}`, liveness: "live" },
      status: "unknown", since: now, completionSeq: 0, queued: 0, stale: false, asOf: now,
    };
  }
  private set(box: Box, phase: Box["phase"], reason?: BoxReason) {
    box.phase = phase;
    delete box.router;
    if (reason) box.reason = reason;
    else delete box.reason;
    this.host.boxChanged(box);
  }
  /** A handle of the hub's own, new for every turn: never one the box or the app chose. */
  openTurn() {
    return `t-mock${++this.n}`;
  }
  /** The harness asks in an open turn, or withdraws an open question. */
  question(term: string, change: { ask: string } | { withdraw: string }) {
    const a = this.host.agents().find((a) => a.box?.agent === term);
    if (!a?.turn) throw Error("No open turn");
    const open = a.questions ?? [];
    const questions = "ask" in change
      ? [...open, { id: `q-mock${++this.n}`, since: this.host.now(), parts: [{ question: change.ask }] }]
      : open.filter((q) => q.id !== change.withdraw);
    if (questions.length) a.questions = questions;
    else delete a.questions;
    a.status = questions.length ? "blocked" : "working";
    this.host.changed(a);
  }
  /** A run ends. An open turn gets no result, and the session can be resumed. */
  private end(a: Agent) {
    if (a.turn || a.status === "working" || a.status === "blocked") a.outcome = "unknown";
    delete a.turn;
    delete a.questions;
    a.status = "unknown";
    a.driver = { state: "stopped", run: a.driver?.run ?? `j-${a.term}`, resume: true };
    this.host.changed(a);
  }
  /** Why a box agent can't take this input. */
  refusal(a: Agent, q: Send): Reason | undefined {
    const box = this.boxes.find((b) => b.box === a.box?.box);
    if (box?.phase !== "running" || box.router) return "box_unavailable";
    const state = a.driver?.state ?? "live";
    if (a.outcome === "unknown" || state !== "live" && state !== "starting") return "agent_gone";
    if (q.kind === "interrupt" && (!a.turn || (q.aim as { turn?: string }).turn !== a.turn)) return "turn_changed";
    return;
  }
  handle(device: string, q: ClientMessage): BoxReply | undefined {
    if (!/^(box\.(create|start|stop)|agent\.(start|stop|resume|discard))$/.test(q.t)) return;
    // An older hub doesn't know the message.
    if (!this.harnesses) return fail("bad_request");
    const r = q as Request;
    if ("key" in r && r.key !== undefined && !/^[\w-]{1,64}$/.test(r.key)) return fail("bad_request");
    switch (r.t) {
      case "box.create": return this.create(device, r);
      case "box.start":
      case "box.stop": return this.power(r.box, r.t === "box.start");
      case "agent.start": return this.start(device, r);
      default: return this.act(device, r);
    }
  }
  private create(device: string, q: Extract<Request, { t: "box.create" }>): BoxReply {
    const bytes = new TextEncoder().encode(q.label).length;
    const harnesses = [...new Set(q.harnesses)].sort();
    if (!bytes || bytes > 64 || !harnesses.every((h) => this.harnesses!.some((known) => known.kind === h)))
      return fail("bad_request");
    const key = `${device}/create/${q.key}`;
    const sig = JSON.stringify([q.label, harnesses]);
    const old = this.keys.get(key);
    if (old && old.sig !== sig) return fail("rid_conflict");
    let box = this.boxes.find((b) => b.box === old?.box);
    let failure: BoxFailure | undefined;
    if (!box) {
      box = { box: `b-mock${++this.n}`, label: q.label, harnesses, phase: "creating" };
      this.keys.set(key, { sig, box: box.box });
      this.boxes.push(box);
      this.host.boxChanged(box);
      failure = this.take("incomplete", "pending_install", "no_login");
      if (failure === "incomplete") this.set(box, "creating", "incomplete");
      else this.set(box, "stopped", failure === "pending_install" ? "pending_install" : undefined);
    } else if (box.reason === "pending_install") this.set(box, "stopped");
    if (box.reason === "incomplete" || box.reason === "pending_install")
      return fail("box_failed", { box: box.box, reason: box.reason });
    return ok({ box: box.box, ...(failure === "no_login" ? { noLogin: [".claude/.credentials.json"] } : {}) });
  }
  private power(id: string, on: boolean): BoxReply {
    const box = this.boxes.find((b) => b.box === id);
    if (!box) return fail("not_found");
    if (box.phase === "creating" || box.phase === "deleting")
      return fail("box_unavailable", { reason: box.reason ?? "preparing" });
    if (on) {
      if (box.phase === "running") return ok();
      this.set(box, "starting");
      const failure = this.take("start_failed", "start_unconfirmed");
      if (failure === "start_failed") {
        this.set(box, "stopped", "start_failed");
        return fail("box_failed", { box: id, reason: "start_failed" });
      }
      if (failure) {
        this.set(box, "starting", "start_unconfirmed");
        return fail("outcome_unknown");
      }
      this.set(box, "running");
      return ok();
    }
    if (box.phase === "stopped") return ok();
    this.set(box, "stopping");
    if (this.take("stop_unconfirmed")) {
      this.set(box, "stopping", "stop_unconfirmed");
      return fail("outcome_unknown");
    }
    for (const a of this.host.agents())
      if (a.box?.box === id && a.driver?.state !== "stopped" && a.driver?.state !== "failed") this.end(a);
    this.set(box, "stopped");
    return ok();
  }
  private start(device: string, q: Extract<Request, { t: "agent.start" }>): BoxReply {
    const box = this.boxes.find((b) => b.box === q.box);
    if (!box) return fail("not_found");
    const key = `${device}/start/${q.box}/${q.key}`;
    const sig = JSON.stringify([q.t, q.harness, q.folder, q.mode, q.model]);
    const old = this.keys.get(key);
    if (old) return old.sig === sig ? ok({ box: old.box, agent: old.agent! }) : fail("rid_conflict");
    if (box.phase !== "running" || box.router)
      return fail("box_unavailable", { reason: box.router ?? box.phase });
    if (!box.harnesses.includes(q.harness) || !this.harnesses!.some((h) => h.kind === q.harness && h.agents))
      return fail("not_supported");
    const term = `a-mock${++this.n}`;
    const a: Agent = { ...this.agent(q.box, term, q.harness), ...(q.folder ? { cwd: q.folder } : {}) };
    a.driver = { state: "starting", run: `j-mock${this.n}` };
    this.keys.set(key, { sig, box: q.box, agent: term });
    this.host.add(a);
    const failure = this.take("start_failed", "start_unconfirmed");
    if (failure) {
      a.driver.state = failure === "start_failed" ? "failed" : "unconfirmed";
      a.driver.reason = failure === "start_failed" ? "start_failed" : "start_unconfirmed";
    } else {
      a.driver.state = "live";
      a.status = "idle";
    }
    this.host.changed(a);
    return ok({ box: q.box, agent: term });
  }
  private act(device: string, q: Extract<Request, { t: "agent.stop" | "agent.resume" | "agent.discard" }>): BoxReply {
    const { box: id, agent } = q.box;
    const a = this.host.agents().find((a) => a.box?.box === id && a.box.agent === agent);
    const box = this.boxes.find((b) => b.box === id);
    if (!a || !box) return fail("not_found");
    // Resume shares the start keys; stop is an input to the run.
    const key = "key" in q && q.key !== undefined
      ? `${device}/${q.t === "agent.stop" ? "stop" : "start"}/${id}/${q.key}` : undefined;
    const sig = JSON.stringify([q.t, agent, ...(q.t === "agent.resume" ? [q.run, q.acceptIncompleteScan] : [])]);
    const old = key ? this.keys.get(key) : undefined;
    if (old) return old.sig === sig ? ok() : fail("rid_conflict");
    // Stop and discard stay open while the box is recovering.
    if (box.phase !== "running" || q.t === "agent.resume" && box.router)
      return fail("box_unavailable", { reason: box.router ?? box.phase });
    const state = a.driver?.state ?? "live";
    const refused = () => fail("agent_state", { reason: state });
    if (q.t === "agent.discard") {
      const loss = a.driver?.loss;
      const done = `${id}/${agent}/${q.loss}`;
      if (!loss) return this.discarded.has(done) ? ok() : refused();
      if (loss.id !== q.loss) return fail("loss_changed");
      this.discarded.add(done);
      this.end(a);
      return ok();
    }
    if (q.t === "agent.stop") {
      if (state !== "live" && state !== "starting") return refused();
      this.keys.set(key!, { sig, box: id });
      a.driver = { state: "stopping", run: a.driver?.run ?? `j-${a.term}` };
      this.host.changed(a);
      if (this.take("stop_unconfirmed")) {
        a.driver = { ...a.driver, state: "unconfirmed", reason: "exit_unknown" };
        this.host.changed(a);
      } else this.end(a);
      return ok();
    }
    if (!a.driver?.resume || q.run !== undefined && q.run !== a.driver.run) return refused();
    const failure = this.take("session_held") ?? (q.acceptIncompleteScan ? undefined : this.take("scan_incomplete"));
    if (failure) return fail(failure as "session_held" | "scan_incomplete");
    if (key) this.keys.set(key, { sig, box: id });
    a.driver = { state: "live", run: `j-mock${++this.n}` };
    a.status = "idle";
    delete a.outcome;
    this.host.changed(a);
    this.host.resumed(a);
    return ok();
  }
}
