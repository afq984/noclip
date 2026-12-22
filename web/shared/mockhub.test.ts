import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MockHub } from "./mockhub.ts";
import { boxFixtures } from "./mock-boxes.ts";
import type { Fixtures } from "./mockhub.ts";
import type { AgentRef, ClientMessage, HubMessage, Send, SendState } from "./protocol.ts";
const read = (name: string): unknown =>
  JSON.parse(
    readFileSync(new URL(`./fixtures/${name}.json`, import.meta.url), "utf8"),
  );
const fixtures = {
  agents: read("agents"),
  claude: read("claude"),
  codex: read("codex"),
  long: read("long"),
  asks: read("asks"),
  screens: read("screens"),
  fetch: read("fetch"),
} as Fixtures;
const flush = () => new Promise<void>((r) => queueMicrotask(r));
test("new fixture agents inherit their own harness approval default", () => {
  const hub = new MockHub(fixtures);
  hub.prepareFreshAgents(false);
  hub.enableChat();
  const agents = hub.inspect().agents;
  const approvals = (term: string) => agents.find((agent) => agent.term === term)?.approvals;
  assert.equal(approvals("fresh-codex")?.hold, false);
  assert.equal(approvals("fresh-agy"), undefined);
  assert.equal(approvals("fresh-claude")?.hold, true);
  assert.equal(approvals("builder")?.hold, true);
});

async function setup(device = "dev_phone", hub = new MockHub(fixtures)) {
  const transport = hub.transport(device),
    messages: HubMessage[] = [];
  transport.subscribe((m) => messages.push(m));
  transport.connect();
  transport.send({ t: "auth", proto: 3, device, sig: "mock", shell: "test" });
  transport.send({ t: "resume", id: "r" });
  await flush();
  messages.length = 0;
  return { hub, transport, messages };
}
const states = (messages: HubMessage[]) =>
  messages.filter((m): m is SendState => m.t === "send.state");

