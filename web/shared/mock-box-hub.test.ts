import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MockHub } from "./mockhub.ts";
import { boxMachine } from "./box-address.ts";
import { boxScenarios } from "./mock-box-hub.ts";
import { boxStatus, type BoxStatus } from "./box-status.ts";
import type { Fixtures } from "./mockhub.ts";
import type { Agent, Box, BoxSend, ClientMessage, HubMessage, Send } from "./protocol.ts";

const read = (name: string): unknown =>
  JSON.parse(readFileSync(new URL(`./fixtures/${name}.json`, import.meta.url), "utf8"));
const fixtures = {
  agents: read("agents"), claude: read("claude"), codex: read("codex"),
  asks: read("asks"), screens: read("screens"), fetch: read("fetch"),
} as Fixtures;
const flush = () => new Promise<void>((r) => setImmediate(r));
type Without<T> = T extends unknown ? Omit<T, "id"> : never;
type Snapshot = Extract<HubMessage, { t: "agents.snapshot" }>;

async function setup(scenario?: keyof typeof boxScenarios | "old-hub") {
  const hub = new MockHub(fixtures);
  if (scenario) hub.boxes.load(scenario);
  const transport = hub.transport("dev_phone"), messages: HubMessage[] = [];
  transport.subscribe((m) => messages.push(m));
  let n = 0;
  const connect = async () => {
    transport.send({ t: "auth", proto: 2, device: "dev_phone", sig: "mock", shell: "test" });
    transport.send({ t: "resume", id: `r${++n}` });
    await flush();
  };
  transport.connect();
  await connect();
  const welcome = messages.find((m) => m.t === "welcome")!;
  const snapshot = messages.find((m) => m.t === "agents.snapshot") as Snapshot;
  const request = async (q: Without<ClientMessage>) => {
    messages.length = 0;
    const id = `q${++n}`;
    transport.send({ ...q, id } as ClientMessage);
    await flush();
    return messages.find((m) => "re" in m && m.re === id)!;
  };
  /** "ok", the error code, or a send's state, outcome and reason. */
  const result = async (q: Without<ClientMessage>) => {
    const r = await request(q);
    if (r.t === "err") return r.code;
    if (r.t !== "send.state") return r.t;
    const last = messages.findLast((m) => m.t === "send.state" && m.rid === r.rid) as typeof r;
    return last.state === "done" ? last.reason ?? last.outcome : last.state;
  };
  const agent = (term: string) => hub.inspect().agents.find((a) => a.term === term)!;
  const box = (id: string) => hub.boxes.boxes.find((b) => b.box === id)!;
  return { hub, transport, messages, connect, welcome, snapshot, request, result, agent, box };
}
const prompt = (a: Agent, rid: string, text = "go"): Without<BoxSend> => ({
  t: "box.send", rid, box: a.box!.box, agent: a.term, clientAt: 0, heldMs: 0, kind: "text",
  aim: { conv: a.conv!.key }, payload: { text },
});
const interrupt = (a: Agent, rid: string, turn = ""): Without<BoxSend> => ({
  t: "box.send", rid, box: a.box!.box, agent: a.term, clientAt: 0, heldMs: 0, kind: "interrupt",
  aim: { turn }, payload: { key: "Escape" },
});
const bytes = (v: unknown) => new TextEncoder().encode(JSON.stringify(v)).length;

test("every box status has a scenario, a reason where it needs one, and fits its budget", async () => {
  const seen = new Set<BoxStatus>();
  for (const name of Object.keys(boxScenarios) as (keyof typeof boxScenarios)[]) {
    const { snapshot, welcome } = await setup(name);
    assert.ok(welcome.t === "welcome" && welcome.boxes && bytes(welcome) <= 1024);
    const [box] = snapshot.boxes!;
    const { status, why } = boxStatus(box!);
    seen.add(status);
    if (!["stopped", "starting", "running", "stopping"].includes(status)) assert.ok(why, name);
    assert.ok(bytes(box) <= 250, name);
    assert.ok(bytes({ t: "agents.delta", epoch: snapshot.epoch, v: 9999, upsert: [], remove: [], boxUpsert: [box] }) <= 400, name);
    const a = snapshot.agents.find((a) => a.box?.box === box!.box);
    assert.equal(!!a, name.startsWith("agent-"), name);
    if (a) {
      assert.deepEqual([a.m, a.term], [boxMachine(a.box!.box), a.box!.agent]);
      assert.ok(bytes({ driver: a.driver, turn: a.turn }) <= 200, name);
    }
  }
  // Deletion isn't built, so nothing stages it.
  assert.deepEqual([...seen].sort(), ["failed", "incomplete", "pending", "preparing", "recovering",
    "restart", "running", "starting", "stopped", "stopping"]);
  const longest: Box = { box: `b-${"a".repeat(26)}`, label: "x".repeat(64), harnesses: ["claude", "codex", "agy"],
    phase: "running", router: "recovering", reason: "stalled" };
  assert.ok(bytes(longest) <= 250);
});

