import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MockHub } from "./mockhub.ts";
import type { Fixtures } from "./mockhub.ts";
import type { ClientMessage, HubMessage } from "./protocol.ts";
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
  fetch: read("fetch"),
} as Fixtures;
const flush = () => new Promise<void>((r) => queueMicrotask(r));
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
test("fixtures cover all event kinds and 2,000 unique positions", () => {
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
  const hub = new MockHub(fixtures);
  hub.boxes.load("host-mixed");
  const s = await setup("dev_phone", hub);
  const v = hub.inspect().v;
  s.hub.setStatus("box:host","a-2-idle","working");
  await flush();
  s.messages.length = 0;
  s.transport.send({
    t: "resume",
    id: "r2",
    agents: { epoch: "e_fixture", v },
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
test("offline drops presence and watches; reconnect resumes the list", async () => {
  const s = await setup();
  s.transport.send({
    t: "presence",
    m: "box:host",
    term: "a-2-idle",
    view: "transcript",
    visible: true,
    active: true,
  });
  assert.equal(s.hub.inspect().presence.length, 1);
  s.hub.online(false);
  assert.equal(s.hub.inspect().presence.length, 0);
  assert.throws(() => s.transport.send({t:"resume",id:"offline"}), /offline/);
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
test("unseen conversation receives no events", async () => {
  const s = await setup();
  s.hub.append("local","claude/fixture","New message");
  await flush();
  assert.equal(s.messages.filter((m) => m.t === "conv.events").length, 0);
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
  s.hub.append("local","claude/fixture","New message");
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
test("fetch restores the real parser output hidden by quiet-result clipping", async () => {
  const s = await setup();
  const event = fixtures.codex.events.find(
    (e) => e.kind === "result" && e.more,
  )!;
  if (event.kind !== "result") throw Error();
  s.transport.send({
    t: "conv.fetch",
    id: "f",
    m: "local",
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
