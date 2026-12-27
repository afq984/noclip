import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createHash, randomBytes } from "node:crypto";
import { deflateRawSync } from "node:zlib";
import { MockHub } from "./mockhub.ts";
import { boxMachine } from "./box-address.ts";
import { boxLimits, encodedBytes, shownQuestions, snapshotPages } from "./box-budget.ts";
import { boxScenarios } from "./mock-box-hub.ts";
import { boxStatus, driverNote, type BoxStatus } from "./box-status.ts";
import { boxDropped, boxRecoveryText, boxRetryMs } from "./recovery.ts";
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

async function setup(scenario?: keyof typeof boxScenarios | "old-hub" | "off" | "host") {
  const hub = new MockHub(fixtures);
  if (scenario) hub.boxes.load(scenario);
  const transport = hub.transport("dev_phone"), messages: HubMessage[] = [];
  transport.subscribe((m) => messages.push(m));
  let n = 0;
  const connect = async () => {
    transport.send({ t: "auth", proto: 3, device: "dev_phone", sig: "mock", shell: "test" });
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
    if (r.t !== "send.state" && r.t !== "box.send.state") return r.t;
    const last = messages.findLast((m) => m.t === r.t && m.rid === r.rid) as typeof r;
    return last.state === "done" ? last.reason ?? last.outcome : last.state;
  };
  const agent = (term: string) => hub.inspect().agents.find((a) => a.term === term)!;
  const box = (id: string) => hub.boxes.boxes.find((b) => b.box === id)!;
  return { hub, transport, messages, connect, welcome, snapshot, request, result, agent, box };
}
/** A box rid for a readable name. */
const rid = (name: string) => "b" + createHash("sha256").update(name).digest("hex");
const prompt = (a: Agent, name: string, text = "go"): Without<BoxSend> => ({
  t: "box.send", rid: rid(name), box: a.box!.box, agent: a.term, clientAt: 0, heldMs: 0, kind: "text",
  aim: { run: a.driver!.run }, payload: { text },
});
const interrupt = (a: Agent, name: string, turn = ""): Without<BoxSend> => ({
  t: "box.send", rid: rid(name), box: a.box!.box, agent: a.term, clientAt: 0, heldMs: 0, kind: "interrupt",
  aim: { run: a.driver!.run, turn }, payload: { key: "Escape" },
});
const bytes = (v: unknown) => new TextEncoder().encode(JSON.stringify(v)).length;

test("every box status has a scenario, a reason where it needs one, and fits its budget", async () => {
  const seen = new Set<BoxStatus>();
  for (const name of Object.keys(boxScenarios) as (keyof typeof boxScenarios)[]) {
    const { snapshot, welcome } = await setup(name);
    assert.ok(welcome.t === "welcome" && welcome.boxes && bytes(welcome) <= 2048);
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
      // A failed start's words have limits of their own.
      const { error, original, ...driver } = a.driver ?? {};
      assert.ok(bytes({ driver, turn: a.turn }) <= 200 && bytes({ error, original }) <= 1100, name);
    }
  }
  // Deletion isn't built, so nothing stages it.
  assert.deepEqual([...seen].sort(), ["failed", "incomplete", "pending", "preparing", "recovering",
    "restart", "running", "starting", "stopped", "stopping"]);
});

/** An ID as long as the hub's: a prefix and 26 characters. */
const real = (prefix: string) => prefix + randomBytes(16).toString("hex").slice(0, 26);
const worstBox = (): Box => ({ box: real("b-"), label: "x".repeat(boxLimits.label), harnesses: ["claude", "codex", "agy"],
  phase: "stopping", router: "recovering", reason: "stop_unconfirmed" });
function realAgent(box: string, more: Partial<Agent> = {}): Agent {
  const term = real("a-");
  return { m: boxMachine(box), term, box: { box, agent: term }, kind: "claude", harnessName: "Claude Code", name: "claude",
    conv: { key: `claude/${"0".repeat(36)}`, liveness: "live" }, status: "idle", since: 1794016800000, completionSeq: 3,
    queued: 0, stale: false, asOf: 1794016800000, driver: { state: "live", run: real("j-") }, ...more };
}
const delta = (changes: object) =>
  ({ t: "agents.delta", epoch: real("e_"), v: 1234567, upsert: [], remove: [], ...changes });

test("box frames stay within their budgets with real IDs and hostile text", async () => {
  const box = worstBox();
  assert.ok(encodedBytes(box) <= 250 && encodedBytes(delta({ boxUpsert: [box] })) <= 400);
  assert.ok(encodedBytes(realAgent(box.box)) <= 600);
  const asked = shownQuestions(Array.from({ length: 64 }, (_, i) =>
    ({ id: real("q-"), since: 1794016800000, parts: [{ question: (i ? "\"" : "<\u2028&").repeat(5000) }] })));
  assert.ok(encodedBytes(asked.shown) <= boxLimits.questions && asked.more === 64 - asked.shown.length);
  assert.ok(asked.shown.length && asked.shown[0]!.clipped);
  // A short question with long options is over too, and is marked.
  const [long] = shownQuestions([{ id: real("q-"), since: 0,
    parts: [{ header: "h", question: "", options: [{ label: "x".repeat(2000) }] }] }]).shown;
  assert.ok(long!.clipped && encodedBytes(long) <= boxLimits.question);
  // Descriptions go first, then the longest question's text: headers and labels stay.
  const described = [{ label: "Yes", description: "why ".repeat(500) }, { label: "No" }];
  const [kept] = shownQuestions([{ id: real("q-"), since: 0, parts: [
    { header: "One", question: "Short?", options: described }, { question: "why ".repeat(500), options: described }] }]).shown;
  assert.deepEqual(kept!.parts.map((p) => p.options), [[{ label: "Yes" }, { label: "No" }], [{ label: "Yes" }, { label: "No" }]]);
  assert.deepEqual([kept!.parts[0]!.header, kept!.parts[0]!.question], ["One", "Short?"]);
  assert.ok(kept!.clipped && kept!.parts[1]!.question.length > 500 && encodedBytes(kept) <= boxLimits.question);
  assert.equal(kept!.moreParts, undefined);
  // Where the labels of all don't fit, questions go from the end, counted.
  const options = ["Keep it in SQLite (recommended)", "One JSON file per box", "Only in the hub's memory",
    "Somewhere else: I'll say"].map((label) => ({ label }));
  const [fewer] = shownQuestions([{ id: real("q-"), since: 0, parts: [0, 1, 2, 3].map((n) => (
    { header: `Choice ${n}`, question: "Where should the hub keep what it has read of each agent?", options })) }]).shown;
  assert.deepEqual([fewer!.parts.length, fewer!.moreParts, fewer!.parts[2]!.options], [3, 1, options]);
  assert.ok(fewer!.clipped && encodedBytes(fewer) <= boxLimits.question);
  assert.ok(bytes({ t: "presence", m: boxMachine(box.box), term: real("a-"), view: "transcript", visible: true,
    active: true }) <= 160);
  const worst = realAgent(box.box, { cwd: "d".repeat(boxLimits.folder), turn: real("t-"), outcome: "unknown",
    name: "n".repeat(boxLimits.name), startedBy: real("a-"),
    line2: { src: "reply", text: "x".repeat(200) }, background: { agents: 999, commands: 999 },
    driver: { state: "unconfirmed", run: real("j-"), reason: "start_unconfirmed", resume: true,
      loss: { id: "f".repeat(64), stdout: { from: "9".repeat(19), to: "9".repeat(19), damaged: false },
        stderr: { from: "9".repeat(19), to: null, damaged: false } } } });
  assert.ok(encodedBytes(worst) <= 1536, String(encodedBytes(worst)));
  assert.ok(encodedBytes(delta({ upsert: [{ ...worst, questions: asked.shown, moreQuestions: asked.more }] })) <= 4608);

  const { result } = await setup("running");
  const create = { t: "box.create", key: "k1", harnesses: ["claude"] } as const;
  for (const [i, label] of ["\"".repeat(33), "<".repeat(11), "a\nb"].entries())
    assert.equal(await result({ ...create, key: `b${i}`, harnesses: ["claude"], label }), "bad_request", label);
});