test("create returns the same box for the same key and never recopies logins", async () => {
  const { hub, request, result, box, messages } = await setup();
  const create = { t: "box.create", key: "k1", label: "api", harnesses: ["codex", "claude"] } as const;
  const make = (change = {}) => request({ ...create, harnesses: [...create.harnesses], ...change });
  hub.boxes.failNext("no_login");
  const first = await make();
  assert.ok(first.t === "ok" && first.box);
  assert.deepEqual(first.noLogin, [".claude/.credentials.json"]);
  assert.deepEqual(messages.flatMap((m) => m.t === "agents.delta" ? m.boxUpsert!.map((b) => boxStatus(b).status) : []),
    ["preparing", "stopped"]);
  const again = await make();
  assert.deepEqual(again, { t: "ok", re: (again as { re: string }).re, box: first.box });
  assert.equal(await result({ ...create, harnesses: ["claude"] }), "rid_conflict");
  assert.equal(await result({ ...create, key: "k 2", harnesses: [] }), "bad_request");
  assert.equal(await result({ ...create, label: "", harnesses: [] }), "bad_request");

  hub.boxes.failNext("incomplete");
  for (let i = 0; i < 2; i++) {
    const r = await make({ key: "k3" });
    assert.ok(r.t === "err" && r.code === "box_failed" && r.detail?.reason === "incomplete");
    assert.equal(box(r.detail.box!).phase, "creating");
    assert.equal(await result({ t: "box.start", box: r.detail.box! }), "box_unavailable");
  }
  hub.boxes.failNext("pending_install");
  const pending = await make({ key: "k4" });
  assert.ok(pending.t === "err" && pending.detail?.reason === "pending_install");
  assert.equal(await result({ ...create, key: "k4", harnesses: [...create.harnesses] }), "ok");
  assert.equal(boxStatus(box(pending.detail.box!)).status, "stopped");
  assert.equal(hub.boxes.boxes.length, 3);
});

test("start and stop report failure and doubt, and a reconnect sees them", async () => {
  const { hub, transport, connect, messages, result, box } = await setup("stopped");
  const start = { t: "box.start", box: "b-scenario" } as const, stop = { ...start, t: "box.stop" } as const;
  hub.boxes.failNext("start_failed");
  assert.equal(await result(start), "box_failed");
  assert.equal(boxStatus(box("b-scenario")).status, "failed");
  hub.boxes.failNext("start_unconfirmed");
  assert.equal(await result(start), "outcome_unknown");
  assert.equal(box("b-scenario").reason, "start_unconfirmed");
  assert.equal(await result(start), "ok");
  assert.equal(await result(start), "ok");
  hub.boxes.failNext("stop_unconfirmed");
  assert.equal(await result(stop), "outcome_unknown");
  transport.setOnline(false);
  messages.length = 0;
  transport.setOnline(true);
  await connect();
  const snapshot = messages.find((m) => m.t === "agents.snapshot") as Snapshot;
  assert.equal(snapshot.boxes![0]!.reason, "stop_unconfirmed");
  assert.equal(await result(stop), "ok");
  assert.equal(await result(stop), "ok");
  assert.equal(await result({ ...stop, box: "b-none" }), "not_found");
});