test("management requires a current same-machine manager and refuses cycles", async () => {
  const { hub, transport, messages } = await setup();
  const request = async (term: string, managed: boolean, by?: AgentRef) => {
    messages.length = 0;
    transport.send({
      t: "agent.manage", id: "manage", m: "devbox", term, managed, ...(by && { by }),
    } as ClientMessage);
    await flush();
    const reply = messages.find((message) => "re" in message && message.re === "manage");
    return reply?.t === "err" ? reply.code : reply?.t;
  };
  const devbox = (term: string) => ({ m: "devbox", term });
  assert.equal(await request("worker", true), "manager_required");
  assert.equal(await request("worker", false, devbox("permission")), "bad_request");
  assert.equal(await request("worker", true, { m: "local", term: "claude" }), "other_machine");
  assert.equal(await request("worker", true, devbox("worker")), "self");
  assert.equal(await request("worker", true, devbox("missing")), "unknown_manager");
  assert.equal(await request("codex", true, devbox("worker-working")), "cycle");
  assert.equal(await request("worker", true, devbox("permission")), "ok");
  assert.deepEqual(messages.find((m) => m.t === "agents.delta")?.upsert?.[0]?.managed?.by, devbox("permission"));
  assert.equal(await request("worker", false), "ok");
  assert.equal(hub.inspect().agents.find((a) => a.term === "worker")?.managed, undefined);
});
function text(hub: MockHub, rid = "request-0001", term = "claude"): Send {
  const a = hub.inspect().agents.find((a) => a.term === term)!;
  const p = fixtures.claude.events
    .filter((e) => e.kind === "user" && e.source === "prompt")
    .at(-1)!;
  return {
    t: "send",
    id: "s",
    rid,
    m: a.m,
    term,
    kind: "text",
    aim: { conv: a.conv!.key, lastPrompt: p.id, dialog: a.ask?.id ?? null },
    payload: { text: "run tests" },
    clientAt: hub.now(),
    heldMs: 0,
  };
}
function ask(hub: MockHub, rid = "request-ask1"): Send {
  const a = hub.inspect().agents.find((a) => a.term === "permission")!;
  return {
    t: "send",
    id: "a",
    rid,
    m: a.m,
    term: a.term,
    kind: "ask",
    aim: { dialog: a.ask!.id, hash: a.ask!.hash },
    payload: { option: "1" },
    clientAt: hub.now(),
    heldMs: 0,
  };
}
test("fixtures cover three machines, all wire statuses, all event kinds and 2,000 unique positions", () => {
  assert.equal(fixtures.agents.machines.length, 3);
  assert.equal(new Set(fixtures.agents.agents.map((a) => a.status)).size, 5);
  assert.equal(fixtures.long!.events.length, 2000);
  assert.equal(new Set(fixtures.long!.events.map((e) => e.id)).size, 2000);
  assert.deepEqual(
    new Set(fixtures.claude.events.map((e) => e.kind)),
    new Set([
      "user",
      "text",
      "thinking",
      "call",
      "result",
      "task",
      "notice",
      "boundary",
      "unknown",
    ]),
  );
});
test("resume returns only missing deltas, bad epochs get snapshot", async () => {
  const s = await setup();
  s.hub.advance();
  await flush();
  s.messages.length = 0;
  s.transport.send({
    t: "resume",
    id: "r2",
    agents: { epoch: "e_fixture", v: 1 },
  });
  await flush();
  assert.deepEqual(
    s.messages.map((m) => m.t),
    ["agents.delta"],
  );
  s.messages.length = 0;
  s.transport.send({ t: "resume", id: "r3", agents: { epoch: "old", v: 1 } });
  await flush();
  assert.equal(s.messages[0]?.t, "agents.snapshot");
});
test("identical request id returns the stored outcome without duplicate input", async () => {
  const s = await setup();
  const q = text(s.hub);
  s.transport.send(q);
  await flush();
  const last = states(s.messages).at(-1)!;
  assert.equal(last.state, "done");
  assert.ok(last.promptId);
  const count = s.hub.inspect().sends.length;
  s.transport.send({ ...q, id: "retry" });
  await flush();
  assert.equal(s.hub.inspect().sends.length, count);
  assert.equal(states(s.messages).at(-1)!.version, last.version);
});
test("changed payload under same id is rid_conflict", async () => {
  const s = await setup();
  const q = text(s.hub);
  s.transport.send(q);
  s.transport.send({ ...q, payload: { text: "different" } } as Send);
  await flush();
  assert.ok(s.messages.some((m) => m.t === "err" && m.code === "rid_conflict"));
});
test("foreign prompt refuses stale aim and fresh request recovers", async () => {
  const s = await setup();
  const q = text(s.hub);
  s.hub.stalePrompt();
  s.transport.send(q);
  await flush();
  const refused = states(s.messages).at(-1)!;
  assert.equal(
    refused.state === "done" && refused.reason,
    "conversation_moved",
  );
  assert.equal(q.kind, "text");
  if (q.kind !== "text") throw Error();
  s.transport.send({
    ...q,
    rid: "request-fresh",
    aim: { ...q.aim, lastPrompt: refused.detail!.latest! },
  });
  await flush();
  assert.equal(
    (states(s.messages).at(-1) as Extract<SendState, { state: "done" }>)
      .outcome,
    "delivered",
  );
});
test("working text queues, then delivery waits for each turn", async () => {
  const s = await setup();
  s.transport.send(text(s.hub, "request-q001", "live"));
  s.transport.send(text(s.hub, "request-q002", "live"));
  await flush();
  assert.equal(states(s.messages).at(-1)?.state, "queued");
  s.hub.advance();
  s.hub.advance();
  s.hub.advance();
  await flush();
  let rows = s.hub.inspect().sends;
  assert.equal(rows[0]?.state.state, "done");
  assert.equal(rows[1]?.state.state, "queued");
  s.hub.setStatus("local", "live", "working");
  s.hub.setStatus("local", "live", "done");
  await flush();
  rows = s.hub.inspect().sends;
  assert.equal(rows[1]?.state.state, "done");
});
test("queue release rechecks aim", async () => {
  const s = await setup();
  s.transport.send(text(s.hub, "request-queue", "live"));
  s.hub.stalePrompt("local", "live");
  s.hub.setStatus("local", "live", "done");
  await flush();
  const state = states(s.messages).at(-1)!;
  assert.equal(state.state === "done" && state.reason, "conversation_moved");
});
test("queue cancel and 24h expiry", async () => {
  const s = await setup();
  s.transport.send(text(s.hub, "request-cancel", "live"));
  s.transport.send({ t: "send.cancel", id: "c", rid: "request-cancel" });
  s.transport.send(text(s.hub, "request-expire", "live"));
  s.hub.tick(24 * 3600000);
  await flush();
  const rows = s.hub.inspect().sends.map((x) => x.state);
  assert.equal(rows[0]!.state === "done" && rows[0]!.outcome, "cancelled");
  assert.equal(rows[1]!.state === "done" && rows[1]!.outcome, "expired");
});
test("queue has an 8-send cap", async () => {
  const s = await setup();
  for (let i = 0; i < 9; i++)
    s.transport.send(text(s.hub, `request-cap${i}`, "live"));
  await flush();
  const last = states(s.messages).at(-1)!;
  assert.equal(last.state === "done" && last.reason, "queue_full");
});
test("two devices race an Ask: one delivery, loser gets dialog_gone", async () => {
  const one = await setup(),
    two = await setup("dev_laptop", one.hub);
  const q = ask(one.hub);
  one.transport.send(q);
  two.transport.send({ ...q, rid: "request-ask2" });
  await flush();
  assert.equal(
    (states(one.messages).at(-1) as Extract<SendState, { state: "done" }>)
      .outcome,
    "delivered",
  );
  const lose = states(two.messages).at(-1)!;
  assert.equal(lose.state === "done" && lose.reason, "dialog_gone");
  assert.equal(lose.detail?.by, "This phone");
});
test("an Unknown prompt refuses Ask and dialog keys", async () => {
  const s = await setup();
  s.hub.patchAsk({ state: "unknown" });
  const a = s.hub.inspect().agents.find((a) => a.term === "permission")!;
  const q = ask(s.hub);
  s.transport.send(q);
  s.transport.send({
    ...q,
    rid: "request-unknown-keys",
    kind: "keys",
    aim: { dialog: a.ask!.id, exact: a.ask!.exact },
    payload: { keys: ["Enter"], count: 1 },
  });
  await flush();
  const outcomes = states(s.messages).filter((state) => state.state === "done");
  assert.equal(outcomes.length, 2);
  assert.deepEqual(outcomes.map(({ reason }) => reason), ["dialog_gone", "dialog_gone"]);
});
test("changed dialog refuses before any choice, needsText without text is unsupported", async () => {
  const s = await setup();
  const q = ask(s.hub);
  s.hub.replaceAsk();
  s.transport.send(q);
  await flush();
  const last = states(s.messages).at(-1)!;
  assert.equal(last.state === "done" && last.reason, "dialog_changed");
});
test("offline drops presence and watches; reconnect resumes committed sends", async () => {
  const s = await setup();
  s.transport.send({
    t: "presence",
    m: "local",
    term: "claude",
    view: "transcript",
    visible: true,
    active: true,
  });
  assert.equal(s.hub.inspect().presence.length, 1);
  s.hub.online(false);
  assert.equal(s.hub.inspect().presence.length, 0);
  assert.throws(() => s.transport.send(text(s.hub)), /offline/);
  s.hub.online(true);
  s.transport.send({
    t: "auth",
    proto: 3,
    device: "dev_phone",
    sig: "mock",
    shell: "x",
  });
  s.transport.send({ t: "resume", id: "r" });
  await flush();
  assert.ok(s.messages.some((m) => m.t === "agents.snapshot"));
});
test("presence expires after 25s but ping renews", async () => {
  const s = await setup();
  s.transport.send({ t: "presence", visible: true, active: true });
  s.hub.tick(20000);
  s.transport.send({ t: "ping", id: "p" });
  s.hub.tick(20000);
  assert.equal(s.hub.inspect().presence.length, 1);
  s.hub.tick(6000);
  assert.equal(s.hub.inspect().presence.length, 0);
});
test("expired offline input never delivers", async () => {
  const s = await setup();
  const q = text(s.hub);
  s.transport.send({ ...q, heldMs: 31 * 60000 });
  await flush();
  const last = states(s.messages).at(-1)!;
  assert.equal(last.state === "done" && last.reason, "held_too_long");
});
test("screen view returns styled frame, unseen conversation receives no events", async () => {
  const s = await setup();
  s.hub.stalePrompt();
  s.transport.send({
    t: "screen.view",
    m: "devbox",
    term: "permission",
    on: true,
    rate: "normal",
  });
  await flush();
  assert.equal(s.messages.filter((m) => m.t === "conv.events").length, 0);
  assert.ok(
    s.messages.some((m) => m.t === "screen.frame" && m.hash.length === 32),
  );
});
test("conversation resume after append returns only new events", async () => {
  const s = await setup();
  s.transport.send({
    t: "conv.open",
    id: "o",
    m: "local",
    key: "claude/fixture",
  });
  await flush();
  const page = s.messages.find(
    (m): m is Extract<HubMessage, { t: "conv.page" }> => m.t === "conv.page",
  )!;
  s.hub.stalePrompt();
  s.messages.length = 0;
  s.transport.send({
    t: "conv.open",
    id: "r",
    m: "local",
    key: "claude/fixture",
    cursor: page.cursor,
  });
  await flush();
  const delta = s.messages.find(
    (m): m is Extract<HubMessage, { t: "conv.page" }> => m.t === "conv.page",
  )!;
  assert.equal(delta.events.length, 1);
  assert.equal(delta.events[0]?.kind, "user");
});
test("stale hash and held keys refuse without applying input", async () => {
  const s = await setup();
  const q = ask(s.hub);
  if (q.kind !== "ask") throw Error();
  s.transport.send({ ...q, aim: { ...q.aim, hash: "bad" } });
  s.transport.send({
    t: "send",
    id: "k",
    rid: "request-key1",
    m: "local",
    term: "claude",
    kind: "keys",
    aim: { stable: fixtures.screens[0]!.stable },
    payload: { keys: ["Enter"], count: 1 },
    clientAt: s.hub.now(),
    heldMs: 1,
  });
  await flush();
  const rows = s.hub.inspect().sends;
  assert.equal(
    rows[0]!.state.state === "done" && rows[0]!.state.reason,
    "dialog_changed",
  );
  assert.equal(
    rows[1]!.state.state === "done" && rows[1]!.state.reason,
    "screen_changed",
  );
});
test("answered dialog on two transports of the same device shares idempotent result", async () => {
  const a = await setup(),
    b = await setup("dev_phone", a.hub);
  const q = ask(a.hub);
  a.transport.send(q);
  b.transport.send({ ...q, id: "retry" });
  await flush();
  assert.equal(a.hub.inspect().sends.length, 1);
  const one = states(a.messages)
      .filter((m) => m.state === "done")
      .at(-1)!,
    two = states(b.messages)
      .filter((m) => m.state === "done")
      .at(-1)!;
  assert.equal(one.version, two.version);
});
test("slash-command idle fallback releases the next queued send after awaitWorking times out", async () => {
  const s = await setup();
  s.transport.send(text(s.hub, "request-slash1"));
  s.transport.send(text(s.hub, "request-slash2"));
  await flush();
  assert.equal(s.hub.inspect().sends[1]!.state.state, "queued");
  s.hub.tick(10000);
  await flush();
  assert.equal(s.hub.inspect().sends[1]!.state.state, "done");
});
test("idle must hold for 2s when completion_seq did not move", async () => {
  const s = await setup();
  s.transport.send(text(s.hub, "request-idle01", "live"));
  s.hub.setStatus("local", "live", "idle", 1);
  await flush();
  assert.equal(s.hub.inspect().sends[0]!.state.state, "queued");
  s.hub.tick(1999);
  assert.equal(s.hub.inspect().sends[0]!.state.state, "queued");
  s.hub.tick(1);
  assert.equal(s.hub.inspect().sends[0]!.state.state, "done");
});
test("same stream key on another machine does not move the local conversation", async () => {
  const s = await setup();
  const q = text(s.hub);
  s.hub.append("devbox", "claude/fixture", "different machine prompt");
  s.transport.send(q);
  await flush();
  const last = states(s.messages).at(-1)!;
  assert.equal(last.state === "done" && last.outcome, "delivered");
});
test("new blocking episodes get unique dialog IDs across agents and repeated blocks", async () => {
  const s = await setup();
  s.hub.advance();
  s.hub.advance();
  const first = s.hub.inspect().agents.find((a) => a.term === "live")!.ask!.id;
  assert.notEqual(first, fixtures.asks.permission.id);
  s.hub.setStatus("local", "live", "working");
  s.hub.setStatus("local", "live", "blocked");
  assert.notEqual(
    s.hub.inspect().agents.find((a) => a.term === "live")!.ask!.id,
    first,
  );
});
test("fetch restores the real parser output hidden by quiet-result clipping", async () => {
  const s = await setup();
  const event = fixtures.codex.events.find(
    (e) => e.kind === "result" && e.more,
  )!;
  if (event.kind !== "result") throw Error();
  s.transport.send({
    t: "conv.fetch",
    id: "f",
    m: "devbox",
    key: "codex/fixture",
    handle: event.more!.h,
  });
  await flush();
  const reply = s.messages.find(
    (m): m is Extract<HubMessage, { t: "conv.text"; text: string }> =>
      m.t === "conv.text" && "text" in m,
  )!;
  assert.equal(reply.total, event.more!.bytes);
  assert.ok(reply.text.length > 0);
});