test("a long list comes in pages at one version, with no agent left out", () => {
  const box = worstBox();
  const questions = shownQuestions(Array.from({ length: 3 }, () =>
    ({ id: real("q-"), since: 0, parts: [{ question: "w".repeat(930) }] }))).shown;
  // More running agents than one frame may hold, after more ended ones than that.
  const all = Array.from({ length: 440 }, (_, i) => realAgent(box.box, i >= 400 ? { questions, status: "blocked" }
    : { driver: { state: "stopped", run: real("j-"), resume: true }, ...(i === 5 ? { outcome: "unknown" } : {}) }));
  const frame = { t: "agents.snapshot", epoch: real("e_"), v: 7, machines: [], boxes: [box], agents: all } as const;
  assert.ok(encodedBytes(frame) > 128 * 1024);
  const pages = snapshotPages({ ...frame, machines: [], boxes: [box] }) as (Snapshot | Extract<HubMessage, { t: "agents.page" }>)[];
  assert.ok(pages.length > 2 && pages.every((p) => encodedBytes(p) <= boxLimits.page));
  assert.deepEqual(pages.map((p) => [p.t, p.v, !!p.more]), pages.map((_, i) =>
    [i ? "agents.page" : "agents.snapshot", 7, i < pages.length - 1]));
  const listed = pages.flatMap((p) => p.agents ?? []);
  assert.deepEqual(new Set(listed), new Set(all));
  // The running ones and the unknown turn come before every other ended one.
  assert.ok(listed.slice(0, 41).every((a) => a.driver!.state === "live" || a.outcome));
});

test("the mock sends a list cut into pages, and a client can put it together", async () => {
  const { hub, transport, messages } = await setup("agent-question");
  hub.pageBytes = 1500;
  messages.length = 0;
  transport.send({ t: "resume", id: "again" });
  await flush();
  const pages = messages.flatMap((m) => m.t === "agents.snapshot" || m.t === "agents.page" ? [m] : []);
  assert.ok(pages.length > 1 && !pages.at(-1)!.more);
  assert.deepEqual(pages.flatMap((p) => p.agents ?? []).map((a) => `${a.m}/${a.term}`).sort(),
    hub.inspect().agents.map((a) => `${a.m}/${a.term}`).sort());
});

test("catching up sends a snapshot once the owed deltas are bigger", async () => {
  const { hub, transport, messages, snapshot } = await setup("running");
  const resume = async () => {
    await flush();
    messages.length = 0;
    transport.send({ t: "resume", id: "again", agents: { epoch: snapshot.epoch, v: snapshot.v } });
    await flush();
    return messages.map((m) => m.t).filter((t) => t.startsWith("agents."));
  };
  hub.setStatus("local", "claude", "working");
  assert.deepEqual([...new Set(await resume())], ["agents.delta"]);
  for (let i = 0; i < 100; i++) hub.setStatus("local", "claude", i % 2 ? "working" : "idle");
  assert.deepEqual(await resume(), ["agents.snapshot"]);
});