test("start, prompt, Interrupt, Stop and Resume a box agent", async () => {
  const { hub, request, result, agent } = await setup("running");
  const start = { t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" } as const;
  assert.equal(await result({ ...start, key: "s0", harness: "codex" }), "not_supported");
  const started = await request(start);
  assert.ok(started.t === "ok" && started.agent);
  const id = started.agent, ref = { box: "b-scenario", agent: id };
  assert.deepEqual(await request(start), { ...started, re: "q4" });
  assert.equal(await result({ ...start, mode: "plan" }), "rid_conflict");

  assert.equal(await result(prompt(agent(id), "prompt-01")), "delivered");
  const turn = agent(id).turn!;
  assert.ok(turn);
  assert.equal(await result(prompt(agent(id), "prompt-02")), "queued");
  assert.equal(await result(interrupt(agent(id), "intr-0001", "t-old")), "turn_changed");
  assert.equal(await result(interrupt(agent(id), "intr-0002")), "turn_changed");

  const stop = { t: "agent.stop", key: "x1", box: ref } as const;
  assert.equal(await result({ t: "agent.resume", key: "u0", run: agent(id).driver!.run, box: ref }), "agent_state");
  assert.equal(await result(stop), "ok");
  assert.equal(await result(stop), "ok");
  assert.equal(await result({ ...stop, key: "x2" }), "agent_state");
  assert.deepEqual([agent(id).driver!.state, agent(id).outcome, agent(id).turn], ["stopped", "unknown", undefined]);
  // The held prompt was never written.
  assert.equal(hub.inspect().sends.find((s) => s.request.rid === "prompt-02")!.state.state, "done");
  assert.equal(await result({ t: "send.query", rids: ["prompt-02"] }), "agent_gone");
  assert.equal(await result(prompt(agent(id), "prompt-03")), "agent_gone");
  assert.equal(await result({ t: "send.verify", rid: "prompt-01" }), "not_supported");

  const resume = { t: "agent.resume", key: "u1", run: agent(id).driver!.run, box: ref } as const;
  assert.equal(await result({ ...resume, run: "j-old" }), "agent_state");
  hub.boxes.failNext("session_held");
  assert.equal(await result(resume), "session_held");
  hub.boxes.failNext("scan_incomplete");
  assert.equal(await result(resume), "scan_incomplete");
  assert.equal(await result({ ...resume, key: "u2", acceptIncompleteScan: true }), "ok");
  assert.equal(await result({ ...resume, key: "u2", acceptIncompleteScan: true }), "ok");
  assert.deepEqual([agent(id).driver!.state, agent(id).outcome, agent(id).status], ["live", undefined, "idle"]);
  assert.equal(await result(prompt(agent(id), "prompt-04")), "delivered");
  assert.equal(await result(interrupt(agent(id), "intr-0003", agent(id).turn)), "delivered");
  assert.equal(agent(id).turn, undefined);
  // A turn that ends by itself closes too.
  assert.equal(await result(prompt(agent(id), "prompt-05")), "delivered");
  assert.ok(agent(id).turn);
  hub.setStatus(boxMachine("b-scenario"), id, "idle");
  assert.equal(agent(id).turn, undefined);
});

test("a box that isn't taking work refuses, but still stops its agents", async () => {
  const { result, agent } = await setup("agent-stalled");
  const a = agent("a-scenario");
  assert.equal(await result(prompt(a, "prompt-01")), "box_unavailable");
  assert.equal(await result({ t: "agent.start", key: "s1", box: a.box!.box, harness: "claude" }), "box_unavailable");
  assert.equal(await result({ ...prompt(a, "keys-0001"), kind: "keys", aim: { stable: "" },
    payload: { keys: ["Enter"], count: 1 } } as unknown as Without<BoxSend>), "not_supported");
  assert.equal(await result({ t: "agent.stop", key: "x1", box: a.box! }), "ok");
});

test("discard approves the loss it was shown, on both streams", async () => {
  const { result, agent } = await setup("agent-loss");
  const box = agent("a-scenario").box!;
  assert.deepEqual(agent("a-scenario").driver!.loss, { id: "l-scenario", stdout: 4096, stderr: "unknown" });
  assert.equal(await result({ t: "agent.discard", box, loss: "l-old" }), "loss_changed");
  assert.equal(await result({ t: "agent.discard", box, loss: "l-scenario" }), "ok");
  assert.equal(await result({ t: "agent.discard", box, loss: "l-scenario" }), "ok");
  assert.equal(await result({ t: "agent.discard", box, loss: "l-other" }), "agent_state");
  assert.deepEqual([agent("a-scenario").driver!.loss, agent("a-scenario").driver!.resume], [undefined, true]);
});

test("a box address never reaches a terminal", async () => {
  const { hub, result, request, agent, messages } = await setup("agent-starting");
  const a = agent("a-scenario");
  assert.equal(a.m, "box:b-scenario");
  // A terminal whose machine is named like the box takes none of the box's input.
  assert.notEqual(a.m, a.box!.box);
  const input = { t: "send", m: a.m, term: a.term, clientAt: 0, heldMs: 0 } as const;
  const others = [
    { kind: "keys", aim: { stable: "" }, payload: { keys: ["Enter"], count: 1 } },
    { kind: "raw", aim: { stable: "" }, payload: { text: "y" } },
    { kind: "ask", aim: { dialog: "d", hash: "h" }, payload: { option: "1" } },
  ];
  const named = { t: "box.send", box: a.box!.box, agent: a.term, clientAt: 0, heldMs: 0 } as const;
  for (const [i, more] of others.entries()) {
    // Neither as a terminal send naming the box nor as a box send.
    assert.equal(await result({ ...input, rid: `other-0${i}`, ...more } as Without<Send>), "not_supported");
    assert.equal(await result({ ...named, rid: `boxed-0${i}`, ...more } as unknown as Without<BoxSend>),
      "not_supported");
  }
  assert.equal(await result({ ...prompt(a, "mixed-001"), m: "local" } as unknown as Without<BoxSend>),
    "bad_request");
  assert.equal(await result({ t: "screen.refresh", m: a.m, term: a.term }), "not_supported");
  assert.equal(messages.some((m) => m.t === "screen.frame"), false);
  assert.equal(await result({ t: "history.summaries", items: [{ m: a.m, key: a.conv!.key }] }), "not_supported");
  assert.equal(await result({ t: "chat.get", msgs: [], peer: { m: a.m, key: a.conv!.key } }), "not_supported");
  // A send that names a box never reaches the terminal its m and term point at.
  const real = hub.inspect().agents.find((t) => !t.box && t.conv)!, sent = hub.inspect().sends.length;
  for (const [i, more] of [{ box: a.box!.box }, { agent: a.term }, { box: undefined }].entries())
    assert.equal(await result({ t: "send", rid: `named-0${i}`, m: real.m, term: real.term, clientAt: 0, heldMs: 0,
      kind: "text", aim: { conv: real.conv!.key }, payload: { text: "leak" }, ...more } as unknown as Without<Send>), "bad_request");
  assert.equal(hub.inspect().sends.length, sent);
  // A terminal on a machine named like the box is a terminal, and the box's input isn't its.
  hub["addFixtureAgent"]({ ...real, m: a.box!.box, term: a.term });
  assert.equal(await result({ t: "approvals.set", m: a.m, term: a.term, hold: true }), "not_supported");
  assert.equal(await result({ t: "agent.manage", m: "local", term: "claude", managed: true,
    by: { m: a.m, term: a.term } }), "not_supported");
  assert.equal(await result({ t: "send.verify", rid: "boxed-00" }), "not_supported");
  assert.equal(messages.some((m) => m.t === "screen.frame"), false);
  const state = await request(prompt(agent("a-scenario"), "prompt-01"));
  assert.ok(state.t === "send.state");
  assert.equal(messages.some((m) => m.t === "send.state" && ("m" in m || "term" in m)), false);
  // A status change gives it no dialog to answer.
  hub.setStatus(a.m, a.term, "blocked");
  assert.equal(agent("a-scenario").ask, undefined);
  // And a terminal send can't name a turn.
  const terminal = await request({ t: "send", rid: "intr-0001", m: "local", term: "claude", clientAt: 0,
    heldMs: 0, kind: "interrupt", aim: { turn: "t-1" }, payload: { key: "Escape" } } as unknown as Without<Send>);
  assert.ok(terminal.t === "err" && terminal.code === "bad_request");
});

test("a hub without boxes says nothing about them and refuses their messages", async () => {
  const { welcome, result } = await setup("old-hub");
  assert.equal(welcome.t === "welcome" && welcome.boxes, undefined);
  assert.equal(await result({ t: "box.create", key: "k1", label: "api", harnesses: [] }), "bad_request");
});