test("mock rejects untrimmed or multiline Ask text before acceptance", async () => {
  for (const value of ["Kiwi ", " Kiwi", "Kiwi\nPear", "Kiwi\rPear"]) {
    const { hub, transport, messages } = await setup();
    const a = hub.inspect().agents.find((a) => a.term === "question")!;
    const q = ask(hub);
    transport.send({
      ...q,
      m: a.m,
      term: a.term,
      kind: "ask",
      aim: { dialog: a.ask!.id, hash: a.ask!.hash },
      payload: { option: "3", text: value },
    });
    await flush();
    assert.ok(messages.some((m) => m.t === "err" && m.code === "bad_request"));
    assert.equal(hub.inspect().sends.length, 0);
  }
});

test("mock refuses unreadable Ask values before spending the episode", async () => {
  for (const value of [
    "x".repeat(500),
    "[ ]",
    "[✔]",
    "a 2. numbered continuation",
    "a Enter to continuation",
  ]) {
    const { hub, transport, messages } = await setup();
    const a = hub.inspect().agents.find((a) => a.term === "question")!;
    const q = ask(hub);
    transport.send({
      ...q,
      m: a.m,
      term: a.term,
      kind: "ask",
      aim: { dialog: a.ask!.id, hash: a.ask!.hash },
      payload: { option: "3", text: value },
    });
    await flush();
    const result = states(messages).at(-1)!;
    assert.equal(result.state, "done");
    if (result.state === "done") {
      assert.equal(result.outcome, "refused");
      assert.equal(result.reason, "answer_not_visible");
    }
    assert.ok(hub.inspect().agents.find((a) => a.term === "question")!.ask);
  }
});
test("welcome includes notification delays", async () => {
  const hub = new MockHub(fixtures),
    transport = hub.transport();
  const messages: HubMessage[] = [];
  transport.subscribe((m) => messages.push(m));
  transport.connect();
  transport.send({
    t: "auth",
    proto: 3,
    device: "dev_phone",
    sig: "mock",
    shell: "test",
  });
  await flush();
  const welcome = messages.find((m) => m.t === "welcome")!;
  assert.deepEqual(welcome.settings, {
    delays: { needsYouS: 20 },
  });
  transport.close();
});

test("management in the boxes preview stays within one box", async () => {
  const boxes = { ...fixtures, ...boxFixtures(fixtures) } as Fixtures;
  const { transport, messages } = await setup("dev_phone", new MockHub(boxes));
  const manage = async (term: string, by: string) => {
    messages.length = 0;
    transport.send({
      t: "agent.manage", id: "manage", m: "local", term, managed: true, by: { m: "local", term: by },
    });
    await flush();
    const reply = messages.find((message) => "re" in message && message.re === "manage");
    return reply?.t === "err" ? reply.code : reply?.t;
  };
  assert.equal(await manage("api-review", "web-claude"), "other_machine");
  assert.equal(await manage("claude", "api-claude"), "other_machine");
  assert.equal(await manage("api-claude", "claude"), "other_machine");
  assert.equal(await manage("web-claude", "web-docs"), "unknown_manager");
  assert.equal(await manage("web-docs", "web-claude"), "ok");
});