test("create returns the same box for the same key and never recopies logins", async () => {
  const { hub, request, result, box, messages } = await setup();
  const create = { t: "box.create", key: "k1", label: "api", harnesses: ["claude"] } as const;
  const make = (change = {}) => request({ ...create, harnesses: [...create.harnesses], ...change });
  hub.boxes.failNext("no_login");
  const first = await make();
  assert.ok(first.t === "ok" && first.box);
  assert.deepEqual(first.noLogin, [".claude/.credentials.json"]);
  assert.deepEqual(messages.flatMap((m) => m.t === "agents.delta" ? m.boxUpsert!.map((b) => boxStatus(b).status) : []),
    ["preparing", "stopped"]);
  const again = await make();
  assert.deepEqual(again, { t: "ok", re: (again as { re: string }).re, box: first.box });
  assert.equal(await result({ ...create, harnesses: [] }), "rid_conflict");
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

test("each way a start, stop or creation can be refused names its reason", async () => {
  const { hub, request, result, box } = await setup("stopped");
  const start = { t: "box.start", box: "b-scenario" } as const, stop = { ...start, t: "box.stop" } as const;
  const why = async (failure: Parameters<typeof hub.boxes.failNext>[0], q: Without<ClientMessage> = start) => {
    hub.boxes.failNext(failure);
    const r = await request(q);
    assert.ok(r.t === "err" && r.code === "box_failed", failure);
    return [r.detail!.reason, box("b-scenario").phase, box("b-scenario").router, box("b-scenario").reason];
  };
  assert.deepEqual(await why("setup"), ["setup", "stopped", undefined, undefined]);
  assert.deepEqual(await why("check_failed"), ["check_failed", "stopped", undefined, "check_failed"]);
  assert.deepEqual(await why("cancelled"), ["cancelled", "stopped", undefined, undefined]);
  // A Stop goes on after a failed look, and says ok only if it can prove that no unit is left.
  hub.boxes.failNext("check_failed");
  assert.equal(await result(stop), "ok");
  assert.equal(box("b-scenario").reason, undefined);
  assert.deepEqual(await why("stop_unconfirmed", stop), ["check_failed", "stopped", undefined, "check_failed"]);
  assert.deepEqual(await why("incompatible"), ["incompatible", "starting", undefined, "incompatible"]);
  assert.equal(boxStatus(box("b-scenario")).status, "restart");
  assert.equal(await result(stop), "ok");
  assert.equal(await result(start), "ok");
  // A running box is checked again.
  assert.deepEqual(await why("check_failed"), ["check_failed", "running", undefined, "check_failed"]);
  assert.equal(boxStatus(box("b-scenario")).status, "running");
  assert.equal(await result(start), "ok");
  assert.equal(box("b-scenario").reason, undefined);
  assert.deepEqual(await why("settings_changed"), ["settings_changed", "running", undefined, "settings_changed"]);
  assert.equal(boxStatus(box("b-scenario")).status, "running");
  assert.deepEqual(await why("incompatible"), ["incompatible", "running", "restart", "settings_changed"]);
  assert.equal(await result(stop), "ok");
  // A Start leaves alone a process noclip didn't start. A Stop ends it.
  assert.deepEqual(await why("unit_active", start), ["unit_active", "stopped", undefined, "unit_active"]);
  assert.equal(await result(stop), "ok");
  assert.equal(box("b-scenario").reason, undefined);

  const create = { t: "box.create", key: "k1", label: "api", harnesses: ["claude"] } as const;
  hub.boxes.failNext("setup");
  const none = await request({ ...create, harnesses: ["claude"] });
  assert.ok(none.t === "err" && none.detail?.reason === "setup" && !none.detail.box);
  hub.boxes.failNext("partial_login");
  const partial = await request({ ...create, harnesses: ["claude"] });
  assert.ok(partial.t === "err" && partial.detail?.reason === "incomplete");
  assert.equal(partial.detail.file, ".claude/.credentials.json");
  // Publishing can fail again; the box stays pending.
  hub.boxes.failNext("pending_install");
  const pending = { ...create, key: "k2", harnesses: ["claude"] };
  assert.equal(await result(pending), "box_failed");
  hub.boxes.failNext("pending_install");
  assert.equal(await result(pending), "box_failed");
  assert.equal(hub.boxes.boxes.at(-1)!.reason, "pending_install");
  assert.equal(await result(pending), "ok");
});

test("start, prompt, Interrupt, Stop and Resume a box agent", async () => {
  const { hub, request, result, agent } = await setup("running");
  const start = { t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" } as const;
  assert.equal(await result({ ...start, key: "s0", harness: "codex" }), "not_supported");
  const started = await request(start);
  assert.ok(started.t === "ok" && started.agent);
  const id = started.agent, ref = { box: "b-scenario", agent: id };
  assert.deepEqual(await request(start), { ...started, re: "q4" });
  assert.equal(await result({ ...start, folder: "src" }), "rid_conflict");

  assert.equal(await result(prompt(agent(id), "prompt-01")), "delivered");
  const turn = agent(id).turn!;
  assert.ok(turn);
  assert.equal(await result(prompt(agent(id), "prompt-02")), "queued");
  assert.equal(await result(interrupt(agent(id), "intr-0001", "t-old")), "turn_changed");
  assert.equal(await result(interrupt(agent(id), "intr-0002")), "turn_changed");

  const stop = { t: "agent.stop", key: "x1", box: ref, run: agent(id).driver!.run } as const;
  assert.equal(await result({ t: "agent.resume", key: "u0", run: agent(id).driver!.run, box: ref }), "agent_state");
  assert.equal(await result(stop), "ok");
  assert.equal(await result(stop), "ok");
  assert.equal(await result({ ...stop, key: "x2" }), "agent_state");
  assert.deepEqual([agent(id).driver!.state, agent(id).outcome, agent(id).turn], ["stopped", "unknown", undefined]);
  // The held prompt was never written.
  assert.equal(hub.inspect().sends.find((s) => s.request.rid === rid("prompt-02"))!.state.state, "done");
  assert.equal(await result({ t: "send.query", rids: [rid("prompt-02")] }), "agent_gone");
  assert.equal(await result(prompt(agent(id), "prompt-03")), "agent_gone");
  assert.equal(await result({ t: "send.verify", rid: rid("prompt-01") }), "not_supported");

  const resume = { t: "agent.resume", key: "u1", run: agent(id).driver!.run, box: ref } as const;
  const late = await request({ ...resume, run: "j-old" });
  assert.ok(late.t === "err" && late.detail?.reason === "run_changed");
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
  const { hub, result, agent } = await setup("agent-stalled");
  const a = agent("a-scenario");
  hub.boxes.boxes[0]!.router = "recovering";
  assert.equal(await result(prompt(a, "prompt-01")), "box_unavailable");
  assert.equal(await result({ t: "agent.start", key: "s1", box: a.box!.box, harness: "claude" }), "box_unavailable");
  assert.equal(await result({ ...prompt(a, "keys-0001"), kind: "keys", aim: { stable: "" },
    payload: { keys: ["Enter"], count: 1 } } as unknown as Without<BoxSend>), "not_supported");
  assert.equal(await result({ t: "agent.stop", key: "x1", box: a.box!, run: a.driver!.run }), "ok");
});

test("each driver state takes only what the hub could save for it", async () => {
  // [prompt, Interrupt, agent.stop]
  const takes = {
    "agent-starting": ["agent_starting", "agent_starting", "agent_state"],
    "agent-initializing": ["queued", "turn_changed", "ok"],
    "agent-suspended": ["agent_suspended", "agent_suspended", "ok"],
    "agent-stalled": ["agent_suspended", "agent_suspended", "ok"],
    "agent-init-failed": ["agent_gone", "agent_gone", "agent_state"],
    "agent-unconfirmed": ["agent_gone", "agent_gone", "agent_state"],
    "agent-stopping": ["agent_gone", "agent_gone", "agent_state"],
  } as const;
  for (const [name, want] of Object.entries(takes)) {
    const { result, agent } = await setup(name as keyof typeof takes);
    const a = agent("a-scenario");
    assert.deepEqual([await result(prompt(a, "prompt-01")), await result(interrupt(a, "intr-0001", a.turn)),
      await result({ t: "agent.stop", key: "x1", box: a.box!, run: a.driver!.run })], want, name);
    assert.equal(!!driverNote(a.driver!), !!a.driver!.reason || a.driver!.state === "stopping", name);
  }
});

test("Resume needs an attempt that was once ready, and no session move in the box", async () => {
  const { hub, request, result, agent } = await setup("running");
  const start = async (key: string, failure?: Parameters<typeof hub.boxes.failNext>[0]) => {
    if (failure) hub.boxes.failNext(failure);
    const r = await request({ t: "agent.start", key, box: "b-scenario", harness: "claude" });
    assert.ok(r.t === "ok" && r.agent);
    return r.agent;
  };
  const resume = (id: string, key: string) => result({ t: "agent.resume", key, run: agent(id).driver!.run,
    box: agent(id).box! });
  const stop = (id: string, key: string) => result({ t: "agent.stop", key, box: agent(id).box!, run: agent(id).driver!.run });
  // A start the hub can't answer for may have saved its agent: the same key gets it.
  hub.boxes.failNext("start_unknown");
  assert.equal(await result({ t: "agent.start", key: "s0", box: "b-scenario", harness: "claude" }), "outcome_unknown");
  const unanswered = await start("s0");
  assert.equal(await start("s0"), unanswered);
  // A first start that never became ready has nothing to resume, after a box stop too.
  const never = [await start("s1", "init_failed"), await start("s2", "start_unconfirmed"),
    await start("s3", "init_silent")];
  assert.deepEqual(never.map((id) => [agent(id).driver!.state, agent(id).driver!.resume]),
    [["failed", undefined], ["unconfirmed", undefined], ["initializing", undefined]]);
  const good = await start("s4");
  assert.equal(await stop(good, "x1"), "ok");
  // A failed Resume keeps the earlier target and its unknown turn.
  hub.boxes.failNext("scan_failed");
  assert.equal(await resume(good, "u1"), "scan_failed");
  hub.boxes.failNext("start_failed");
  assert.equal(await resume(good, "u2"), "ok");
  assert.deepEqual([agent(good).driver!.state, agent(good).driver!.resume], ["failed", true]);
  const moved = await start("s5");
  hub.boxes.scene(moved, { driver: { ...agent(moved).driver!, reason: "session_moved" } });
  const refused = await request({ t: "agent.resume", key: "u3", run: agent(good).driver!.run, box: agent(good).box! });
  assert.ok(refused.t === "err" && refused.detail?.reason === "session_move");
  assert.equal(await stop(moved, "x2"), "ok");
  assert.equal(await resume(good, "u4"), "ok");
  // An unknown exit takes the shown reason's place: the bar stays, and no target appears.
  assert.equal(await stop(good, "x3"), "ok");
  const mover = await start("s6");
  hub.boxes.scene(mover, { driver: { ...agent(mover).driver!, reason: "session_moved" } });
  for (const [i, id] of [mover, never[2]!].entries()) {
    hub.boxes.failNext("stop_unconfirmed");
    assert.equal(await stop(id, `x${i + 4}`), "ok");
    assert.equal(agent(id).driver!.reason, "exit_unknown");
  }
  const barred = await request({ t: "agent.resume", key: "u5", run: agent(good).driver!.run, box: agent(good).box! });
  assert.ok(barred.t === "err" && barred.detail?.reason === "session_move");
  assert.equal(await result({ t: "box.stop", box: "b-scenario" }), "ok");
  assert.deepEqual(never.map((id) => agent(id).driver!.resume), [undefined, undefined, undefined]);
});

test("a suspended agent keeps its open turn and reads unknown", async () => {
  const { hub, agent } = await setup("agent-question");
  hub.boxes.scene("a-scenario", { driver: { state: "initializing", run: "j-scenario", reason: "stalled" } });
  const a = agent("a-scenario");
  assert.deepEqual([a.status, a.turn, a.questions!.length, a.conv!.liveness], ["unknown", "t-scenario", 2, "pending"]);
});

test("start choices the hub would refuse are refused", async () => {
  const { hub, request, result } = await setup("running");
  const start = { t: "agent.start", box: "b-scenario", harness: "claude" } as const;
  const bad = ["../etc", "/srv/", "a/../b", "a//b", ".", "a\nb", "a\u0085b", "x".repeat(257)];
  for (const [i, folder] of bad.entries())
    assert.equal(await result({ ...start, key: `f${i}`, folder }), "bad_request", folder);
  for (const [i, word] of ["", "-x", "a\0b", "m".repeat(129)].entries())
    for (const choice of [{ model: word }, { effort: word }])
      assert.equal(await result({ ...start, key: `m${i}`, ...choice }), "bad_request");
  // Only a listed mode, the first being what omitting it means.
  const { modes } = hub.boxes.harnesses!.find((h) => h.kind === "claude")!;
  assert.deepEqual(modes, ["bypassPermissions"]);
  for (const [i, choice] of [{ mode: "plan" }, { mode: "default" }, { model: "unlisted" }].entries())
    assert.equal(await result({ ...start, key: `p${i}`, ...choice }), "not_supported");
  hub.boxes.failNext("folder");
  const outside = await request({ ...start, key: "f-out", folder: "/root" });
  assert.ok(outside.t === "err" && outside.detail?.reason === "folder");
  // A picked host folder is as good as one in the box's home.
  for (const [i, folder] of ["src/api", "/srv/shared", "/"].entries())
    assert.equal(await result({ ...start, key: `ok${i}`, folder, mode: modes![0]! }), "ok", folder);
});

test("a start names a model and an effort that the box lists", async () => {
  const { hub, result, box } = await setup("running");
  const start = { t: "agent.start", box: "b-scenario", harness: "claude" } as const;
  // Nothing is listed until an agent has run.
  assert.equal(box("b-scenario").modelsOf, undefined);
  for (const [i, choice] of [{ model: "default" }, { effort: "low" }].entries())
    assert.equal(await result({ ...start, key: `n${i}`, ...choice }), "not_supported");
  assert.equal(await result({ ...start, key: "s1" }), "ok");
  assert.deepEqual(box("b-scenario").modelsOf!.claude!.map((m) => m.value), ["default", "large", "medium", "small"]);
  for (const [i, choice] of [{ model: "huge" }, { effort: "max" }, { model: "small", effort: "low" }].entries())
    assert.equal(await result({ ...start, key: `o${i}`, ...choice }), "not_supported");
  const made = async (key: string, choice: { model?: string; effort?: string }) => {
    assert.equal(await result({ ...start, key, ...choice }), "ok");
    const { model, effort } = hub.inspect().agents.at(-1)!;
    return [model, effort].join(" ");
  };
  assert.equal(await made("s2", { model: "large", effort: "max" }), "Large 2.0 max");
  assert.equal(await made("s3", { effort: "low" }), "Large 2.0 low");
  assert.equal(await made("s4", { model: "small" }), "Small 1.5 ");
  assert.equal(await result({ ...start, key: "s3", effort: "high" }), "rid_conflict");
});

test("a start after an unconfirmed stop ends the old runs first", async () => {
  const { hub, request, result, agent, box } = await setup("running");
  const started = await request({ t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" });
  assert.ok(started.t === "ok" && started.agent);
  const id = started.agent, start = { t: "box.start", box: "b-scenario" } as const;
  hub.boxes.failNext("stop_unconfirmed");
  assert.equal(await result({ ...start, t: "box.stop" }), "outcome_unknown");
  hub.boxes.failNext("stop_unconfirmed");
  assert.equal(await result(start), "box_failed");
  assert.equal(box("b-scenario").phase, "stopping");
  assert.equal(await result(start), "ok");
  assert.deepEqual([agent(id).driver!.state, agent(id).driver!.resume], ["stopped", true]);
  assert.equal(await result(prompt(agent(id), "prompt-01")), "agent_gone");
});

test("a late repeat gets its own reply before the hub looks at the current state", async () => {
  const { request, result, agent } = await setup("running");
  const start = { t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" } as const;
  const started = await request(start);
  assert.ok(started.t === "ok" && started.agent);
  const id = started.agent, box = agent(id).box!;
  const stop = { t: "agent.stop", key: "x1", box, run: agent(id).driver!.run } as const;
  assert.equal(await result(stop), "ok");
  const resume = { t: "agent.resume", key: "u1", run: agent(id).driver!.run, box } as const;
  assert.equal(await result(resume), "ok");
  const run = agent(id).driver!.run;
  assert.equal(await result({ t: "box.stop", box: box.box }), "ok");
  assert.deepEqual(await request(start), { ...started, re: "q6" });
  assert.equal(await result(stop), "ok");
  assert.equal(await result(resume), "ok");
  assert.deepEqual([agent(id).driver!.state, agent(id).driver!.run], ["stopped", run]);
});

test("one suspended agent leaves its neighbor working", async () => {
  const { request, result, agent } = await setup("agent-suspended");
  const started = await request({ t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" });
  assert.ok(started.t === "ok" && started.agent);
  assert.equal(await result(prompt(agent(started.agent), "prompt-01")), "delivered");
  assert.equal(await result(prompt(agent("a-scenario"), "prompt-02")), "agent_suspended");
});

test("a restart drops what was in flight and leaves no creation preparing", async () => {
  const { hub, transport, messages, connect, agent, box } = await setup("agent-question");
  hub.boxes.boxes.push({ box: "b-new", label: "x", harnesses: [], phase: "creating" });
  hub.holdSendRequests(true);
  transport.send({ ...prompt(agent("a-scenario"), "prompt-01"), id: "p1" } as ClientMessage);
  hub.setStatus(agent("a-scenario").m, "a-scenario", "working");
  messages.length = 0;
  hub.restart();
  transport.setOnline(true);
  await flush();
  assert.deepEqual(messages.map((m) => m.t === "hello" ? m.proto : m.t), [3]);
  // The request held before the restart stays gone, though the client is back and the box takes work.
  await connect();
  hub.boxes.recover();
  hub.holdSendRequests(false);
  await flush();
  assert.equal(hub.inspect().sends.length, 0);
  assert.equal(box("b-new").reason, "incomplete");
});

test("a restarted hub keeps what it saved and nothing of the old epoch", async () => {
  const { hub, transport, messages, connect, request, result, agent, snapshot, box } = await setup("running");
  const started = await request({ t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" });
  assert.ok(started.t === "ok" && started.agent);
  const id = started.agent;
  assert.equal(await result(prompt(agent(id), "prompt-01")), "delivered");
  assert.equal(await result(prompt(agent(id), "prompt-02")), "queued");
  const version = Math.max(...hub.inspect().sends.map((s) => s.state.version));
  hub.restart();
  assert.equal(transport.online, false);
  messages.length = 0;
  transport.setOnline(true);
  transport.send({ t: "auth", proto: 3, device: "dev_phone", sig: "mock", shell: "test" });
  transport.send({ t: "resume", id: "again", agents: { epoch: snapshot.epoch, v: snapshot.v },
    boxSends: { since: version - 1 } });
  await flush();
  const next = messages.find((m) => m.t === "agents.snapshot") as Snapshot;
  assert.ok(next && next.epoch !== snapshot.epoch);
  assert.deepEqual(messages.flatMap((m) => m.t === "box.send.state" ? [[m.rid, m.state]] : []), [[rid("prompt-02"), "queued"]]);
  assert.equal(box("b-scenario").router, "recovering");
  assert.equal(await result(prompt(agent(id), "prompt-03")), "box_unavailable");
  hub.boxes.recover();
  hub.setStatus(agent(id).m, id, "idle");
  const held = hub.inspect().sends.find((s) => s.request.rid === rid("prompt-02"))!.state;
  assert.ok(held.state === "done" && held.outcome === "delivered" && held.version > version);
  await connect();
});

test("a reply lost after the hub committed is answered again, not done again", async () => {
  const { hub, transport, connect, request, messages, agent } = await setup("running");
  /** Sends, then drops the line before the reply arrives. */
  const lose = async (q: Without<ClientMessage>) => {
    transport.send({ ...q, id: "lost" } as ClientMessage);
    transport.setOnline(false);
    await flush();
    transport.setOnline(true);
    await connect();
    return request(q);
  };
  const create = { t: "box.create", key: "k1", label: "api", harnesses: ["claude"] };
  const made = await lose(create as Without<ClientMessage>);
  assert.ok(made.t === "ok" && made.box);
  assert.equal(hub.boxes.boxes.length, 2);
  const started = await lose({ t: "agent.start", key: "s1", box: "b-scenario", harness: "claude" });
  assert.ok(started.t === "ok" && started.agent);
  assert.equal(hub.inspect().agents.filter((a) => a.box?.box === "b-scenario").length, 1);
  messages.length = 0;
  const again = await lose(prompt(agent(started.agent), "prompt-01"));
  assert.ok(again.t === "box.send.state" && again.state === "done");
  assert.equal(hub.inspect().sends.length, 1);
  // Paired again, the same key is another device's: the app must not send it.
  const paired = hub.transport("dev_new");
  paired.connect();
  paired.send({ t: "auth", proto: 3, device: "dev_new", sig: "mock", shell: "test" });
  paired.send({ ...create, id: "n1" } as ClientMessage);
  await flush();
  assert.equal(hub.boxes.boxes.length, 3);
});

test("a shell of the old protocol is closed with 4426 before anything else", async () => {
  const { hub } = await setup();
  const old = hub.transport("dev_old"), seen: HubMessage["t"][] = [];
  old.subscribe((m) => seen.push(m.t));
  old.connect();
  old.send({ t: "auth", proto: 2 as 3, device: "dev_old", sig: "mock", shell: "test" });
  await flush();
  assert.deepEqual([old.closed, old.online, seen.includes("welcome")], [4426, false, false]);
});

test("box messages have their own stream and cursor, and leave terminal sends as they were", async () => {
  const { transport, messages, request } = await setup("running");
  const base = { clientAt: 0, heldMs: 1, kind: "keys", aim: { stable: "" }, payload: { keys: ["Enter"], count: 1 } };
  transport.send({ ...base, t: "send", id: "t", rid: "terminal-1", m: "local", term: "claude" } as ClientMessage);
  for (let i = 0; i < 120; i++)
    transport.send({ t: "box.send", id: "b", rid: rid(`boxed-${i}`), box: "b-scenario", agent: "a-none", clientAt: 0,
      heldMs: 0, kind: "text", aim: { run: "j-none" }, payload: { text: "go" } });
  await flush();
  const resume = async (cursors: { sends?: { since: number }; boxSends?: { since: number } }) => {
    messages.length = 0;
    transport.send({ t: "resume", id: "again", ...cursors });
    await flush();
    return { terminal: messages.flatMap((m) => m.t === "send.state" ? [m] : []),
      box: messages.flatMap((m) => m.t === "box.send.state" ? [m] : []), more: messages.some((m) => m.t === "sends.more") };
  };
  const terminalOnly = await resume({ sends: { since: 0 } });
  assert.deepEqual([terminalOnly.terminal.map((m) => m.rid), terminalOnly.box, terminalOnly.more], [["terminal-1"], [], false]);
  // Past the limit the latest changes arrive, in order, and the rest by query.
  const all = await resume({ boxSends: { since: 0 } });
  assert.equal(all.box.length, 100);
  assert.ok(all.box.every((r, i) => !i || r.version > all.box[i - 1]!.version));
  assert.equal(all.box.at(-1)!.rid, rid("boxed-119"));
  assert.ok(!all.box.some((r) => r.rid === rid("boxed-0")));
  const skipped = await request({ t: "send.query", rids: [rid("boxed-0")] });
  assert.ok(skipped.t === "box.send.state" && skipped.state === "done");
});

test("a message that was never written keeps its text, and waiting grows between tries", async () => {
  const state = { t: "box.send.state", rid: rid("late"), kind: "text", version: 1, at: 0, state: "done",
    outcome: "refused", reason: "agent_gone" } as const;
  assert.match(boxRecoveryText(state), /ended.*text is kept/);
  assert.deepEqual([1, 2, 3, 4, 5, 9].map(boxRetryMs), [5000, 10000, 20000, 40000, 60000, 60000]);
});

test("discarding output and deleting a box are refused, and stopping the box ends the agent", async () => {
  const { result, agent } = await setup("agent-loss");
  const box = agent("a-scenario").box!;
  assert.match(driverNote(agent("a-scenario").driver!), /stop its box/);
  assert.equal(await result({ t: "agent.discard", box, loss: "l-scenario" }), "not_supported");
  assert.equal(await result({ t: "box.delete", box: box.box }), "not_supported");
  assert.equal(await result({ t: "box.stop", box: box.box }), "ok");
  assert.notEqual(agent("a-scenario").driver!.state, "stopping");
});

test("a turn's handle is the hub's own, so an old Interrupt can't hit a later turn", async () => {
  const { hub, result, agent } = await setup("agent-question");
  const id = "a-scenario";
  hub.setStatus("box:b-scenario", id, "idle");
  assert.equal(await result(prompt(agent(id), "same-rid")), "delivered");
  const first = agent(id).turn!;
  assert.equal(await result(interrupt(agent(id), "intr-0001", first)), "delivered");
  // The same rid from another device opens another turn under another handle.
  const laptop = hub.transport("dev_laptop");
  laptop.connect();
  laptop.send({ t: "auth", proto: 3, device: "dev_laptop", sig: "mock", shell: "test" });
  laptop.send({ ...prompt(agent(id), "same-rid"), id: "l1" } as ClientMessage);
  await flush();
  assert.ok(agent(id).turn);
  assert.notEqual(agent(id).turn, first);
  assert.equal(await result(interrupt(agent(id), "intr-0002", first)), "turn_changed");
  assert.equal(await result({ ...prompt(agent(id), "images-1"), payload: { text: "see",
    blocks: [{ blob: "blb_1" }] } } as Without<BoxSend>), "not_supported");
});

test("questions stand several at once, until withdrawn or the turn ends", async () => {
  const { hub, snapshot, result, agent } = await setup("agent-question");
  const id = "a-scenario", open = () => agent(id).questions?.map((q) => q.parts[0]!.question);
  assert.deepEqual(open(), ["Which generator?", "Which theme?"]);
  assert.deepEqual([snapshot.agents.find((a) => a.term === id)!.status, agent(id).ask], ["blocked", undefined]);
  assert.equal(await result({ t: "box.send", rid: rid("answer-01"), box: "b-scenario", agent: id, clientAt: 0, heldMs: 0,
    kind: "ask", aim: { question: "q-scenario-0" }, payload: { option: "1" } } as unknown as Without<BoxSend>),
    "not_supported");
  hub.boxes.question(id, { withdraw: "q-scenario-0" });
  assert.deepEqual([open(), agent(id).status], [["Which theme?"], "blocked"]);
  hub.boxes.question(id, { withdraw: "q-scenario-1" });
  assert.deepEqual([open(), agent(id).status], [undefined, "working"]);
  hub.boxes.question(id, { ask: "Deploy now?" });
  const seq = agent(id).completionSeq;
  hub.setStatus(agent(id).m, id, "idle");
  assert.deepEqual([open(), agent(id).turn, agent(id).completionSeq], [undefined, undefined, seq + 1]);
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
    assert.equal(await result({ ...named, rid: rid(`boxed-0${i}`), ...more } as unknown as Without<BoxSend>),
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
  assert.equal(await result({ t: "send.verify", rid: rid("boxed-00") }), "not_supported");
  assert.equal(messages.some((m) => m.t === "screen.frame"), false);
  hub.boxes.scene("a-scenario", { driver: { state: "live", run: a.driver!.run }, status: "idle" });
  const state = await request(prompt(agent("a-scenario"), "prompt-01"));
  assert.ok(state.t === "box.send.state");
  assert.equal(messages.some((m) => m.t === "send.state"), false);
  // A status change gives it no dialog to answer.
  hub.setStatus(a.m, a.term, "blocked");
  assert.equal(agent("a-scenario").ask, undefined);
  // And a terminal send can't name a turn.
  const terminal = await request({ t: "send", rid: "intr-0001", m: "local", term: "claude", clientAt: 0,
    heldMs: 0, kind: "interrupt", aim: { turn: "t-1" }, payload: { key: "Escape" } } as unknown as Without<Send>);
  assert.ok(terminal.t === "err" && terminal.code === "bad_request");
});

test("an agent's liveness and staleness follow its driver and its box", async () => {
  for (const [scenario, liveness] of [["agent-starting", "pending"], ["agent-failed", "exited"],
    ["agent-unconfirmed", "stale"], ["agent-stopping", "live"]] as const) {
    const { agent, request } = await setup(scenario);
    const a = agent("a-scenario");
    const page = await request({ t: "conv.open", m: a.m, key: a.conv!.key });
    assert.ok(page.t === "conv.page");
    assert.deepEqual([a.conv!.liveness, page.liveness.state], [liveness, liveness], scenario);
  }
  const { hub, agent } = await setup("agent-question");
  const before = agent("a-scenario").asOf;
  hub["clock"] += 1000;
  hub.setStatus(agent("a-scenario").m, "a-scenario", "working");
  const box = hub.boxes.boxes[0]!;
  box.router = "recovering";
  hub.boxes["host"].boxChanged(box);
  const held = agent("a-scenario");
  hub["clock"] += 1000;
  hub.setStatus(held.m, held.term, "working");
  assert.deepEqual([agent("a-scenario").stale, agent("a-scenario").asOf], [true, held.asOf]);
  assert.ok(held.asOf! > before!);
});

test("a passing refusal saves nothing; a lasting one is final for its rid", async () => {
  const { hub, request, result, agent } = await setup("agent-question");
  const a = agent("a-scenario");
  hub.setStatus(a.m, a.term, "idle");
  const box = hub.boxes.boxes[0]!;
  box.router = "recovering";
  const wait = await request(prompt(a, "offline"));
  assert.ok(wait.t === "err" && wait.code === "box_unavailable" && wait.retry);
  delete box.router;
  assert.equal(hub.inspect().sends.length, 0);
  // The same message, later, under the same rid. Nothing reports it as merely accepted.
  const state = await request(prompt(a, "offline"));
  assert.ok(state.t === "box.send.state" && state.state === "sending", state.t);
  assert.equal(await result(prompt(a, "offline")), "delivered");
  const old = { ...prompt(a, "stale-run"), aim: { run: "j-earlier" } } as Without<BoxSend>;
  assert.equal(await result(old), "run_changed");
  assert.equal(await result(old), "run_changed");
  assert.equal(await result({ ...prompt(a, "offline"), rid: "prompt-01" } as Without<BoxSend>), "bad_request");
  for (const [fate, outcome] of [["unacknowledged", "sending"], ["write_unknown", "unknown"],
    ["not_written", "not_written"], ["harness_refused", "failed"]] as const) {
    hub.setStatus(a.m, a.term, "idle");
    hub.boxes.failNext(fate);
    assert.equal(await result(prompt(agent("a-scenario"), fate)), outcome);
  }
  const unsure = await request({ t: "send.query", rids: [rid("write_unknown")] });
  assert.ok(unsure.t === "box.send.state");
  assert.match(boxRecoveryText(unsure), /twice/);
  assert.ok(encodedBytes(unsure) <= 400);
});

test("an agent tells its commands once it has been ready", async () => {
  const { hub, request, result, agent } = await setup("agent-models");
  const { box, driver } = agent("a-scenario");
  const names = async () => {
    const got = await request({ t: "agent.commands", box: box! });
    assert.ok(got.t === "ok" && got.commands);
    return got.commands.map((c) => c.name);
  };
  assert.deepEqual((await names()).slice(0, 5), ["ship", "web:check", "tidy", "compact", "clear"]);
  hub.boxes.commands = [{ name: "clear", own: true }];
  assert.deepEqual(await names(), ["clear"]);
  assert.equal(await result({ t: "agent.stop", key: "s1", box: box!, run: driver!.run }), "ok");
  assert.deepEqual(await names(), ["clear"]);
  assert.equal(await result({ t: "agent.commands", box: { ...box!, agent: "a-none" } }), "not_found");
  const early = await setup("agent-starting");
  const got = await early.request({ t: "agent.commands", box: early.agent("a-scenario").box! });
  assert.ok(got.t === "ok" && got.commands?.length === 0);
});

test("a live agent's model and effort can be chosen, and its next run keeps them", async () => {
  const { hub, request, result, agent } = await setup("agent-models");
  const { box, driver } = agent("a-scenario");
  const at = { box: box!, run: driver!.run };
  const uses = () => [agent("a-scenario").model, agent("a-scenario").effort].join(" ");
  const list = await request({ t: "agent.models", box: box! });
  assert.ok(list.t === "ok" && list.models?.length === 4 && list.value === "default" && list.effort === "medium");
  const large = await request({ t: "agent.configure", key: "k1", ...at, model: "large", effort: "max" });
  assert.ok(large.t === "ok" && large.value === "large" && large.effort === "max");
  assert.equal(uses(), "Large 2.0 max");
  const small = { t: "agent.configure", key: "k2", ...at, model: "small" } as const;
  const got = await request(small);
  assert.ok(got.t === "ok" && got.value === "small" && !("effort" in got));
  assert.equal(await result(small), "ok");
  assert.equal(uses(), "Small 1.5 ");
  assert.equal(await result({ ...small, model: "large" }), "rid_conflict");
  assert.equal(await result({ ...small, key: "k3", effort: "low" }), "not_supported");
  assert.equal(await result({ ...small, key: "k4", model: "huge" }), "not_supported");
  assert.equal(await result({ ...small, key: "k5", run: "j-old" }), "agent_state");
  hub.boxes.failNext("change_refused");
  assert.equal(await result({ ...small, key: "k6", model: "medium" }), "harness_refused");
  assert.equal(uses(), "Small 1.5 ");
  hub.boxes.failNext("change_unanswered");
  assert.equal(await result({ ...small, key: "k7", model: "medium", effort: "low" }), "outcome_unknown");
  assert.equal(uses(), "Medium 2.0 low");
  hub.boxes.failNext("no_models");
  assert.equal(await result({ t: "agent.models", box: box! }), "not_supported");
  assert.equal(await result({ t: "agent.stop", key: "s1", ...at }), "ok");
  assert.equal(uses(), " ");
  assert.equal(await result({ t: "agent.models", box: box! }), "agent_state");
  assert.equal(await result({ t: "agent.resume", key: "r1", ...at }), "ok");
  assert.equal(uses(), "Medium 2.0 low");
});

test("where a change waits for the next turn, the turn begins with what was picked last", async () => {
  const { hub, request, result, agent } = await setup("agent-models");
  hub.boxes.scene("a-scenario", { kind: "codex", harnessName: "Codex", model: "Swift 3.0", effort: "high", turn: "t-1" });
  const { box, driver } = agent("a-scenario");
  const at = { box: box!, run: driver!.run };
  const says = () => [agent("a-scenario").model, agent("a-scenario").effort, JSON.stringify(agent("a-scenario").nextModel)].join(" ");
  const list = await request({ t: "agent.models", box: box! });
  assert.ok(list.t === "ok" && list.models?.length === 3 && list.value === "swift-3" && list.effort === "high");
  const vast = await request({ t: "agent.configure", key: "k1", ...at, model: "vast-3" });
  assert.ok(vast.t === "ok" && vast.value === "vast-3" && vast.effort === "low");
  assert.equal(says(), 'Swift 3.0 high {"model":"Vast 3.0","effort":"low"}');
  const then = await request({ t: "agent.models", box: box! });
  assert.ok(then.t === "ok" && then.value === "vast-3" && then.effort === "low");
  // To pick what's in use takes it back, with its effort.
  assert.equal(await result({ t: "agent.configure", key: "k2", ...at, model: "swift-3" }), "ok");
  assert.equal(says(), "Swift 3.0 high ");
  assert.equal(await result({ t: "agent.configure", key: "k3", ...at, model: "vast-9" }), "not_supported");
  assert.equal(await result({ t: "agent.configure", key: "k4", ...at, effort: "max" }), "not_supported");
  assert.equal(await result({ t: "agent.configure", key: "k5", ...at, model: "vast-3", effort: "max" }), "ok");
  hub.boxes.scene("a-scenario", { turn: undefined as never });
  assert.equal(says(), 'Swift 3.0 high {"model":"Vast 3.0","effort":"max"}');
  assert.equal(await result(prompt(agent("a-scenario"), "go")), "delivered");
  assert.equal(says(), "Vast 3.0 max ");
});

test("held prompts are bounded, cancelled once for all, and dropped unsent", async () => {
  const { hub, request, result, agent } = await setup("agent-question");
  const a = agent("a-scenario");
  for (let i = 0; i < 8; i++) assert.equal(await result(prompt(a, `held-${i}`)), "queued");
  assert.equal(await result(prompt(a, "held-8")), "queue_full");
  assert.equal(hub.inspect().sends.length, 8);
  const cancel = { t: "send.cancel", rid: rid("held-0") } as const;
  assert.equal(await result(cancel), "cancelled");
  assert.equal(await result(cancel), "cancelled");
  hub.boxes.scene(a.term, { driver: { ...a.driver!, reason: "stalled" } });
  assert.equal(await result(prompt(a, "held-1")), "agent_suspended");
  const stop = { t: "agent.stop", box: a.box!, key: "x1" } as const;
  const stale = await request({ ...stop, run: "j-earlier" });
  assert.ok(stale.t === "err" && stale.detail?.reason === "run_changed");
  assert.equal(await result({ ...stop, key: "x2", run: a.driver!.run }), "ok");
});

test("a reply can overtake an earlier push, which a reconnect still brings", async () => {
  const { hub, transport, messages, connect, result, agent } = await setup("agent-question");
  const a = agent("a-scenario");
  assert.equal(await result(prompt(a, "first")), "queued");
  hub.holdPageReplies("box.send.state", true);
  assert.equal(await result({ t: "send.cancel", rid: rid("first") }), "cancelled");
  assert.equal(await result(prompt(a, "second")), "queued");
  messages.length = 0;
  hub.boxes.scene(a.term, { driver: { state: "stopped", run: a.driver!.run } });
  await flush();
  assert.equal(messages.some((m) => m.t === "box.send.state"), false);
  // A cursor taken from the last reply would skip what the push carried.
  const last = Math.max(...hub.inspect().sends.filter((s) => s.request.rid === rid("first")).map((s) => s.state.version));
  transport.setOnline(false);
  hub.holdPageReplies("box.send.state", false);
  transport.setOnline(true);
  await connect();
  messages.length = 0;
  transport.send({ t: "resume", id: "after", boxSends: { since: last } });
  await flush();
  assert.deepEqual(messages.flatMap((m) => m.t === "box.send.state" ? [[m.rid, m.state]] : []), [[rid("second"), "done"]]);
});

test("a hub without boxes says nothing about them and refuses their messages", async () => {
  const { welcome, result } = await setup("old-hub");
  assert.equal(welcome.t === "welcome" && welcome.boxes, undefined);
  assert.equal(await result({ t: "box.create", key: "k1", label: "api", harnesses: [] }), "bad_request");
});

test("a waiting or dropped prompt says so, one with no receipt stays sending, and boxes can be off or half started", async () => {
  const { hub, messages, request, result, agent, box } = await setup("agent-question");
  const id = "a-scenario";
  hub.setStatus(agent(id).m, id, "idle");
  // The open turn ends before the waiting prompt starts, so the turn's end says nothing about it.
  hub.boxes.failNext("waiting");
  await request(prompt(agent(id), "late"));
  messages.length = 0;
  hub.setStatus(agent(id).m, id, "idle");
  await flush();
  assert.deepEqual(messages.map((m) => m.t === "box.send.state" ? m.receipt : m.t), ["agents.delta", ["acknowledged", "started"]]);
  hub.boxes.failNext("unacknowledged");
  assert.equal(await result(prompt(agent(id), "slow")), "sending");
  hub.boxes.failNext("waiting");
  await request(prompt(agent(id), "dropped"));
  hub.boxes.scene(id, { driver: { state: "stopping", run: agent(id).driver!.run } });
  assert.match(driverNote(agent(id).driver!), /stop its box/);
  const dropped = await request({ t: "send.query", rids: [rid("dropped")] });
  assert.ok(dropped.t === "box.send.state" && boxDropped(dropped));
  assert.match(boxRecoveryText(dropped), /dropped.*text is kept/);
  assert.equal(await result({ t: "send.query", rids: [rid("slow")] }), "unconfirmed");
  box("b-scenario").phase = "stopping";
  hub.restart();
  assert.equal(box("b-scenario").reason, "stop_unconfirmed");
  const off = await setup("off");
  assert.ok(off.welcome.boxes?.off);
  assert.equal(await off.result({ t: "box.create", key: "k", label: "x", harnesses: [] }), "box_unavailable");
});

test("a start saves its first message with the agent, once, and never for an agent that didn't start", async () => {
  const { hub, request, result, messages } = await setup("host");
  const message = { rid: rid("first"), text: "Fix the login redirect" };
  const start = { t: "agent.start", box: "host", harness: "claude", key: "k1", folder: "d/noclip",
    name: "Fix the login", message } as const;
  const made = await request(start);
  assert.ok(made.t === "ok" && made.agent);
  const agent = () => hub.inspect().agents.find((a) => a.term === made.agent)!;
  assert.deepEqual([agent().m, agent().name, agent().cwd], ["box:host", "Fix the login", "d/noclip"]);
  const states = () => messages.flatMap((m) => m.t === "box.send.state" && m.rid === message.rid ? [m.state] : []);
  assert.ok(states().length);
  // The same key and text: the same agent, and the message isn't taken twice.
  const sends = hub.inspect().sends.length;
  const again = await request(start);
  assert.ok(again.t === "ok" && again.agent === made.agent);
  assert.equal(hub.inspect().sends.length, sends);
  const { message: _, ...bare } = start;
  for (const other of [{ ...start, message: { ...message, text: "Something else" } },
    { ...start, message: { ...message, rid: rid("another") } }, bare])
    assert.equal(await result(other), "rid_conflict");
  const agents = hub.inspect().agents.length;
  for (const bad of [{ ...message, text: "x".repeat(16385) }, { ...message, text: "" }, { ...message, rid: "mine" }])
    assert.equal(await result({ ...start, key: "k2", message: bad }), "bad_request");
  assert.equal(hub.inspect().agents.length, agents);

  hub.boxes.failNext("init_failed");
  const lost = await request({ ...start, key: "k3", message: { rid: rid("second"), text: "go" } });
  assert.ok(lost.t === "ok");
  const failed = hub.inspect().agents.find((a) => a.term === lost.agent)!;
  assert.deepEqual([failed.driver!.state, failed.driver!.error?.split("\n")[0]], ["failed", "Error: no API key found"]);
  const last = messages.findLast((m) => m.t === "box.send.state" && m.rid === rid("second"));
  assert.ok(last?.t === "box.send.state" && last.state === "done" && last.reason === "not_written");
});

test("more files than a message takes are refused, as by the hub", async () => {
  const { hub, result } = await setup("host");
  hub.attach.offer({ perMessage: 1 });
  const blocks = ["a.md", "b.md"].map((name) => ({ blob: hub.attach.begin({ name, media: "text/markdown", bytes: 8 }) }));
  const start = (key: string, files: typeof blocks) => result({ t: "agent.start", box: "host", harness: "claude", key,
    folder: "d/noclip", name: "go", message: { rid: rid(key), text: "go", blocks: files } });
  assert.equal(await start("two", blocks), "too_large");
  assert.equal(await start("one", blocks.slice(1)), "ok");
});

test("selected text in a comment is checked as by the hub", async () => {
  const { request, result, agent } = await setup("host");
  const made = await request({ t: "agent.start", box: "host", harness: "claude", folder: "d/noclip", key: "k" });
  assert.ok(made.t === "ok" && made.agent);
  const comment = { path: "/w/f", line: 1, lines: ["ab"], seenAt: 1, text: "why" };
  const shown = { from: 0, to: 1, text: "a", shown: true };
  const send = (name: string, selection: object) => result({ ...prompt(agent(made.agent!), name),
    payload: { text: "", comments: [{ ...comment, selection }] } } as Without<BoxSend>);
  for (const [name, bad] of Object.entries({
    empty: { from: 0, to: 1, text: "" }, long: { from: 0, to: 1, text: "x".repeat(501) },
    control: { from: 0, to: 1, text: "a\r" }, before: { from: -1, to: 1, text: "a" },
    backwards: { from: 1, to: 1, text: "a" }, half: { from: 0, to: 1, text: "a", nth: 1 },
    past: { from: 0, to: 1, text: "a", nth: 3, of: 2 }, one: { from: 0, to: 1, text: "a", nth: 1, of: 1 },
    sourceNotShown: { from: 0, to: 1, text: "a", source: { from: [0, 0] } },
    sourceBefore: { ...shown, source: { from: [0, -1] } },
    sourceBelow: { ...shown, source: { from: [1, 0] } },
    sourceEndBelow: { ...shown, source: { from: [0, 0], to: [1, 1] } },
    sourceEmpty: { ...shown, source: { from: [0, 1], to: [0, 1] } },
  })) assert.equal(await send(name, bad), "bad_request", name);
  assert.equal(await result({ ...prompt(agent(made.agent!), "lineStart"), payload: { text: "", comments: [{
    ...comment, endLine: 2, lines: ["ab", "cd"], selection: { ...shown, source: { from: [0, 0], to: [1, 0] } },
  }] } } as Without<BoxSend>), "bad_request");
  assert.equal(await send("good", { from: 0, to: 1, text: "a", nth: 1, of: 2 }), "delivered");
  // Behind the one that was taken.
  assert.equal(await send("placed", { ...shown, source: { from: [0, 0], to: [0, 1] } }), "queued");
});

test("a refused folder says what's wrong with it, as the hub resolved it", async () => {
  const { hub, request } = await setup("host");
  const start = { t: "agent.start", box: "host", harness: "claude" } as const;
  const why = async (failure: "folder" | "not_folder" | "no_access" | "box_home", folder: string) => {
    hub.boxes.failNext(failure);
    const r = await request({ ...start, key: failure, folder });
    assert.ok(r.t === "err" && r.code === "bad_request");
    return r.detail;
  };
  assert.deepEqual(await why("folder", "d/noclp"), { reason: "folder", why: "missing", folder: "~/d/noclp" });
  assert.deepEqual(await why("not_folder", "a.md"), { reason: "folder", why: "not_folder", folder: "~/a.md" });
  assert.deepEqual(await why("no_access", "/root"), { reason: "folder", why: "no_access", folder: "/root" });
  assert.deepEqual(await why("box_home", "boxes/web"),
    { reason: "folder", why: "box_home", folder: "~/boxes/web", boxFolder: "~/src/web" });
});

test("each box has its own files, even when Host has the very same path", async () => {
  const { hub, request, welcome, box } = await setup("running");
  assert.ok(welcome.t === "welcome" && welcome.boxes?.filesOut);
  const path = "/home/notes.md";
  hub.boxes.boxes.push({ box: "another", label: "another", harnesses: [], phase: "running" });
  for (const [size, id] of ["host", "b-scenario", "another"].entries())
    hub.setFile(path, { kind: "text", modified: 0, size }, "/download/" + id, 600000, undefined, boxMachine(id));
  for (const id of ["host", "b-scenario", "another"]) {
    for (const t of ["file.open", "file.ticket"] as const) {
      const r = await request({ t, m: boxMachine(id), path });
      assert.ok((r.t === "file.content" || r.t === "file.ticket") && r.download === "/download/" + id);
    }
  }
  box("another").phase = "stopped";
  const offline = await request({ t: "file.open", m: boxMachine("another"), path });
  assert.ok(offline.t === "file.content" && offline.file.error === "box_offline");
  assert.equal((await request({ t: "file.open", m: "box:missing", path })).t, "err");
});
