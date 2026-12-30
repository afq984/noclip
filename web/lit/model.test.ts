import { Session, mockAuth } from "../client/index.ts";
import { mock, test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setImmediate } from "node:timers/promises";
import { MockHub } from "../shared/mockhub.ts";
import type { Fixtures } from "../shared/mockhub.ts";
import type { Agent, Box, Page, TranscriptEvent } from "../shared/protocol.ts";
import { BoxAsks, notReady } from "./box-asks.ts";
import {
  backgroundLine,
  boxOffer,
  listOrder,
  rowSays,
  showsStopped,
  shownStatus,
  stopWarning,
  toggleStopped,
} from "./boxes.ts";
import {
  HubStore,
  echoCovered,
  lastPrompt,
  mergeEvents,
  transcriptRange,
} from "./model.ts";
import { driverShown } from "./driver-word.ts";
import { plainFolder } from "./start-refused.ts";
import { classifyHref, parseMarkdown, spansText } from "./markdown.ts";

const read = (name: string): unknown =>
  JSON.parse(
    readFileSync(
      new URL(`../shared/fixtures/${name}.json`, import.meta.url),
      "utf8",
    ),
  );
const fixtures = Object.fromEntries(
  ["agents", "claude", "codex", "long", "asks", "screens", "fetch"].map(
    (name) => [name, read(name)],
  ),
) as unknown as Fixtures;
test("transcriptRange reads the six-field cursor and ignores older ones", () => {
  const start = "ffebe1cd:0123456789abcdef:10";
  assert.deepEqual(
    transcriptRange({
      start,
      cursor: "c3:ffebe1cd:0123456789abcdef:claude7:4498:6987f16a",
    }),
    { start: 10, end: 4498 },
  );
  assert.equal(
    transcriptRange({
      start,
      cursor: "c2:ffebe1cd:0123456789abcdef:claude7:identity1:4498:6987f16a",
    }),
    undefined,
  );
});
const settle = async () => {
  for (let i = 0; i < 8; i++) await setImmediate();
};
/** Until the mock's earlier page is here: it comes in a task of its own. */
const arrived = async (model: HubStore) => {
  while (model.readingEarlier) await setImmediate();
  await settle();
};
async function setup(
  t: { after: (fn: () => void) => void },
  route = "/a/local/claude",
) {
  const hub = new MockHub(fixtures);
  const transport = hub.transport();
  const model = new HubStore();
  model.route = route;
  t.after(() => model.dispose());
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  return { model, hub, transport };
}

test("a page cached under the older cursor is replaced by the fresh tail", async (t) => {
  const hub = new MockHub(fixtures);
  hub.enableChat(false);
  const storage = new Map<string, unknown>();
  const cacheKey = "page:local/claude/builder";
  const cached = () => storage.get(cacheKey) as Page | undefined;
  const sent: string[] = [];
  async function start() {
    const model = new HubStore();
    const transport = hub.transport();
    const send = transport.send.bind(transport);
    model.route = "/a/local/builder";
    model.storage.set = async (key, data) => {
      storage.set(key, structuredClone(data));
      return true;
    };
    model.storage.get = async <T>(key: string) => storage.get(key) as T;
    transport.send = (q) => {
      sent.push(q.t);
      send(q);
    };
    t.after(() => model.dispose());
    await model.start(new Session(transport, mockAuth, model.resume));
    await settle();
    return model;
  }
  hub.replayChatTranscript(
    [
      { id: "10:0", kind: "text", text: "Cached event" },
      { id: "50:0", kind: "user", source: "prompt", text: "Cached prompt" },
    ],
    [],
    { start: 0 },
  );
  (await start()).dispose();
  const old = cached()!;
  assert.equal(old.fromStart, true);
  // A page of the same generation, stored under the older seven-field cursor.
  storage.set(cacheKey, {
    ...old,
    cursor: "c2:fixture:gen:pv:identity1:100:anchor",
  });

  hub.replayChatTranscript(
    [{ id: "300:0", kind: "text", text: "Fresh tail" }],
    [],
    { start: 300 },
  );
  const model = await start();
  const page = model.page!;
  assert.deepEqual(
    page.events.map((e) => e.id),
    ["300:0"],
  );
  assert.equal(page.start, "fixture:gen:300");
  assert.equal(page.fromStart, false);
  assert.equal(page.previousPrompt, undefined);
  assert.deepEqual(transcriptRange(page), { start: 300, end: 301 });
  assert.deepEqual(cached(), page);

  sent.length = 0;
  model.earlier();
  await settle();
  assert.ok(sent.includes("conv.before"), "earlier rows can be loaded");
});

test("a page cached under another parser version is replaced by the fresh tail", async (t) => {
  const hub = new MockHub(fixtures);
  hub.enableChat(false);
  const storage = new Map<string, unknown>();
  const cacheKey = "page:local/claude/builder";
  const cached = () => storage.get(cacheKey) as Page | undefined;
  async function start() {
    const model = new HubStore();
    model.route = "/a/local/builder";
    model.storage.set = async (key, data) => {
      storage.set(key, structuredClone(data));
      return true;
    };
    model.storage.get = async <T>(key: string) => storage.get(key) as T;
    t.after(() => model.dispose());
    await model.start(new Session(hub.transport(), mockAuth, model.resume));
    await settle();
    return model;
  }
  hub.replayChatTranscript(
    [
      { id: "10:0", kind: "text", text: "Cached event" },
      { id: "50:0", kind: "user", source: "prompt", text: "Cached prompt" },
    ],
    [],
    { start: 0 },
  );
  (await start()).dispose();
  const old = cached()!;
  assert.equal(old.fromStart, true);
  // The same generation, read by an earlier parser, up to the tail's end.
  const pv = `${old.stream.pv}-earlier`;
  storage.set(cacheKey, {
    ...old,
    stream: { ...old.stream, pv },
    cursor: `c3:fixture:gen:${pv}:301:anchor`,
  });

  hub.replayChatTranscript(
    [{ id: "300:0", kind: "text", text: "Fresh tail" }],
    [],
    { start: 300 },
  );
  const page = (await start()).page!;
  assert.deepEqual(
    page.events.map((e) => e.id),
    ["300:0"],
  );
  assert.equal(page.stream.pv, old.stream.pv);
  assert.equal(page.start, "fixture:gen:300");
  assert.equal(page.fromStart, false);
  assert.equal(page.previousPrompt, undefined);
  assert.deepEqual(cached(), page);
});

test("an earlier page read by another parser version is dropped", async (t) => {
  const hub = new MockHub(fixtures);
  hub.enableChat(false);
  hub.replayChatTranscript([{ id: "300:0", kind: "text", text: "Tail" }], [], {
    start: 300,
  });
  const model = new HubStore();
  const transport = hub.transport();
  const send = transport.send.bind(transport);
  model.route = "/a/local/builder";
  transport.send = (q) => {
    if (q.t !== "conv.before") return send(q);
    const tail = model.page!;
    const pv = `${tail.stream.pv}-earlier`;
    transport.emit({
      t: "conv.page",
      ...tail,
      re: q.id,
      stream: { ...tail.stream, pv },
      fromStart: true,
      start: "fixture:gen:0",
      cursor: `c3:fixture:gen:${pv}:300:anchor`,
      events: [{ id: "20:0", kind: "text", text: "Older" }],
    });
  };
  t.after(() => model.dispose());
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  model.earlier();
  await settle();
  assert.deepEqual(
    model.page!.events.map((e) => e.id),
    ["300:0"],
  );
  assert.equal(model.page!.fromStart, false);
});

test("earlier page saves pending peer facts across a failed batch, disconnect and cache restore", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = new MockHub(fixtures);
  hub.enableChat(false);
  const storage = new Map<string, unknown>();
  const cacheKey = "page:local/claude/builder";
  const msg = "msg_pppppppppppppppp";
  const cached = () => storage.get(cacheKey) as Page | undefined;
  let attempts = 0;
  async function start() {
    const model = new HubStore();
    const transport = hub.transport();
    const send = transport.send.bind(transport);
    model.route = "/a/local/builder";
    model.storage.set = async (key, data) => {
      storage.set(key, structuredClone(data));
      return true;
    };
    model.storage.get = async <T>(key: string) => storage.get(key) as T;
    transport.send = (q) => {
      if (q.t === "conv.before") {
        const tail = model.page!;
        const cursor = "cursor:fixture:gen:pv:80:anchor";
        transport.emit({
          t: "chat.peerRefs",
          m: q.m,
          key: q.key,
          forCursor: cursor,
          forRequest: q.id,
          msgs: [msg],
        });
        transport.emit({
          t: "conv.page",
          ...tail,
          re: q.id,
          fromStart: true,
          start: "fixture:gen:0",
          cursor,
          events: [
            {
              id: "20:0",
              kind: "result",
              callId: "older",
              status: "ok",
              lines: 0,
              text: "",
              channel: { msgs: [{ msg, by: "agent" }] },
            },
          ],
        });
      } else if (q.t === "chat.get" && q.peer) {
        assert.deepEqual(q.msgs, [msg]);
        attempts++;
        if (attempts === 1)
          transport.emit({
            t: "err",
            re: q.id,
            code: "internal",
            msg: "retry",
          });
        if (attempts === 3)
          transport.emit({
            t: "chat.page",
            re: q.id,
            msgs: [],
            more: false,
            peerChat: {
              [msg]: {
                dir: "out",
                from: "Builder",
                to: "Reviewer",
                state: "read",
              },
            },
          });
      } else send(q);
    };
    t.after(() => model.dispose());
    await model.start(new Session(transport, mockAuth, model.resume));
    await settle();
    return { model, transport };
  }
  hub.replayChatTranscript([{ id: "90:0", kind: "text", text: "Tail" }], [], {
    start: 80,
  });
  const { model, transport } = await start();
  const tailCursor = model.page?.cursor;
  assert.ok(tailCursor);

  model.earlier();
  await settle();
  assert.equal(attempts, 1);
  assert.equal(cached()?.fromStart, true);
  assert.equal(cached()?.cursor, tailCursor);
  assert.deepEqual(cached()?.peerChatMissing, [msg]);

  t.mock.timers.tick(1_000);
  await settle();
  assert.equal(attempts, 2, "failed batch retried while online");
  transport.setOnline(false);
  await settle();
  assert.deepEqual(cached()?.peerChatMissing, [msg]);
  model.dispose();

  const restored = await start();
  assert.equal(
    attempts,
    3,
    "cached earlier rows retried without receiving their refs again",
  );
  assert.equal(restored.model.page?.peerChat?.[msg]?.state, "read");
  assert.equal(restored.model.page?.fromStart, true);
  assert.equal(restored.model.page?.cursor, tailCursor);
  assert.deepEqual(cached()?.peerChatMissing, []);
});

test("a live page replaces stale peer facts for its own references", async (t) => {
  const { model, transport } = await setup(t);
  const page = model.page!;
  const msg = "msg_pppppppppppppppp";
  const event: TranscriptEvent = {
    id: "999:0",
    kind: "result",
    callId: "latest",
    status: "ok",
    lines: 0,
    text: "",
    channel: { msgs: [{ msg, by: "agent" }] },
  };
  // An updated transcript result can refer to a record that has been removed.
  const first = {
    ...page,
    peerChat: {
      [msg]: { dir: "out", from: "Builder", to: "Reviewer", state: "read" },
      retained: { dir: "in", from: "Reviewer", to: "Builder", state: "queued" },
    },
  } as Page;
  model.pages = new Map(model.pages).set(model.draftKey, first);
  transport.emit({
    t: "conv.events",
    m: page.m,
    key: page.key,
    events: [event],
    cursor: page.cursor,
  });
  await settle();
  assert.equal(model.page?.peerChat?.[msg], undefined);
  assert.equal(model.page?.peerChat?.retained?.state, "queued");
});

test("a new hub's page replaces the event of a joined row by one for each message", async (t) => {
  const { model, transport } = await setup(t);
  const page = model.page!;
  const user = (
    id: TranscriptEvent["id"],
    uid: string,
    text: string,
  ): TranscriptEvent => ({
    id,
    uid,
    kind: "user",
    source: "prompt",
    text,
  });
  const old = {
    ...page,
    stream: { ...page.stream, gen: "aaaaaaaaaaaaaaaa" },
    events: [{ ...user("1048576:0", "b:0", "one\n\ntwo"), from: {} }],
  } as Page;
  model.pages = new Map(model.pages).set(model.draftKey, old);
  const split = [
    user("1048576:0", "a:0", "one"),
    user("1048576:1", "b:0", "two"),
  ];
  transport.emit({
    ...page,
    t: "conv.page",
    stream: { ...page.stream, gen: "bbbbbbbbbbbbbbbb" },
    events: split,
  });
  await settle();
  assert.deepEqual(model.page!.events, split);
});

test("positions merge numerically without duplicates; only actual prompts form an aim", () => {
  const a: TranscriptEvent = {
    id: "90:0",
    kind: "user",
    source: "prompt",
    text: "first",
  };
  const b: TranscriptEvent = {
    id: "100:0",
    kind: "user",
    source: "command",
    text: "/help",
  };
  const c: TranscriptEvent = {
    id: "100:1",
    kind: "user",
    source: "prompt",
    text: "second",
  };
  const merged = mergeEvents([b, a], [a, c]);
  assert.deepEqual(
    merged.map((e) => e.id),
    ["90:0", "100:0", "100:1"],
  );
  assert.equal(lastPrompt(merged), "100:1");
  assert.equal(lastPrompt([b]), null);
});
test("refused stale prompt stays retained; recovery uses a new rid and the latest aim", async (t) => {
  const { model, hub } = await setup(t);
  model.setDraft("keep my message");
  hub.stalePrompt();
  await model.compose();
  await settle();
  const first = model.sends[0]!;
  assert.equal(
    first.result?.state === "done" && first.result.reason,
    "conversation_moved",
  );
  assert.equal(first.label, "keep my message");
  model.retry(first);
  await settle();
  const sends = hub.inspect().sends;
  assert.equal(sends.length, 2);
  assert.notEqual(sends[0]!.request.rid, sends[1]!.request.rid);
  assert.equal(
    sends[1]!.state.state === "done" && sends[1]!.state.outcome,
    "delivered",
  );
  assert.ok(echoCovered(model.sends[0]!, model.page));
});
test("boxUpsert adds a box last and replaces one in its place", async (t) => {
  const { model, hub } = await setup(t);
  const { host } = hub.boxes as unknown as {
    host: { boxChanged(box: Box): void };
  };
  const box = (id: string, phase: Box["phase"]): Box => ({
    box: id,
    label: id,
    harnesses: ["claude"],
    phase,
  });
  host.boxChanged(box("b-one", "stopped"));
  host.boxChanged(box("b-two", "starting"));
  host.boxChanged(box("b-one", "running"));
  await settle();
  assert.deepEqual(
    model.boxes.map((b) => [b.box, b.phase]),
    [
      ["b-one", "running"],
      ["b-two", "starting"],
    ],
  );
});

// The mock's own lists, and the delta it sends when something changes. The hub
// puts only the changed machine in one.
type MockLists = {
  agents: Fixtures["agents"]["agents"];
  agentDelta(changes: {
    upsert: Fixtures["agents"]["agents"];
    machines?: Fixtures["agents"]["machines"];
  }): void;
};
async function machineList(t: { after: (fn: () => void) => void }) {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  const model = new HubStore();
  model.route = "/";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  const lists = hub as unknown as MockLists;
  const ids = () => model.machines.map((machine) => machine.m);
  assert.ok(ids().length > 2);
  return { own, hub, model, lists, ids };
}

test("a delta with one machine keeps the others, in their order", async (t) => {
  const { own, model, lists, ids } = await machineList(t);
  const before = ids();
  const changed = { ...own.agents.machines[1]!, state: "down" as const };
  lists.agentDelta({ upsert: [], machines: [changed] });
  await settle();
  assert.deepEqual(ids(), before);
  assert.deepEqual(model.machines[1], changed);
});

test("a snapshot drops a machine it no longer names", async (t) => {
  const { own, hub, ids } = await machineList(t);
  const gone = own.agents.machines.pop()!.m;
  hub.restart();
  hub.online(true);
  await settle();
  assert.deepEqual(
    ids(),
    own.agents.machines.map((machine) => machine.m),
  );
  assert.ok(!ids().includes(gone));
});

test("a restarted hub's machines, one delta each, all reach the list", async (t) => {
  const { own, hub, model, lists, ids } = await machineList(t);
  // The app is back before the hub has registered any machine.
  const machines = own.agents.machines.splice(0);
  const agents = lists.agents;
  lists.agents = [];
  hub.restart();
  hub.online(true);
  await settle();
  assert.deepEqual([ids(), model.agents], [[], []]);
  for (const machine of machines) {
    const own = agents.filter((a) => a.m === machine.m);
    lists.agents.push(...own);
    lists.agentDelta({ upsert: own, machines: [machine] });
  }
  await settle();
  // In the order of a snapshot from the real hub, which lists them by ID.
  assert.deepEqual(ids(), machines.map((machine) => machine.m).sort());
  assert.equal(model.agents.length, agents.length);
});

const said = (model: HubStore, text: string) =>
  !!model.page?.events.some((e) => e.kind === "text" && e.text === text);

test("a conversation asked for before its machine is there is asked for again", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  // A link or a notification, opened right after a hub restart.
  const machines = own.agents.machines.splice(0);
  const lists = hub as unknown as MockLists;
  const agents = lists.agents;
  lists.agents = [];
  const model = new HubStore();
  model.route = `/c/local/${own.claude.key}`;
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  assert.equal(!!model.page, false);
  for (const machine of machines) own.agents.machines.push(machine);
  lists.agents = agents;
  lists.agentDelta({ upsert: agents, machines });
  await settle();
  assert.ok(model.page?.events.length);
});

test("a link to a machine that is away opens once it is back", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  const model = new HubStore();
  model.route = "/";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  hub.setMachine("devbox", "down");
  await settle();
  model.route = `/c/devbox/${own.claude.key}`;
  model.openRoute();
  await settle();
  assert.equal(!!model.page, false);
  hub.setMachine("devbox", "up");
  await settle();
  assert.ok(model.page?.events.length);
});

test("a conversation follows again once its machine's link is back", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  const model = new HubStore();
  model.route = "/a/local/claude";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  const opens = () => hub.inspect().conversationReads;
  assert.equal(opens(), 1);
  hub.setMachine("local", "down");
  await settle();
  hub.say("local", model.key!, "Written while the link was down");
  await settle();
  assert.ok(!said(model, "Written while the link was down"));
  hub.setMachine("local", "up");
  await settle();
  assert.ok(said(model, "Written while the link was down"));
  hub.say("local", model.key!, "Written after it came back");
  await settle();
  assert.ok(said(model, "Written after it came back"));
  // Another machine's link says nothing about this conversation.
  const before = opens();
  hub.setMachine("devbox", "down");
  hub.setMachine("devbox", "up");
  await settle();
  assert.equal(opens(), before);
});

test("a machine listed as up that the hub can't reach isn't asked at every update", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  const model = new HubStore();
  model.route = "/";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  // The hub refuses for want of a link, but its list still shows the machine up.
  own.agents.machines.find((x) => x.m === "devbox")!.state = "down";
  model.route = `/c/devbox/${own.claude.key}`;
  model.openRoute();
  await settle();
  const asked = hub.inspect().conversationReads;
  for (let i = 0; i < 25; i++)
    (hub as unknown as MockLists).agentDelta({ upsert: [] });
  await settle();
  assert.equal(hub.inspect().conversationReads, asked);
  // The list catches up, and the page loads when the machine returns.
  hub.setMachine("devbox", "down");
  await settle();
  hub.setMachine("devbox", "up");
  await settle();
  assert.ok(model.page?.events.length);
});

test("a saved card answer goes with a removed agent, and waits a day for a missing one", async (t) => {
  const hub = new MockHub(structuredClone(fixtures));
  const model = new HubStore();
  model.route = "/";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  const asked = model.agents.find((a) => a.ask)!;
  const here = `ask:${asked.m}/${asked.term}/${asked.ask!.id}/`;
  // For an agent that ended while the app was closed: no list has it, no delta removes it.
  const ended = `ask:${asked.m}/ended/dlg_old/`;
  model.keepAnswer(here, { text: "half written" });
  model.keepAnswer(ended, { text: "private words" });
  const reconnect = async () => {
    hub.restart();
    hub.online(true);
    await settle();
  };
  const now = Date.now();
  const clock = t.mock.method(Date, "now", () => now + 23 * 3_600_000);
  await reconnect();
  assert.deepEqual(Object.keys(model.drafts), [here, ended]);
  clock.mock.mockImplementation(() => now + 25 * 3_600_000);
  await reconnect();
  // The listed prompt's answer has no time limit.
  assert.deepEqual(Object.keys(model.drafts), [here]);
  // A removal needs no wait.
  clock.mock.restore();
  hub.removeAgent(asked.m, asked.term);
  await settle();
  assert.deepEqual(model.drafts, {});
});

test("a conversation that can't be read raises no banner, also once it was left", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  const model = new HubStore();
  model.route = "/";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  hub.setMachine("devbox", "down");
  await settle();
  const asked = hub.inspect().conversationReads;
  // The first is left again before the hub has answered.
  for (const key of [own.claude.key, "claude/another"]) {
    model.route = `/c/devbox/${key}`;
    model.openRoute();
  }
  await settle();
  assert.equal(hub.inspect().conversationReads, asked + 2);
  assert.equal(model.error, "");
});

test("a machine the list doesn't have is named as that, once the list is here", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  // The mock has the machine's conversations, and doesn't list it yet.
  const machines = own.agents.machines;
  const [devbox] = machines.splice(
    machines.findIndex((x) => x.m === "devbox"),
    1,
  );
  const model = new HubStore();
  t.after(() => model.dispose());
  model.route = `/c/devbox/${own.claude.key}`;
  assert.equal(model.away(), undefined);
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  assert.deepEqual(model.away(), ["devbox", "isn't connected to this hub"]);
  assert.equal(model.error, "");
  model.route = `/c/box:one/${own.claude.key}`;
  assert.equal(model.away(), undefined);
  // It registers: the line goes by itself, and the page is asked for again.
  model.route = `/c/devbox/${own.claude.key}`;
  model.openRoute();
  await settle();
  machines.push(devbox!);
  (hub as unknown as MockLists).agentDelta({
    upsert: [],
    machines: [devbox!],
  });
  await settle();
  assert.equal(model.away(), undefined);
  assert.ok(model.page?.events.length);
});

test("a stored page never replaces the hub's, and is read only while signed in", async (t) => {
  const own = structuredClone(fixtures);
  const hub = new MockHub(own);
  const model = new HubStore();
  model.route = "/";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  const stored = { key: own.claude.key, cursor: "c3:1", events: [] };
  const reads: ((page: unknown) => void)[] = [];
  t.mock.method(model.storage, "get", (key: string) =>
    key.startsWith("page:")
      ? new Promise((resolve) => reads.push(resolve))
      : Promise.resolve(undefined),
  );
  const open = async (key: string) => {
    model.route = `/c/devbox/${key}`;
    model.openRoute();
    await settle();
  };
  // The hub's page comes while the phone is still reading.
  await open(own.claude.key);
  const fresh = model.page;
  assert.ok(fresh?.events.length);
  reads[0]!(stored);
  await settle();
  assert.equal(model.page, fresh);
  // A read that ends after unpairing belongs to the hub left behind, and nothing is read then.
  hub.setMachine("devbox", "down");
  await settle();
  await open("claude/unseen");
  assert.equal(reads.length, 2);
  model.clearLocal();
  reads[1]!(stored);
  await settle();
  assert.equal(!!model.page, false);
  await open("claude/unseen");
  assert.equal(reads.length, 2);
});

test("a list the hub cuts into pages reaches the model as one", async (t) => {
  const hub = new MockHub(fixtures);
  hub.pageBytes = 600;
  const model = new HubStore();
  model.route = "/";
  const counts: number[] = [];
  t.after(() => model.dispose());
  const session = new Session(hub.transport(), mockAuth, model.resume);
  session.subscribe((m) => {
    if (m.t === "agents.snapshot") counts.push(m.agents.length);
    assert.notEqual(m.t, "agents.page");
  });
  await model.start(session);
  await settle();
  assert.ok(fixtures.agents.agents.length > 2);
  assert.deepEqual(counts, [fixtures.agents.agents.length]);
  assert.equal(model.agents.length, fixtures.agents.agents.length);
});

test("what the welcome says of boxes is there on the next load, with no connection", async (t) => {
  const storage = new Map<string, unknown>();
  async function start(hub: MockHub, online: boolean) {
    const model = new HubStore();
    model.route = "/";
    model.storage.set = async (key, data) => {
      storage.set(key, structuredClone(data));
      return true;
    };
    model.storage.get = async <T>(key: string) => storage.get(key) as T;
    const transport = hub.transport();
    if (!online) transport.connect = () => {};
    t.after(() => model.dispose());
    await model.start(new Session(transport, mockAuth, model.resume));
    await settle();
    return model;
  }
  const hub = new MockHub(fixtures);
  hub.boxes.load("off");
  const connected = await start(hub, true);
  const told = connected.boxSupport;
  assert.ok(told?.off && told.harnesses.length);
  const reloaded = await start(new MockHub(fixtures), false);
  assert.equal(reloaded.online, false);
  assert.deepEqual(reloaded.boxSupport, told);

  // A hub that can't run boxes says nothing of them, and the last answer goes.
  const without = new MockHub(fixtures);
  without.boxes.load("old-hub");
  assert.equal((await start(without, true)).boxSupport, undefined);
  assert.equal(
    (await start(new MockHub(fixtures), false)).boxSupport,
    undefined,
  );
});

test("a box's rows go newest first, whatever order they came in", () => {
  const model = new HubStore();
  const box = (id: string): Box => ({
    box: id,
    label: id,
    harnesses: [],
    phase: "running",
  });
  const agent = (term: string, at?: string): Agent => ({
    ...fixtures.agents.agents[0]!,
    term,
    ...(at ? { box: { box: at, agent: term } } : {}),
  });
  model.boxes = [box("b-2"), box("b-1")];
  model.agents = [
    agent("t-9"),
    agent("a-03", "b-1"),
    agent("a-02", "b-2"),
    agent("t-1"),
    agent("a-01", "b-1"),
  ];
  assert.deepEqual(
    listOrder(model).map((a) => a.term),
    ["a-02", "a-03", "a-01", "t-9", "t-1"],
  );
});

test("an agent goes by the time it was created, or the hub's last start", async (t) => {
  const { model } = await setup(t);
  const agent = (term: string, startedAt?: number): Agent => ({
    ...fixtures.agents.agents[0]!,
    m: "box:b-1",
    term,
    box: { box: "b-1", agent: term },
    driver: {
      state: "live",
      run: `j-${term}`,
      ...(startedAt ? { startedAt } : {}),
    },
  });
  model.boxes = [{ box: "b-1", label: "one", harnesses: [], phase: "running" }];
  const at = (ms: number) => `a-${ms.toString(16).padStart(12, "0")}-x`;
  // The first was resumed after the others were created.
  model.agents = [
    agent(at(1000), 4000),
    agent(at(2000)),
    agent(at(3000), 3000),
  ];
  assert.deepEqual(
    listOrder(model).map((a) => a.term),
    [at(1000), at(3000), at(2000)],
  );
});

test("stopped agents go after their box's others, newest first, but not the one that's open", async (t) => {
  const { model } = await setup(t);
  const agent = (
    term: string,
    state: "live" | "stopped",
    more: Partial<Agent> = {},
  ): Agent => ({
    ...fixtures.agents.agents[0]!,
    m: "box:b-1",
    term,
    box: { box: "b-1", agent: term },
    driver: { state, run: `j-${term}` },
    ...more,
  });
  model.boxes = [{ box: "b-1", label: "one", harnesses: [], phase: "running" }];
  model.agents = [
    agent("a-1", "stopped"),
    agent("a-2", "live"),
    agent("a-3", "stopped"),
    agent("a-4", "stopped", { outcome: "unknown" }),
    agent("a-5", "live"),
  ];
  const order = () => listOrder(model).map((a) => a.term);
  assert.deepEqual(order(), ["a-5", "a-4", "a-2", "a-3", "a-1"]);
  // Open while the fold is closed, it keeps its place among the others.
  model.route = "/a/box:b-1/a-1";
  assert.deepEqual(order(), ["a-5", "a-4", "a-2", "a-1", "a-3"]);
  // Opened inside the fold, it stays there.
  model.folded = { "stopped:b-1": true };
  assert.deepEqual(order(), ["a-5", "a-4", "a-2", "a-3", "a-1"]);
});

test("a host agent's row reads done until its result has been on screen", async (t) => {
  const { model } = await setup(t);
  const receive = (message: object) =>
    model["receive"](message as Parameters<(typeof model)["receive"]>[0]);
  const agent = (completionSeq: number): Agent => ({
    ...fixtures.agents.agents[0]!,
    m: "box:host",
    term: "a",
    box: { box: "host", agent: "a" },
    transcript: true,
    conv: { key: "claude/s", liveness: "live" },
    status: "idle",
    completionSeq,
  });
  const delta = (a: Agent) =>
    receive({
      t: "agents.delta",
      epoch: "e",
      base: 1,
      v: 2,
      upsert: [a],
    });
  const shown = () => shownStatus(model, model.agents[0]!);
  const list = (a: Agent) =>
    receive({
      t: "agents.snapshot",
      epoch: "e",
      v: 1,
      agents: [a],
      machines: model.machines,
    });
  // A device that has had no list says Done of nothing, and takes its first as seen.
  model.read = {};
  model.agents = [agent(1)];
  assert.equal(shown(), "idle");
  list(agent(1));
  assert.equal(shown(), "idle");
  // What finished while the app was closed is Done with the next list.
  list(agent(2));
  assert.equal(shown(), "done");
  model.read = { "first list": 1 };
  // Nothing finished yet.
  model.agents = [agent(0)];
  assert.equal(shown(), "idle");
  delta(agent(1));
  assert.equal(shown(), "done");
  // While agents of its own run behind it, it's still at work.
  delta({ ...agent(1), background: { agents: 2, commands: 1 } });
  assert.equal(shown(), "working");
  assert.equal(backgroundLine(model.agents[0]!), "2 subagents");
  assert.equal(
    stopWarning(
      { box: "host", label: "Host", harnesses: [], phase: "running" },
      model.agents,
    ),
    "1 agent with unfinished work. It may be lost; files stay.",
  );
  delta({ ...agent(1), background: { commands: 1 } });
  assert.equal(shown(), "done");
  assert.equal(backgroundLine(model.agents[0]!), "1 command running");
  // A turn's own line matters more than a command beside it.
  delta({ ...agent(1), status: "working", background: { commands: 2 } });
  assert.equal(backgroundLine(model.agents[0]!), undefined);
  delta(agent(1));
  model.route = "/a/box:host/a";
  model.openRoute();
  assert.equal(shown(), "idle");
  // It finishes again while open.
  delta(agent(2));
  assert.equal(shown(), "idle");
  model.route = "/";
  delta(agent(3));
  assert.equal(shown(), "done");
});

test("a box with nothing but ended agents shows them, and goes on showing them", async (t) => {
  const { model } = await setup(t);
  const agent = (term: string, state: "live" | "stopped" | "failed") =>
    ({
      ...fixtures.agents.agents[0]!,
      m: "box:b-1",
      term,
      box: { box: "b-1", agent: term },
      driver: { state, run: `j-${term}` },
    }) as Agent;
  const ended = [agent("a-1", "stopped"), agent("a-2", "failed")];
  const shows = () => showsStopped(model, "b-1");
  model.agents = ended;
  assert.ok(shows());
  // One resumes: the others don't vanish.
  model.agents = [agent("a-1", "live"), ended[1]!];
  assert.ok(shows());
  // The user's own closing is heeded, then and the next time.
  toggleStopped(model, "b-1");
  assert.ok(!shows());
  model.agents = ended;
  assert.ok(shows());
  toggleStopped(model, "b-1");
  assert.ok(!shows());
  assert.equal(model.folded["stopped:b-1"], false);
  // Closing it while others work isn't kept: it opens when they've all ended.
  toggleStopped(model, "b-1");
  model.agents = [agent("a-1", "live"), ended[1]!];
  toggleStopped(model, "b-1");
  assert.equal(model.folded["stopped:b-1"], undefined);
  assert.ok(!shows());
  model.agents = ended;
  assert.ok(shows());
});

test("offline sends retain their rid and original aim across reconnect", async (t) => {
  const { model, hub } = await setup(t);
  hub.online(false);
  model.setDraft("held safely");
  await model.compose();
  await settle();
  const pending = model.sends[0]!,
    rid = pending.request.rid;
  const aim = structuredClone(pending.request.aim);
  assert.equal(pending.state, "held");
  assert.equal(hub.inspect().sends.length, 0);
  hub.stalePrompt();
  hub.online(true);
  await settle();
  const sent = hub.inspect().sends[0]!;
  assert.equal(sent.request.rid, rid);
  assert.deepEqual(sent.request.aim, aim);
  assert.equal(
    sent.state.state === "done" && sent.state.reason,
    "conversation_moved",
  );
});
test("another device wins an offline Ask without altering the unrelated draft", async (t) => {
  const { model, hub } = await setup(t, "/a/devbox/permission");
  model.setDraft("unrelated draft");
  hub.online(false);
  hub.raceAsk();
  await model.answer(model.agent!.ask!, "1", "Yes");
  await settle();
  assert.equal(model.askLocked, true);
  hub.online(true);
  await settle();
  assert.equal(model.draft, "unrelated draft");
  assert.equal(
    model.sends[0]!.result?.state === "done" && model.sends[0]!.result.reason,
    "dialog_gone",
  );
  assert.equal(model.agent!.answered?.by, "Work laptop");
});
test("key sends use live exact dialog aim and do not count storage latency as offline holding", async (t) => {
  const { model, hub } = await setup(t, "/a/devbox/permission");
  model.keypress("Down");
  await settle();
  const send = hub.inspect().sends[0]!;
  assert.equal(send.request.kind, "keys");
  assert.equal(send.request.heldMs, 0);
  assert.equal(send.state.state === "done" && send.state.outcome, "delivered");
  hub.online(false);
  model.keypress("Enter");
  await settle();
  assert.equal(hub.inspect().sends.length, 1);
});
test("a crash after durable enqueue recovers by querying and replaying the original request", async (t) => {
  const { model, hub } = await setup(t);
  hub.online(false);
  model.setDraft("crash recovery");
  await model.compose();
  await settle();
  const p = model.sends[0]!;
  p.state = "sending";
  hub.online(true);
  await settle();
  assert.equal(hub.inspect().sends[0]!.request.rid, p.request.rid);
  assert.equal(
    model.sends[0]!.result?.state === "done" && model.sends[0]!.result.outcome,
    "delivered",
  );
});
test("Markdown keeps markup as prose and rejects executable or obfuscated URL schemes", () => {
  for (const bad of [
    "javascript:alert(1)",
    "data:text/html,test",
    "java\u0001script:alert(1)",
    "//example.com",
    "\\evil.test",
  ])
    assert.equal(classifyHref(bad), null);
  const blocks = parseMarkdown(
    "<img src=x onerror=alert(1)>\n\n**safe** [bad](javascript:alert(1))",
  );
  assert.equal(blocks[0]?.kind, "paragraph");
  assert.ok(
    blocks[0]?.kind === "paragraph" &&
      spansText(blocks[0].spans).includes("<img"),
  );
  assert.equal(
    classifyHref("https://example.com")?.href,
    "https://example.com",
  );
});

test("unknown resend needs completed verification and explicit confirmation", async (t) => {
  const hub = new MockHub(fixtures),
    transport = hub.transport();
  const posted: import("../shared/protocol.ts").ClientMessage[] = [],
    post = transport.send.bind(transport);
  transport.send = (q) => {
    posted.push(q);
    post(q);
  };
  const model = new HubStore();
  model.route = "/a/local/claude";
  t.after(() => model.dispose());
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  model.setDraft("uncertain message");
  await model.compose();
  await settle();
  const row = model.sends[0]!;
  const result = (
    verification: import("../shared/protocol.ts").Verification,
    version: number,
  ) =>
    transport.emit({
      t: "send.state",
      rid: row.request.rid,
      version,
      at: Date.now(),
      state: "done",
      outcome: "unknown",
      verification,
    });
  result("pending", 1000);
  await settle();
  await model.resend(row, true);
  assert.equal(hub.inspect().sends.length, 1);
  result("exhausted", 1001);
  await settle();
  await model.resend(row, true);
  assert.equal(hub.inspect().sends.length, 1);
  model.checkDelivery(row);
  assert.equal(posted.at(-1)?.t, "send.verify");
  result("not_found", 1002);
  await settle();
  model.setDraft("another draft");
  await model.resend(row);
  assert.equal(hub.inspect().sends.length, 1);
  await model.resend(row, true);
  await settle();
  const sends = hub.inspect().sends;
  assert.equal(sends.length, 2);
  assert.notEqual(sends[1]!.request.rid, row.request.rid);
  assert.equal(sends[1]!.request.resendOf, row.request.rid);
  assert.equal(model.draft, "another draft");
});

test("signal consumers observe fetch and outbox snapshots without a DOM or render heartbeat", async (t) => {
  const { Signal } = await import("signal-polyfill");
  const { model, hub } = await setup(t, "/a/devbox/codex");
  const clip = new Signal.Computed(
    () => model.fetched.get("c2eca742:0123456789abcdef:308:0/text")?.text,
  );
  assert.equal(clip.get(), undefined);
  model.fetchMore("c2eca742:0123456789abcdef:308:0/text");
  await settle();
  assert.equal(clip.get(), "duplicate output\nsecond block");
  const drafts = new Signal.Computed(() => model.draft);
  model.setDraft("held signal");
  assert.equal(drafts.get(), "held signal");
  hub.online(false);
  const count = new Signal.Computed(() => model.sends.length);
  assert.equal(count.get(), 0);
  await model.compose();
  assert.equal(count.get(), 1);
  const before = model.pending;
  model.cancel(model.sends[0]!);
  assert.notEqual(model.pending, before);
  assert.equal(count.get(), 0);
});

test("enqueues arriving during an asynchronous outbox flush are also delivered", async (t) => {
  const { model, hub } = await setup(t);
  const write = model.storage.set.bind(model.storage);
  let release!: () => void;
  const blocked = new Promise<void>((resolve) => {
    release = resolve;
  });
  let waiting = false;
  model.storage.set = async (key, value) => {
    if (
      key === "pending" &&
      !waiting &&
      model.sends.some((p) => p.state === "sending")
    ) {
      waiting = true;
      await blocked;
    }
    return write(key, value);
  };
  await model.compose("first");
  await model.compose("second");
  release();
  await settle();
  assert.equal(hub.inspect().sends.length, 2);
});

test("a push answer is inert for three seconds, then held until a fresh snapshot confirms its aim", async (t) => {
  const { model, hub } = await setup(t, "/a/devbox/permission");
  t.mock.timers.enable({ apis: ["setTimeout"] });
  hub.online(false);
  const ask = model.agent!.ask!;
  model.push.open({ t: "push.open", url: "/a/devbox/permission", ask });
  assert.equal(model.answer(ask, "1", "Yes"), undefined);
  assert.equal(model.pending.length, 0);
  t.mock.timers.tick(3000);
  await model.answer(ask, "1", "Yes");
  await settle();
  assert.equal(model.pending[0]!.state, "held");
  assert.equal(hub.inspect().sends.length, 0);
  hub.online(true);
  await settle();
  const sent = hub.inspect().sends[0]!;
  assert.equal(sent.request.kind, "ask");
  assert.deepEqual(sent.request.aim, { dialog: ask.id, hash: ask.hash });
  assert.equal(sent.state.state === "done" && sent.state.outcome, "delivered");
});

test("interrupts share a synchronous guard and no key rows enter storage", async (t) => {
  const { model, hub } = await setup(t, "/a/local/live");
  const writes: { request: { kind: string } }[][] = [];
  const save = model.storage.set.bind(model.storage);
  model.storage.set = async (key, value) => {
    if (key === "pending")
      writes.push(structuredClone(value) as { request: { kind: string } }[]);
    return save(key, value);
  };
  const first = model.keypress("Escape", "stop");
  assert.equal(model.keypress("Escape", "ask"), undefined);
  await first;
  await settle();
  assert.equal(hub.inspect().sends.length, 1);
  assert.equal(model.interruptPending, true);
  assert.equal(
    model.pending.some((p) => p.request.kind === "interrupt"),
    false,
  );
  assert.ok(writes.length > 0);
  assert.ok(
    writes.every((rows) =>
      rows.every((p) => !["keys", "interrupt"].includes(p.request.kind)),
    ),
  );
  hub.setStatus("local", "live", "idle");
  await settle();
  assert.equal(model.interruptPending, false);
});

test("an input receipt from a previous status never creates a new refusal notice", async (t) => {
  const { model, hub } = await setup(t, "/a/local/live");
  hub.holdSendRequests(true);
  hub.inputFailure("input_busy");
  await model.keypress("Escape", "stop");
  await settle();
  hub.setStatus("local", "live", "done");
  await settle();
  hub.holdSendRequests(false);
  await settle();
  assert.equal(model.inputNotice, undefined);
  assert.equal(
    model.pending.some((p) => p.request.kind === "interrupt"),
    false,
  );
});

test("earlier pages retain the live cursor and merge scoped agent metadata", async (t) => {
  const hub = new MockHub(fixtures);
  hub.pageRows = 2;
  const model = new HubStore();
  model.route = "/a/local/claude";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  assert.equal(model.page?.events.length, 2);
  assert.equal(model.page?.fromStart, false);
  const cursor = model.page!.cursor;
  for (let n = 0; !model.page!.fromStart; n++) {
    assert.ok(n < fixtures.claude.events.length);
    model.earlier();
    await arrived(model);
    assert.equal(model.page!.cursor, cursor);
  }
  assert.deepEqual(model.page!.events, fixtures.claude.events);
});

test("a prompt-free tail supplies the composer anchor across earlier pages", async (t) => {
  const hub = new MockHub(fixtures);
  hub.pageRows = 1;
  const model = new HubStore();
  model.route = "/a/local/claude";
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  const anchor = lastPrompt(fixtures.claude.events);
  assert.ok(anchor);
  assert.equal(lastPrompt(model.page!.events), null);
  assert.equal(model.page!.previousPrompt, anchor);
  model.setDraft("send from a partial turn");
  await model.compose();
  await settle();
  const send = hub.inspect().sends[0]!;
  assert.equal(
    send.request.kind === "text" && send.request.aim.lastPrompt,
    anchor,
  );
  assert.equal(send.state.state === "done" && send.state.outcome, "delivered");
  model.earlier();
  await arrived(model);
  assert.equal(model.page!.previousPrompt, anchor);
});

test("read errors use recovery sentences and failed text fetches can retry", async (t) => {
  const { model } = await setup(t);
  model.fetchMore("missing-handle");
  await settle();
  assert.equal(
    model.error,
    "This part of the conversation could not be found.",
  );
  assert.equal(model.fetching.size, 0);
  model.fetchMore("missing-handle");
  await settle();
  assert.equal(model.fetching.size, 0);
});

test("a part of a cut text asked for twice is added once", async (t) => {
  const { model, hub } = await setup(t, "/a/devbox/codex");
  const whole = ["a", "b", "c"].map((c) => c.repeat(20480)).join("");
  hub.fixtures.fetch.long = { key: model.key!, text: whole };
  const press = async (times: number) => {
    for (let i = 0; i < times; i++) model.fetchMore("long");
    await settle();
    return model.fetched.get("long")!;
  };
  // Pressed again before the answer is here, for the first part and for a later one.
  for (const parts of [1, 2, 3]) {
    const shown = await press(2);
    assert.equal(shown.loaded, parts * 20480);
    assert.equal(shown.text, whole.slice(0, shown.loaded));
  }
  assert.equal(model.readText("long"), whole);
});

// A request ID is at most 16 characters and unique per connection (api.md, Envelope); the hub
// answers bad_request otherwise, and the mock enforces the same.
test("request IDs fit the hub's 16 characters at every counter value, and sends work past 999", async (t) => {
  const { model, hub } = await setup(t);
  model["seq"] = 997;
  for (const text of ["a", "b", "c", "d", "e"]) {
    model.setDraft(text);
    await model.compose();
    await settle();
  }
  assert.equal(model.error, "");
  const sends = hub.inspect().sends;
  assert.equal(sends.length, 5);
  assert.deepEqual(
    sends.map((s) => s.request.id.length <= 16),
    [true, true, true, true, true],
  );
  assert.ok(model["seq"] > 1000);
  // Past the hub's per-connection budget of 65,536 requests, and at the last counter value that
  // still fits.
  const seen = new Set<string>();
  model["seq"] = 0;
  for (let i = 0; i < 70_000; i++) seen.add(model.id());
  assert.equal(seen.size, 70_000);
  model["seq"] = 36 ** 8 - 2;
  assert.equal(model.id().length, 16);
});
test("request IDs differ between page loads", () => {
  const loads = Array.from({ length: 200 }, () => new HubStore());
  const ids = new Set<string>();
  for (const load of loads) for (let i = 0; i < 50; i++) ids.add(load.id());
  loads.forEach((load) => load.dispose());
  assert.equal(ids.size, 200 * 50);
});
test("a rejection restores the send in flight, never one an earlier load left", async (t) => {
  // Load A leaves two sends in the outbox. Load B starts with its counter where A's ended, so a
  // format that repeats across loads would give B's next request A's last ID.
  const a = await setup(t);
  a.hub.online(false);
  for (const text of ["first", "second"]) {
    a.model.setDraft(text);
    await a.model.compose();
  }
  await settle();
  const left = structuredClone(a.model["pending"]);
  assert.equal(left.length, 2);
  const b = await setup(t);
  b.model["pending"] = left.map((p) => ({ ...p, state: "sending" as const }));
  b.model["seq"] = a.model["seq"] - 1;
  b.hub.holdSendRequests(true);
  b.model.setDraft("bad");
  await b.model.compose();
  await settle();
  b.hub.rejectHeldSend("bad");
  await settle();
  assert.equal(b.model.draft, "bad");
  assert.deepEqual(
    b.model.sends.map((p) => [
      p.state,
      "text" in p.request.payload && p.request.payload.text,
    ]),
    [
      ["sending", "first"],
      ["sending", "second"],
    ],
  );
});
test("an error naming a queued send never touches it", async (t) => {
  const { model, hub } = await setup(t);
  hub.online(false);
  model.setDraft("accepted earlier");
  await model.compose();
  await settle();
  const p = model.sends[0]!;
  p.state = "queued";
  model["receive"]({
    t: "err",
    re: p.request.id,
    code: "bad_request",
    msg: "",
  });
  await settle();
  assert.equal(model.draft, "");
  assert.deepEqual(
    model.sends.map((p) => p.state),
    ["queued"],
  );
});

// The answer receipt: "You" is this client's own send of the answer, not a device's name.
const delivered = { t: "send.state", state: "done", outcome: "delivered" };
function askSend(
  dialog: string,
  payload: Record<string, unknown>,
  extra: Record<string, unknown> = {},
) {
  return {
    request: {
      t: "send",
      id: "x",
      rid: (extra.rid as string | undefined) ?? `rid-${dialog}`,
      m: "local",
      term: "claude",
      kind: "ask",
      aim: { dialog },
      payload,
    },
    label: "Send",
    createdAt: 0,
    state: "done",
    ...extra,
  } as unknown as HubStore["pending"][number];
}
const answered = (by: string, label: string, extra = {}) => ({
  dialog: "d1",
  by,
  label,
  at: 0,
  ...extra,
});
test("the receipt names what this device chose, and never a device name for 'You'", () => {
  const model = new HubStore();
  model["pending"] = [
    askSend("d1", { option: "o1" }, { chose: ["Astro"], result: delivered }),
    askSend(
      "d2",
      {
        answers: [
          { q: 0, picks: [1] },
          { q: 1, picks: [0, 2] },
        ],
      },
      { chose: ["Hugo", "Search", "Dark mode"], result: delivered },
    ),
    askSend("d3", { option: "o2", text: "my words" }, { result: delivered }),
  ];
  // The hub's own label for this device is irrelevant: its name is "Laptop", not "This phone".
  assert.deepEqual(model.receipt(answered("Laptop", "o1")), {
    lead: "You chose",
    label: "Astro",
  });
  assert.deepEqual(
    model.receipt(answered("Laptop", "your answers", { dialog: "d2" })),
    { lead: "You chose", label: "Hugo, Search, Dark mode" },
  );
  assert.deepEqual(
    model.receipt(
      answered("Laptop", "my words", { dialog: "d3", typed: true }),
    ),
    { lead: "You typed an answer" },
  );
  model.dispose();
});
test("the receipt names another device once, and never calls a structured answer by the hub's label", () => {
  const model = new HubStore();
  model["pending"] = [
    askSend(
      "d1",
      { option: "o1" },
      {
        chose: ["Yes"],
        result: { t: "send.state", state: "done", outcome: "refused" },
      },
    ),
  ];
  // This device's own send was refused: the other device's answer stands.
  assert.deepEqual(model.receipt(answered("Work laptop", "Yes")), {
    lead: "Work laptop chose",
    label: "Yes",
  });
  assert.deepEqual(
    model.receipt(answered("Work laptop", "your answers", { dialog: "d9" })),
    {
      lead: "Work laptop answered",
    },
  );
  assert.deepEqual(
    model.receipt(
      answered("Work laptop", "words", { dialog: "d9", typed: true }),
    ),
    {
      lead: "Work laptop typed an answer",
    },
  );
  assert.deepEqual(
    model.receipt(
      answered("Work laptop", "", { dialog: "d9", elsewhere: true }),
    ),
    {
      lead: "Answered at the terminal",
    },
  );
  model.dispose();
});

const sending = { t: "send.state", state: "sending" };
const accepted = { t: "send.state", state: "accepted" };
const done = (outcome: string) => ({ t: "send.state", state: "done", outcome });
test("only an answer the hub took counts as ours", () => {
  const model = new HubStore();
  const yes = { option: "o1" };
  // Cancelled, expired, never sent, only accepted (a refusal can still follow) or without any
  // word from the hub: none of these answered.
  for (const extra of [
    { dismissed: true, chose: ["Astro"] },
    { chose: ["Astro"], result: done("expired") },
    { chose: ["Astro"], result: done("cancelled") },
    { chose: ["Astro"], result: done("refused") },
    { chose: ["Astro"], state: "held" },
    { chose: ["Astro"], state: "sending", result: accepted },
    { chose: ["Astro"], state: "sending" },
  ]) {
    model["pending"] = [askSend("d1", yes, extra)];
    assert.deepEqual(model.receipt(answered("Work laptop", "Astro")), {
      lead: "Work laptop chose",
      label: "Astro",
    });
  }
  model.dispose();
});
test("a delayed refusal never makes another device's answer ours", () => {
  const model = new HubStore();
  // Our request is only accepted while the other device's answer is already on the dialog: the
  // same label, the structured marker and the typed flag all read as that device's.
  const cases = [
    [{ option: "o1" }, { chose: ["Yes"] }, answered("Work laptop", "Yes")],
    [
      { answers: [{ q: 0, picks: [1] }] },
      { chose: ["Hugo"] },
      answered("Work laptop", "your answers"),
    ],
    [
      { option: "o2", text: "same words" },
      {},
      answered("Work laptop", "", { typed: true }),
    ],
    [
      { answers: [{ q: 0, picks: [], text: "same words" }] },
      {},
      answered("Work laptop", "your answers"),
    ],
  ] as const;
  for (const [payload, extra, hub] of cases) {
    model["pending"] = [
      askSend("d1", payload, { ...extra, state: "sending", result: accepted }),
    ];
    const before = model.receipt(hub);
    assert.match(before.lead, /^Work laptop /, JSON.stringify(payload));
    // Once the hub says it is sending ours, the answer is ours.
    model["pending"] = [
      askSend("d1", payload, { ...extra, state: "sending", result: sending }),
    ];
    assert.match(model.receipt(hub).lead, /^You /, JSON.stringify(payload));
  }
  model.dispose();
});
test("a finished attempt is preferred to one still sending", () => {
  const model = new HubStore();
  // Different choices and request IDs for the same dialog: Hugo was delivered, Astro is sending.
  model["pending"] = [
    askSend(
      "d1",
      { option: "o2" },
      { rid: "rid-hugo", chose: ["Hugo"], result: done("delivered") },
    ),
    askSend(
      "d1",
      { option: "o1" },
      { rid: "rid-astro", chose: ["Astro"], state: "sending", result: sending },
    ),
  ];
  assert.deepEqual(model.receipt(answered("Phone", "Hugo")), {
    lead: "You chose",
    label: "Hugo",
  });
  // A cancelled earlier attempt never competes.
  model["pending"] = [
    askSend("d1", { option: "o1" }, { dismissed: true, chose: ["Astro"] }),
    askSend(
      "d1",
      { option: "o2" },
      { rid: "rid-hugo", chose: ["Hugo"], result: done("delivered") },
    ),
  ];
  assert.deepEqual(model.receipt(answered("Phone", "Hugo")), {
    lead: "You chose",
    label: "Hugo",
  });
  model.dispose();
});

/** A store with one conversation open, its agent in a turn, and what it keeps of its page. */
function writing() {
  const model = new HubStore();
  const stored: string[] = [];
  model.storage.set = async (key, value) => {
    if (key.startsWith("page:")) stored.push((value as Page).cursor);
    return true;
  };
  model.route = "/a/local/builder";
  const to = { m: "local", key: "claude/builder" };
  const agent = {
    m: "local",
    term: "builder",
    name: "builder",
    status: "working",
    conv: { key: to.key, liveness: "live" },
  } as Agent;
  model.agents = [agent];
  const receive = (message: object) =>
    model["receive"](message as Parameters<(typeof model)["receive"]>[0]);
  receive({
    t: "conv.page",
    ...to,
    stream: { key: to.key, gen: "g", pv: "p" },
    liveness: { state: "live" },
    events: [{ id: "10:0", kind: "text", text: "Start" }],
    start: "k:g:10",
    cursor: "page",
    fromStart: true,
    more: false,
  });
  const write = (cursor: string, id = "20:0") =>
    receive({
      t: "conv.events",
      ...to,
      events: [{ id, kind: "text", text: cursor }],
      cursor,
    });
  return { model, stored, write, receive, agent };
}

test("a page that grows is stored at most every 2 s, and at once when it matters", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: 10_000 });
  const { model, stored, write, receive, agent } = writing();
  t.after(() => model.dispose());
  const since = () => stored.splice(0);
  assert.deepEqual(since(), ["page"]);
  write("a");
  assert.deepEqual(since(), ["a"]);
  write("b");
  t.mock.timers.tick(1999);
  write("c");
  assert.deepEqual(since(), []);
  t.mock.timers.tick(1);
  assert.deepEqual(since(), ["c"]);

  write("turn");
  receive({
    t: "agents.delta",
    epoch: "e",
    v: 2,
    upsert: [{ ...agent, status: "idle" }],
  });
  assert.deepEqual(since(), ["turn"]);
  model.agents = [agent];

  // A new line alone comes without the agent.
  const line2 = { text: "Edit docs/start.md", src: "step" as const };
  receive({
    t: "agents.delta",
    epoch: "e",
    v: 3,
    upsert: [],
    remove: [],
    lines: [{ m: agent.m, term: agent.term, line2 }],
  });
  assert.deepEqual(model.agents, [{ ...agent, line2 }]);
  since();

  write("left");
  model.route = "/";
  model.openRoute();
  assert.deepEqual(since(), ["left"]);

  write("hidden");
  const global = globalThis as { document?: object };
  global.document = { visibilityState: "hidden" };
  try {
    model["visibility"]();
    assert.deepEqual(since(), ["hidden"]);
    write("while hidden");
    assert.deepEqual(since(), ["while hidden"]);
  } finally {
    delete global.document;
  }

  write("closing");
  model.dispose();
  assert.deepEqual(since(), ["closing"]);
  // Nothing is left to store: an erased device stays erased.
  write("x");
  model.clearLocal();
  since();
  t.mock.timers.tick(5000);
  assert.deepEqual(since(), []);
});

test("text that arrives for an earlier entry still lands in its place", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: 10_000 });
  const { model, write } = writing();
  t.after(() => model.dispose());
  write("last", "30:0");
  write("between", "20:0");
  write("last, longer", "30:0");
  assert.deepEqual(
    model.pages
      .get("local/claude/builder")!
      .events.map((e) => [e.id, "text" in e ? e.text : ""]),
    [
      ["10:0", "Start"],
      ["20:0", "between"],
      ["30:0", "last, longer"],
    ],
  );
});

test("the host has a button only where starting itself doesn't mend it", () => {
  const host = (more: object) =>
    ({
      box: "host",
      label: "Host",
      kind: "host",
      harnesses: [],
      phase: "running",
      ...more,
    }) as Box;
  const offer = (more: object) => boxOffer(host(more))?.button ?? "";
  for (const more of [
    {},
    { phase: "starting" },
    { phase: "stopped" },
    { phase: "stopped", reason: "start_failed" },
    { phase: "stopped", reason: "check_failed" },
    { router: "recovering" },
  ])
    assert.equal(offer(more), "", JSON.stringify(more));
  for (const more of [
    { router: "restart" },
    { router: "recovering", reason: "stalled" },
    { router: "recovering", reason: "recovery_failed" },
    { phase: "stopped", reason: "unit_active" },
    { reason: "closed" },
    { phase: "stopping", reason: "stop_unconfirmed" },
  ])
    assert.equal(offer(more), "Stop…", JSON.stringify(more));
  for (const more of [
    { phase: "starting", reason: "start_unconfirmed" },
    { reason: "check_failed" },
  ])
    assert.equal(offer(more), "Check again", JSON.stringify(more));

  const agents = (["working", "idle"] as const).map(
    (status) => ({ ...fixtures.agents.agents[0]!, status }) as Agent,
  );
  assert.equal(
    stopWarning(host({}), agents),
    "Ends 2 agents, 1 in the middle of work. Files stay.",
  );
  assert.equal(
    stopWarning(host({}), agents.slice(1)),
    "Ends 1 agent. Files stay.",
  );
  assert.equal(
    stopWarning(host({ router: "restart" }), agents),
    "Ends every host agent. Unfinished work may be lost; files stay.",
  );
});

test("a box offers what its state allows, and nothing while boxes are off", () => {
  const offer = (more: object, off = false) => {
    const found = boxOffer(
      { box: "b", label: "b", harnesses: [], phase: "running", ...more } as Box,
      off,
    );
    return found ? `${found.press} ${found.button}`.trim() : "";
  };
  // app-boxes-buttons-ux.md §1, row by row.
  for (const more of [{}, { phase: "starting" }, { router: "recovering" }])
    assert.equal(offer(more), "stop");
  for (const reason of [undefined, "start_failed", "exited", "pending_install"])
    assert.equal(offer({ phase: "stopped", reason }), "start Start");
  for (const more of [
    { router: "restart" },
    { phase: "starting", reason: "incompatible" },
    { router: "recovering", reason: "stalled" },
    { router: "recovering", reason: "recovery_failed" },
    { reason: "settings_changed" },
    { phase: "stopped", reason: "unit_active" },
    { reason: "closed" },
    { phase: "stopping", reason: "stop_unconfirmed" },
  ])
    assert.equal(offer(more), "stop Stop…", JSON.stringify(more));
  for (const more of [
    { phase: "starting", reason: "start_unconfirmed" },
    { reason: "check_failed" },
    { phase: "starting", reason: "check_failed" },
  ])
    assert.equal(offer(more), "stop Check again", JSON.stringify(more));
  for (const more of [
    { phase: "creating" },
    { phase: "creating", reason: "incomplete" },
    { phase: "stopping" },
    { phase: "deleting" },
    { phase: "new-phase", reason: "stalled" },
  ])
    assert.equal(offer(more), "", JSON.stringify(more));
  assert.equal(offer({}, true), "");
});

test("a setup failure says the hub's words, or that its log does", async () => {
  const box: Box = { box: "b", label: "b", harnesses: [], phase: "stopped" };
  for (const [msg, said] of [
    ["box_failed", "Couldn't start. The hub's log says why."],
    ["the hub is shutting down", "Couldn't start: the hub is shutting down"],
  ]) {
    const asks = new BoxAsks();
    const hub = {
      online: true,
      boxes: [box],
      id: () => "1",
      askRequest: async () => ({
        t: "err",
        re: "1",
        code: "box_failed",
        msg,
        detail: { box: "b", reason: "setup" },
      }),
    };
    await asks.send(hub as never, box, "start");
    assert.equal(asks.failure(box), said);
  }
});

// The real hub sends a Stop's ok before it lists the box as stopping.
test("a press shows until the box is listed differently, past an ok", async () => {
  const box: Box = {
    box: "b",
    label: "b",
    harnesses: [],
    phase: "running",
  };
  const asks = new BoxAsks();
  const hub = {
    online: true,
    boxes: [box],
    id: () => "1",
    askRequest: async () => ({ t: "ok", re: "1" }),
  };
  mock.timers.enable({ apis: ["setTimeout"] });
  try {
    const sent = asks.send(hub as never, box, "stop");
    await setImmediate();
    assert.equal(asks.pending(box), "stop");
    assert.equal(asks.pending({ ...box, phase: "stopping" }), undefined);
    // A box that is never listed differently gets its button back.
    mock.timers.tick(5000);
    await sent;
    assert.equal(asks.pending(box), undefined);
  } finally {
    mock.timers.reset();
  }
});

test("a file still loading when the connection goes away gets no reply", async (t) => {
  const hub = new MockHub(fixtures);
  const model = new HubStore();
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  model.send = () => {};
  const file = model.askRequest({
    t: "file.open",
    id: model.id(),
    m: "box:host",
    path: "/file",
    fetch: true,
  });
  hub.online(false);
  await settle();
  assert.equal(
    await Promise.race([file, Promise.resolve("pending")]),
    undefined,
  );
});

test("a request that can't be sent counts as unanswered", async (t) => {
  const hub = new MockHub(fixtures);
  const model = new HubStore();
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  model.send = () => {
    throw new Error("the socket is closing");
  };
  assert.equal(
    await model.askRequest({ t: "box.stop", id: "x", box: "b" }),
    undefined,
  );
});

/** A hub whose replies wait to be given, by the order of the requests. */
function restarting() {
  const box: Box = { box: "b", label: "b", harnesses: [], phase: "running" };
  const sent: string[] = [];
  const replies: ((reply?: object) => void)[] = [];
  const hub = {
    online: true,
    boxes: [box],
    id: () => "1",
    catchUps: { cancelBox() {} },
    askRequest: (message: { t: string }) =>
      new Promise((reply) => {
        sent.push(message.t);
        replies.push(reply);
      }),
  };
  const answer = async (reply?: object) => {
    replies.shift()!(reply);
    await setImmediate();
  };
  return { asks: new BoxAsks(), hub, box, sent, answer };
}
const ok = { t: "ok", re: "1" };

test("a restart is a Stop and, once the hub has confirmed it, one Start", async () => {
  const { asks, hub, box, sent, answer } = restarting();
  mock.timers.enable({ apis: ["setTimeout"] });
  try {
    const done = asks.restart(hub as never, box);
    await setImmediate();
    assert.deepEqual(sent, ["box.stop"]);
    // The reply comes before the list: the box shows as starting from here on.
    await answer(ok);
    assert.deepEqual(sent, ["box.stop", "box.start"]);
    assert.equal(asks.pending(box), "start");
    hub.boxes = [{ ...box }];
    await answer(ok);
    await done;
    assert.deepEqual(sent, ["box.stop", "box.start"]);
  } finally {
    mock.timers.reset();
  }
});

test("no Start follows a Stop that was refused or has no answer", async () => {
  for (const reply of [
    { t: "err", code: "box_failed", detail: { reason: "unit_active" } },
    { t: "err", code: "outcome_unknown" },
    undefined,
  ]) {
    const { asks, hub, box, sent, answer } = restarting();
    const done = asks.restart(hub as never, box);
    await answer(reply);
    await done;
    assert.deepEqual(sent, ["box.stop"], JSON.stringify(reply));
    assert.equal(asks.pending(box), undefined);
  }
});

test("a restart starts nothing once something else is asked of the box", async () => {
  for (const press of ["stop", "start", "delete"] as const) {
    const { asks, hub, box, sent, answer } = restarting();
    mock.timers.enable({ apis: ["setTimeout"] });
    try {
      void asks.restart(hub as never, box);
      // The list has the box stopping, so its buttons take a press again.
      const stopping: Box = { ...box, phase: "stopping" };
      hub.boxes = [stopping];
      if (press === "delete") void asks.remove(hub as never, stopping);
      else void asks.send(hub as never, stopping, press);
      await setImmediate();
      await answer(ok);
      mock.timers.tick(5000);
      await setImmediate();
      assert.deepEqual(sent, ["box.stop", `box.${press}`], press);
    } finally {
      mock.timers.reset();
    }
  }
});

test("a restart starts no box that is gone or being deleted", async () => {
  for (const then of [[], ["deleting"]]) {
    const { asks, hub, box, sent, answer } = restarting();
    mock.timers.enable({ apis: ["setTimeout"] });
    try {
      const done = asks.restart(hub as never, box);
      hub.boxes = then.map((phase): Box => ({
        ...box,
        phase: phase as Box["phase"],
      }));
      await answer(ok);
      mock.timers.tick(5000);
      await done;
      assert.deepEqual(sent, ["box.stop"]);
    } finally {
      mock.timers.reset();
    }
  }
});

test("only a Stop of a closed box says its processes stopped", async () => {
  const running: Box = {
    box: "b",
    label: "b",
    harnesses: [],
    phase: "running",
  };
  const closed: Box = { ...running, reason: "closed" };
  const asks = new BoxAsks();
  const stop = async (pressed: Box, then: Box) => {
    const hub = {
      online: true,
      boxes: [pressed],
      id: () => "1",
      // The list changes before the reply, so nothing is waited for.
      askRequest: async () => {
        hub.boxes = [then];
        return { t: "ok", re: "1" };
      },
    };
    await asks.send(hub as never, pressed, "stop");
  };
  await stop(running, { ...running, phase: "stopped" });
  assert.equal(asks.stopped(closed), false);
  await stop(closed, { ...closed });
  assert.equal(asks.stopped(closed), true);
  asks.listed([running]);
  assert.equal(asks.stopped(closed), false);
});

test("a Stop says what would end, of the agents that still run", () => {
  const box: Box = { box: "b", label: "b", harnesses: [], phase: "running" };
  const agent = (status: Agent["status"], state = "live") =>
    ({ status, driver: { state, run: "j" } }) as Agent;
  const ended = agent("done", "stopped");
  for (const [agents, says] of [
    [[ended], "No agents running. Files stay."],
    [[agent("idle"), ended], "1 agent running. Files stay."],
    [
      [agent("working"), agent("blocked"), agent("idle")],
      "3 agents running, 2 with unfinished work. It may be lost; files stay.",
    ],
    [
      [agent("working"), agent("unknown")],
      "2 agents with unfinished work. It may be lost; files stay.",
    ],
  ] as const)
    assert.equal(stopWarning(box, [...agents]), says);
});

/** A model on the list, with what it sends and a store that outlives it. */
async function creator(
  t: { after: (fn: () => void) => void },
  hub: MockHub,
  storage = new Map<string, unknown>(),
  /** Done while the app loads: before it has asked for what's saved, and as that's read. */
  meanwhile?: (model: HubStore) => void,
) {
  const model = new HubStore();
  model.route = "/";
  // Assigned whole: a stub for `set` need not say what the store's own returns.
  Object.assign(model.storage, {
    set: async (key: string, data: unknown) => {
      storage.set(key, structuredClone(data));
      return true;
    },
    update: async <T>(key: string, change: (stored: T | undefined) => T) => {
      storage.set(
        key,
        structuredClone(change(structuredClone(storage.get(key)) as T)),
      );
      return true;
    },
    rewrite: async (
      keys: string[],
      change: (stored: Record<string, unknown>) => Record<string, unknown>,
    ) => {
      const stored = Object.fromEntries(
        keys.map((key) => [key, structuredClone(storage.get(key))]),
      );
      for (const [key, value] of Object.entries(change(stored)))
        storage.set(key, structuredClone(value));
      return true;
    },
  });
  model.storage.get = async <T>(key: string) => {
    const value = storage.get(key) as T;
    if (key === "newForm") queueMicrotask(() => meanwhile?.(model));
    return value;
  };
  const sent: { t: string; key?: string }[] = [];
  const transport = hub.transport();
  const send = transport.send.bind(transport);
  transport.send = (m) => {
    sent.push(m);
    send(m);
  };
  t.after(() => model.dispose());
  meanwhile?.(model);
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  const boxSent = () => sent.filter((m) => m.t.startsWith("box."));
  return { model, storage, boxSent, sent };
}

test("a Create is saved until its answer, and a later run sends it with the same key", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = new MockHub(fixtures);
  const first = await creator(t, hub);
  hub.holdBoxRequests(true);
  first.model.boxCreate.type(" api ");
  const pressed = first.model.boxCreate.press(first.model);
  await settle();
  // No reply comes, and the wait for one is over.
  t.mock.timers.tick(35_000);
  await pressed;
  await first.model.boxCreate.press(first.model);
  const [asked] = first.boxSent();
  assert.equal(first.boxSent().length, 1);
  assert.deepEqual(first.storage.get("boxCreate"), {
    key: asked!.key,
    label: "api",
    harnesses: ["claude"],
  });
  first.model.dispose();

  const second = await creator(t, hub, first.storage);
  assert.deepEqual(
    second.boxSent().map((m) => [m.t, m.key]),
    [["box.create", asked!.key]],
  );
  hub.holdBoxRequests(false);
  await settle();
  assert.equal(hub.boxes.boxes.length, 1);
  assert.equal(second.storage.get("boxCreate"), undefined);
  // Nobody pressed Create in this run: the box is not started for them.
  assert.equal(second.boxSent().length, 1);
});

test("a new box takes only the selected harnesses that can start agents in boxes", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.harnesses = [
    { kind: "one", name: "One", agents: false, places: ["box"] },
    { kind: "two", name: "Two", agents: false },
    { kind: "three", name: "Three", agents: true, places: ["host", "box"] },
    { kind: "four", name: "Four", agents: false, places: ["host"] },
    { kind: "five", name: "Five", agents: true }, // A hub from before places.
  ];
  const { model, boxSent } = await creator(t, hub);
  const form = model.boxCreate;
  assert.deepEqual(form.picked(model), ["one", "three", "five"]);
  form.type("api");
  form.pick(model, "one", false);
  form.pick(model, "three", false);
  form.pick(model, "five", false);
  await form.press(model);
  assert.deepEqual(boxSent(), []);
  form.pick(model, "three", true);
  await form.press(model);
  await settle();
  assert.deepEqual(hub.boxes.boxes[0]!.harnesses, ["three"]);
});

test("a failed Create keeps its name and a new press uses only current offers", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.harnesses![1] = {
    kind: "codex",
    name: "Codex",
    agents: false,
    places: ["host"],
  };
  const saved = { key: "k1", label: "api", harnesses: ["codex"] };
  const { model, boxSent } = await creator(
    t,
    hub,
    new Map([["boxCreate", saved]]),
  );
  await settle();
  assert.equal(model.boxCreate.waiting, undefined);
  assert.match(model.boxCreate.failure, /^Couldn't start/);
  assert.equal(model.boxCreate.label, "api");
  assert.deepEqual(model.boxCreate.picked(model), ["claude"]);
  await model.boxCreate.press(model);
  await settle();
  assert.deepEqual(hub.boxes.boxes[0]!.harnesses, ["claude"]);
  assert.notEqual(boxSent()[1]!.key, saved.key);
});

test("a phone paired again doesn't send the Create its old device saved", async (t) => {
  const hub = new MockHub(fixtures);
  const saved = { key: "k1", label: "api", harnesses: ["claude"] };
  const { model, boxSent, storage } = await creator(
    t,
    hub,
    new Map<string, unknown>([
      ["device", "dev_before"],
      ["boxCreate", saved],
    ]),
  );
  await settle();
  assert.deepEqual(boxSent(), []);
  assert.equal(hub.boxes.boxes.length, 0);
  assert.equal(model.boxCreate.waiting, undefined);
  assert.equal(storage.get("boxCreate"), undefined);
});

test("a box is started once after its Create, and a hub that starts no agents ticks nothing", async (t) => {
  const hub = new MockHub(fixtures);
  const { model, boxSent } = await creator(t, hub);
  model.boxCreate.type("api");
  await model.boxCreate.press(model);
  await settle();
  assert.deepEqual(
    boxSent().map((m) => m.t),
    ["box.create", "box.start"],
  );
  assert.equal(hub.boxes.boxes[0]!.phase, "running");

  const none = new MockHub(fixtures);
  none.boxes.harnesses = none.boxes.harnesses!.map(({ kind, name }) => ({
    kind,
    name,
    agents: false,
  }));
  const other = await creator(t, none);
  assert.deepEqual(other.model.boxCreate.picked(other.model), []);
  other.model.boxCreate.type("api");
  await other.model.boxCreate.press(other.model);
  assert.deepEqual(other.boxSent(), []);
});

/** A model on the New agent screen of a hub with a host, one place ticked. */
// No browser here: the screen turns into the conversation through the history.
function browser(t: { after: (fn: () => void) => void }) {
  Object.assign(globalThis, {
    history: { pushState() {}, replaceState() {} },
  });
  t.after(() => Reflect.deleteProperty(globalThis, "history"));
}
async function starter(
  t: { after: (fn: () => void) => void },
  hub: MockHub,
  storage?: Map<string, unknown>,
) {
  browser(t);
  const made = await creator(t, hub, storage);
  const sent = () => made.sent.filter((m) => m.t === "agent.start");
  const start = (text: string) => {
    made.model.agentStart.choose(made.model, {
      place: { box: "host", folder: "d/noclip" },
    });
    made.model.navigate("/new");
    made.model.setDraft(text);
    return made.model.agentStart.press(made.model, made.model.draft);
  };
  return { ...made, sent, start };
}

test("a start is saved before it's sent, and becomes the agent's conversation", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model, storage, sent, start } = await starter(t, hub);
  const pressed = start("  Fix the login redirect\nIt drops the query. ");
  // A second press while the first is out asks nothing.
  await model.agentStart.press(model, "again");
  await pressed;
  await settle();
  assert.equal(sent().length, 1);
  const asked = sent()[0] as {
    name?: string;
    folder?: string;
    model?: string;
    message?: { text: string };
  };
  assert.deepEqual(
    [asked.name, asked.folder, asked.model, asked.message?.text],
    [
      "Fix the login redirect",
      "d/noclip",
      undefined,
      "Fix the login redirect\nIt drops the query.",
    ],
  );
  assert.match(model.route, /^\/a\/box:host\/a-mock/);
  assert.deepEqual(storage.get("newStarts"), []);
  assert.equal(model.agentStart.words, "");
});

test("a start's first message is kept until it's started on, and a refusal of it stays", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const first = await starter(t, hub);
  hub.boxes.failNext("start_failed");
  await first.start("go");
  await settle();
  const shown = (model: HubStore) =>
    model.boxSends.of(model.agent).map((m) => {
      const s = m.state as unknown as Record<string, string> | undefined;
      return [m.text, s?.state, s?.outcome, s?.reason];
    });
  const refused = [["go", "done", "refused", "not_written"]];
  assert.deepEqual(shown(first.model), refused);
  const route = first.model.route;
  first.model.dispose();
  const second = await starter(t, hub, first.storage);
  second.model.navigate(route);
  await settle();
  assert.deepEqual(shown(second.model), refused);
  // It's asked about and never posted: the start saved it.
  assert.deepEqual(
    [...first.boxSent(), ...second.boxSent()].filter((m) => m.t === "box.send"),
    [],
  );
});

test("an agent started without a name is called by its folder", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model } = await creator(t, hub);
  const request = { t: "agent.start", box: "host", harness: "claude" } as const;
  await model.askRequest({
    ...request,
    id: "s1",
    key: "k1",
    folder: "d/noclip",
  });
  await model.askRequest({ ...request, id: "s2", key: "k2" });
  await settle();
  assert.deepEqual(
    model.agents.filter((a) => a.box).map((a) => a.name),
    ["noclip", "Claude Code"],
  );
});

test("a start without an answer keeps its key and rid, and a later run sends the same", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const first = await starter(t, hub);
  hub.boxes.failNext("start_unknown");
  await first.start("go");
  await settle();
  assert.ok(first.model.agentStart.waiting);
  assert.equal(first.model.agentStart.text, "go");
  const [asked] = first.sent();
  first.model.dispose();
  const second = await starter(t, hub, first.storage);
  await settle();
  const again = second.sent()[0] as unknown as Record<string, unknown>;
  const before = asked as unknown as Record<string, unknown>;
  assert.deepEqual([again.key, again.message], [before.key, before.message]);
  assert.equal(second.model.agentStart.waiting, false);
  assert.equal(
    hub.inspect().agents.filter((a) => a.m === "box:host").length,
    1,
  );
});

/** A start pressed `ago` milliseconds back that has had no answer, with its text as the draft. */
const unanswered = (ago: number) =>
  new Map<string, unknown>([
    [
      "agentStart",
      {
        key: "k1",
        box: "host",
        harness: "claude",
        message: { rid: "b" + "0".repeat(64), text: "go" },
        pressed: Date.now() - ago,
      },
    ],
    ["drafts", { "/new": "go" }],
  ]);

test("after two minutes a start is asked again only by the user, or given up", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const first = await starter(t, hub, unanswered(121_000));
  await settle();
  assert.deepEqual(first.sent(), []);
  assert.ok(first.model.agentStart.stalled(first.model));
  first.model.agentStart.giveUp(first.model);
  assert.equal(first.model.agentStart.waiting, false);
  assert.deepEqual(first.storage.get("newStarts"), []);
  assert.equal(first.model.agentStart.words, "go");

  const second = await starter(t, hub, unanswered(121_000));
  await second.model.agentStart.retry(second.model);
  await settle();
  const [asked] = second.sent() as unknown as Record<string, unknown>[];
  assert.equal(asked!.key, "k1");
  // What the app keeps for itself stays with it.
  assert.equal("pressed" in asked!, false);
  assert.equal(second.model.agentStart.waiting, false);
});

test("once found too old, a start stays so however the clock is set", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const first = await starter(t, hub, unanswered(121_000));
  await settle();
  const [saved] = first.storage.get("newStarts") as { over?: boolean }[];
  assert.equal(saved!.over, true);
  first.model.dispose();
  // The clock went back an hour.
  t.mock.method(Date, "now", () => 0);
  const second = await starter(t, hub, first.storage);
  await settle();
  assert.deepEqual(second.sent(), []);
  assert.ok(second.model.agentStart.stalled(second.model));
});

test("a clock set back before the two minutes were over ends them too", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model, sent } = await starter(t, hub, unanswered(-3_600_000));
  await settle();
  assert.deepEqual(sent(), []);
  assert.ok(model.agentStart.stalled(model));
});

test("a box agent's word comes from its driver where that says more than its status", () => {
  const shown = (
    state: string,
    more: Record<string, unknown> = {},
    agent: Partial<Agent> = {},
  ) => driverShown({ driver: { state, run: "j", ...more }, ...agent } as Agent);
  assert.deepEqual(shown("starting"), { word: "Starting…" });
  assert.deepEqual(shown("initializing"), { word: "Starting…" });
  assert.deepEqual(shown("failed", { reason: "start_failed" }), {
    word: "Couldn't start",
    mark: "error",
    line: "The agent didn't start.",
  });
  assert.deepEqual(
    shown("failed", {
      reason: "init_failed",
      error: "\nError: no key\n  at x",
    }),
    { word: "Couldn't start", mark: "error", line: "Error: no key" },
  );
  // Where the hub knows the reason, its sentence stands there.
  assert.deepEqual(
    shown("failed", {
      reason: "init_failed",
      error: "Still open elsewhere.",
      original: "active writer",
    }),
    { word: "Couldn't start", mark: "error", line: "Still open elsewhere." },
  );
  assert.deepEqual(shown("stopping"), { word: "Stopping…" });
  assert.deepEqual(shown("stopped", { resume: true }), {
    word: "Stopped",
    mark: "ended",
  });
  // A turn that was cut off is still said.
  assert.equal(shown("stopped", {}, { outcome: "unknown" }), undefined);
  assert.equal(
    shown("unconfirmed", { reason: "exit_unknown" })!.word,
    "Unknown",
  );
  assert.match(
    shown("unconfirmed", { reason: "exit_unknown" })!.line!,
    /^Can't learn whether the agent exited/,
  );
  assert.equal(shown("live", { reason: "stalled" })!.word, "Lost track");
  assert.equal(
    shown("live", { reason: "stalled" })!.line,
    "Stop it, then Resume",
  );
  assert.equal(
    shown("initializing", { reason: "output_unusable" })!.line,
    "Stop it, then try again",
  );
  assert.equal(shown("live"), undefined);
});

test("with boxes off a start says it has no answer, rather than that it's starting", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  hub.boxes.off = "Boxes are off.";
  const { model, sent } = await starter(t, hub, unanswered(0));
  await settle();
  assert.deepEqual(sent(), []);
  assert.ok(model.agentStart.stalled(model));
});

test("a refused folder the hub says no more about is still named", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model } = await creator(t, hub);
  const words = (
    box: string,
    folder: string,
    detail?: Record<string, string>,
  ) =>
    plainFolder(model, {
      t: "err",
      code: "bad_request",
      msg: "bad_request",
      asked: { box, folder },
      ...(detail ? { detail } : {}),
    });
  assert.equal(
    words("host", "d/x", { reason: "folder" }),
    "Can't start in this folder: ~/d/x",
  );
  assert.match(
    words("host", "d/../x"),
    /^Can't use this path: ~\/d\/\.\.\/x\./,
  );
  assert.match(words("host", "a//b"), /^Can't use this path/);
  // A mark that would turn the name around is written out.
  assert.equal(
    words("host", "d/a\u202eb", { reason: "folder" }),
    "Can't start in this folder: ~/d/a\\u202eb",
  );
  // Not the folder's doing.
  assert.equal(words("host", "d/x"), "");
});

test("a phone paired again doesn't send the start its old device saved", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const saved = {
    key: "k1",
    box: "host",
    harness: "claude",
    name: "go",
    message: { rid: "b" + "0".repeat(64), text: "go" },
    pressed: Date.now(),
  };
  const { model, sent, storage } = await starter(
    t,
    hub,
    new Map<string, unknown>([
      ["device", "dev_before"],
      ["agentStart", saved],
      ["drafts", { "/new": "go" }],
    ]),
  );
  await settle();
  assert.deepEqual(sent(), []);
  assert.ok(model.agentStart.unsure && !model.agentStart.waiting);
  assert.equal(model.agentStart.words, "go");
  assert.deepEqual(storage.get("newStarts"), [{ ...saved, unsure: true }]);
  model.navigate("/new");
  model.setDraft("");
  assert.deepEqual(storage.get("newStarts"), []);
});

/** Keeps the reply to a model's start until it's let through. */
function holdReply(model: HubStore) {
  let release!: () => void;
  const gate = new Promise<void>((done) => (release = done));
  const ask = model.askRequest.bind(model);
  model.askRequest = async (message) => {
    const reply = await ask(message);
    if (message.t === "agent.start") await gate;
    return reply;
  };
  return release;
}
/** Each tab has its own of these; a test swaps them as it goes from one tab to another. */
function tabs(t: { after: (fn: () => void) => void }) {
  const before = Object.getOwnPropertyDescriptor(globalThis, "sessionStorage");
  t.after(() => {
    if (before) Object.defineProperty(globalThis, "sessionStorage", before);
    else Reflect.deleteProperty(globalThis, "sessionStorage");
  });
  const kept = new Map<string, Map<string, string>>();
  return (name: string) => {
    const own = kept.get(name) ?? new Map<string, string>();
    kept.set(name, own);
    Object.defineProperty(globalThis, "sessionStorage", {
      configurable: true,
      value: {
        getItem: (key: string) => own.get(key) ?? null,
        setItem: (key: string, value: string) => own.set(key, value),
      },
    });
  };
}
const keys = (storage: Map<string, unknown>) =>
  ((storage.get("newStarts") ?? []) as { key: string }[]).map((s) => s.key);

test("each tab's start stays saved until its own reply, and a reload takes its own back", async (t) => {
  const tab = tabs(t);
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  tab("a");
  const a = await starter(t, hub);
  tab("b");
  const b = await starter(t, hub, a.storage);
  const letA = holdReply(a.model),
    letB = holdReply(b.model);
  tab("a");
  const first = a.start("For A");
  await settle();
  tab("b");
  const second = b.start("For B");
  await settle();
  const [keyA, keyB] = keys(a.storage);
  assert.ok(keyA && keyB && keyA !== keyB);
  // The newest isn't the reloaded tab's.
  tab("a");
  const again = await creator(t, hub, new Map(a.storage));
  assert.deepEqual(
    again.sent.filter((m) => m.t === "agent.start").map((m) => m.key),
    [keyA],
  );
  letA();
  await first;
  await settle();
  assert.deepEqual(keys(a.storage), [keyB]);
  letB();
  await second;
  await settle();
  assert.deepEqual(keys(a.storage), []);
});

test("a late reply leaves the choice another tab has made since", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const a = await starter(t, hub);
  const b = await starter(t, hub, a.storage);
  const release = holdReply(a.model);
  const pressed = a.start("For A");
  await settle();
  b.model.agentStart.choose(b.model, { harness: "codex" });
  release();
  await pressed;
  await settle();
  const choice = a.storage.get("newForm") as {
    harness?: string;
    last?: unknown;
  };
  assert.equal(choice.harness, "codex");
  assert.ok(choice.last);
});

test("a late reply takes back only its own harness's pick", async (t) => {
  const hub = codexHost();
  const host = hub.boxes.boxes.find((b) => b.box === "host")!;
  const listed = (value: string) => [{ value, name: value }];
  host.modelsOf = { claude: listed("large"), codex: listed("vast") };
  const a = await starter(t, hub);
  const b = await starter(t, hub, a.storage);
  const release = holdReply(a.model);
  a.model.agentStart.use(a.model, { model: "large" });
  const pressed = a.start("For A");
  await settle();
  assert.equal((a.sent()[0] as { model?: string }).model, "large");
  b.model.agentStart.choose(b.model, {
    harness: "codex",
    picks: { claude: { model: "large" } },
  });
  b.model.agentStart.use(b.model, { model: "vast" });
  release();
  await pressed;
  await settle();
  const { picks } = a.storage.get("newForm") as { picks?: object };
  assert.deepEqual(picks, { claude: {}, codex: { model: "vast" } });
});

test("nothing changes what a start is asked with while it's saved or waits", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model, storage, start } = await starter(t, hub);
  let release!: () => void;
  const gate = new Promise<void>((done) => (release = done));
  const update = model.storage.update.bind(model.storage);
  model.storage.update = async (key, change) => {
    if (key === "newStarts") await gate;
    return update(key, change);
  };
  const reply = holdReply(model);
  const pressed = start("go");
  const held = () => {
    model.agentStart.choose(model, { harness: "codex" });
    assert.equal(model.agentStart.choice.harness, "claude");
  };
  assert.ok(model.agentStart.saving);
  held();
  release();
  await settle();
  assert.ok(model.agentStart.waiting);
  held();
  assert.equal(
    (storage.get("newForm") as { harness?: string }).harness,
    "claude",
  );
  reply();
  await pressed;
});

test("a box conversation that can't be opened says why on its page, not in the banner", async (t) => {
  const { model } = await setup(t);
  const to = { m: "box:b-1", key: "claude/s" };
  model.agents = [
    {
      m: to.m,
      term: "a",
      box: { box: "b-1", agent: "a" },
      transcript: true,
      conv: { key: to.key, liveness: "live" },
    } as Agent,
  ];
  model.route = "/a/box:b-1/a";
  model.openRoute();
  const re = model["opened"]!.id;
  const receive = (message: object) =>
    model["receive"](message as Parameters<(typeof model)["receive"]>[0]);
  receive({ t: "err", re, code: "box_unavailable", msg: "box_unavailable" });
  assert.equal(model.refusal, "The box can’t be read right now.");
  assert.equal(model.error, "");
  receive({
    t: "conv.page",
    ...to,
    stream: { key: to.key, gen: "g", pv: "box" },
    liveness: { state: "live" },
    events: [],
    start: "k:g:0",
    cursor: "page",
    fromStart: true,
    more: false,
  });
  assert.equal(model.refusal, undefined);
});

test("a box conversation refused for now is asked for again while it is on screen", async (t) => {
  const { model } = await setup(t);
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const sent: string[] = [];
  const send = model["send"].bind(model);
  model["send"] = (message) => {
    if (message.t === "conv.open") sent.push(message.id);
    else send(message);
  };
  const receive = (message: object) =>
    model["receive"](message as Parameters<(typeof model)["receive"]>[0]);
  model.agents = [
    {
      m: "box:b-1",
      term: "a",
      box: { box: "b-1", agent: "a" },
      transcript: true,
      conv: { key: "claude/s", liveness: "live" },
    } as Agent,
  ];
  model.route = "/a/box:b-1/a";
  model.openRoute();
  const refuse = (code: string) =>
    receive({ t: "err", re: sent.at(-1), code, msg: code });
  refuse("queue_full");
  t.mock.timers.tick(999);
  assert.equal(sent.length, 1);
  t.mock.timers.tick(1);
  assert.equal(sent.length, 2);
  refuse("not_found"); // the pause doubles
  t.mock.timers.tick(1999);
  assert.equal(sent.length, 2);
  t.mock.timers.tick(1);
  assert.equal(sent.length, 3);
  for (const final of ["box_unavailable", "box_failed", "not_supported"]) {
    refuse(final);
    t.mock.timers.tick(60_000);
    assert.equal(sent.length, 3, final);
  }
  refuse("queue_full");
  model.route = "/";
  model.openRoute();
  t.mock.timers.tick(60_000);
  assert.equal(sent.length, 3, "after leaving");
});

test("a refused open of a host agent's conversation names the host, not a box", async (t) => {
  const { model } = await setup(t);
  const receive = (message: object) =>
    model["receive"](message as Parameters<(typeof model)["receive"]>[0]);
  model.agents = [
    {
      m: "box:host",
      term: "a",
      box: { box: "host", agent: "a" },
      transcript: true,
      conv: { key: "claude/s", liveness: "live" },
      sessionId: "s",
    } as Agent,
  ];
  model.route = "/a/box:host/a";
  model.openRoute();
  const re = model["opened"]!.id;
  for (const [code, says] of [
    ["box_unavailable", "Host can’t be read right now."],
    ["box_failed", "The conversation couldn’t be read from Host."],
    ["queue_full", "Too many conversations are being read. Trying again."],
    ["not_found", "This part of the conversation could not be found."],
  ]) {
    receive({ t: "err", re, code, msg: code });
    assert.equal(model.refusal, says);
  }
  // With no session there's no conversation to read yet: nothing failed.
  model.agents = model.agents.map((a) => {
    const unsaid = { ...a };
    delete unsaid.sessionId;
    return unsaid;
  });
  receive({ t: "err", re, code: "box_failed", msg: "box_failed" });
  assert.equal(model.refusal, "Nothing written yet.");
  receive({ t: "err", re, code: "box_unavailable", msg: "box_unavailable" });
  assert.equal(model.refusal, "Host can’t be read right now.");
});

test("emptied background work is held a second, and takes only itself away", async (t) => {
  const { model } = await setup(t);
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const idle: Agent = {
    ...fixtures.agents.agents[0]!,
    m: "box:host",
    term: "a",
    box: { box: "host", agent: "a" },
    status: "idle",
  };
  const receive = (message: object) =>
    model["receive"](message as Parameters<(typeof model)["receive"]>[0]);
  const delta = (a: Agent) =>
    receive({ t: "agents.delta", epoch: "e", base: 1, v: 2, upsert: [a] });
  model.agents = [{ ...idle, background: { agents: 2 } }];
  delta(idle);
  assert.deepEqual(model.agents[0]!.background, { agents: 2 });
  // A change that comes by no upsert of the agent.
  model.agents = [
    { ...model.agents[0]!, line2: { text: "since", src: "chat" } },
  ];
  t.mock.timers.tick(1_000);
  assert.equal(model.agents[0]!.background, undefined);
  assert.equal(model.agents[0]!.line2?.text, "since");
});

test("a row says a question first, then background work, then what the agent does", () => {
  const doing: Agent = {
    m: "box:host",
    term: "a",
    box: { box: "host", agent: "a" },
    kind: "claude",
    harnessName: "Claude Code",
    name: "claude",
    status: "working",
    completionSeq: 1,
    queued: 0,
    stale: false,
    line2: { src: "step", text: "Edit docs/start.md" },
  };
  const says = (more: Partial<Agent>) =>
    rowSays({ ...doing, ...more }, undefined);
  assert.equal(says({}), "Edit docs/start.md");
  assert.equal(says({ background: { agents: 2 } }), "2 subagents");
  // Beside an open turn, a command is no news.
  assert.equal(says({ background: { commands: 1 } }), "Edit docs/start.md");
  assert.equal(
    says({ status: "idle", background: { commands: 1 } }),
    "1 command running",
  );
  const questions = [
    { id: "q", since: 0, parts: [{ question: "Which one?" }] },
  ];
  assert.equal(
    says({ status: "blocked", questions, background: { agents: 2 } }),
    "Which one?",
  );
});

test("what's typed while a start is being saved stays a draft once it has started", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model, sent, start } = await starter(t, hub);
  const pressed = start("go");
  assert.ok(model.agentStart.saving && !model.agentStart.waiting);
  model.setDraft("go, and report back");
  await pressed;
  await settle();
  assert.equal(sent().length, 1);
  assert.equal(model.agentStart.words, "go, and report back");
});

test("a start still being saved when the phone turns out to be a new device isn't sent", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const { model, storage, sent, start } = await starter(t, hub);
  const pressed = start("go");
  model.agentStart.elsewhere(model);
  await pressed;
  await settle();
  assert.equal(sent().length, 0);
  assert.deepEqual(storage.get("newStarts"), []);
  assert.ok(!model.agentStart.waiting && !model.agentStart.saving);
  assert.equal(model.agentStart.words, "go");
});

test("offline, a message that couldn't be saved stays in its field and isn't queued", async () => {
  const agents = {
    box: { m: "box:host", box: { box: "host", agent: "one" } },
    terminal: { m: "local" },
    chat: { m: "local" },
  };
  for (const [whose, at] of Object.entries(agents))
    for (const saves of [false, true]) {
      const model = new HubStore();
      model.storage.set = model.storage.update = async () => saves;
      model.route = `/a/${at.m}/one`;
      const a = {
        ...at,
        term: "one",
        name: "one",
        status: "idle",
        conv: { key: "claude/one", liveness: "live" },
      } as Agent;
      model.agents = [a];
      const queued = () =>
        whose === "box"
          ? model.boxSends.of(a).length
          : whose === "chat"
            ? model.chat.hasHeld
              ? 1
              : 0
            : model.sends.length;
      model.setDraft("Precious words");
      if (whose === "chat") await model.chat.send(a, model.draft, []);
      else await model.compose();
      const said = `${whose}, saved: ${saves}`;
      assert.equal(model.draft, saves ? "" : "Precious words", said);
      assert.equal(queued(), saves ? 1 : 0, said);
      assert.equal(/^Not sent/.test(model.error), !saves, said);
      // Words that aren't in the field have nowhere else to be.
      model.setDraft("Something else");
      if (whose !== "chat") {
        await model.compose("Sent again");
        assert.equal(queued(), saves ? 2 : 1, said);
        assert.equal(model.draft, "Something else", said);
      }
      model.dispose();
    }
});

test("connected, a message that couldn't be saved behind one unanswered isn't told to reconnect", async (t) => {
  const hub = new MockHub(fixtures);
  const { model } = await creator(t, hub);
  model.route = "/a/box:host/one";
  const a = {
    m: "box:host",
    box: { box: "host", agent: "one" },
    term: "one",
    name: "one",
    status: "idle",
    conv: { key: "claude/one", liveness: "live" },
  } as Agent;
  model.agents = [a];
  let asked = 0;
  // The first is never answered.
  Object.assign(model, {
    askRequest: () => (asked++, new Promise(() => {})),
  });
  Object.assign(model.storage, {
    set: async () => false,
    update: async () => false,
  });
  model.setDraft("first");
  await model.compose();
  assert.equal(model.draft, "");
  model.setDraft("second");
  await model.compose();
  assert.equal(model.draft, "second");
  assert.equal(
    model.error,
    "Not sent: this device couldn't save it. Send it again in a moment.",
  );
  assert.equal(asked, 1);
});

test("a refusal of an earlier page says nothing once that page is replaced", async (t) => {
  const hub = new MockHub(fixtures);
  hub.enableChat(false);
  hub.replayChatTranscript([{ id: "300:0", kind: "text", text: "Tail" }], [], {
    start: 300,
  });
  const model = new HubStore();
  const transport = hub.transport();
  const send = transport.send.bind(transport);
  model.route = "/a/local/builder";
  transport.send = (q) => {
    if (q.t !== "conv.before") return send(q);
    const tail = model.page!;
    transport.emit({
      ...tail,
      t: "conv.page",
      start: "fixture:next:300",
      reset: { reason: "replaced" },
    });
    transport.emit({ t: "err", re: q.id, code: "not_found", msg: "" });
  };
  t.after(() => model.dispose());
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  model.earlier();
  await settle();
  assert.equal(model.readingEarlier, false);
  assert.equal(model.earlierRefusal, undefined);
  assert.equal(model.error, "");
});

test("a read with no follow-ups stops at a page of nothing but steps", async (t) => {
  const hub = new MockHub(fixtures);
  hub.enableChat(false);
  hub.replayChatTranscript([{ id: "300:0", kind: "text", text: "Tail" }], [], {
    start: 300,
  });
  const model = new HubStore();
  const transport = hub.transport();
  const send = transport.send.bind(transport);
  model.route = "/a/local/builder";
  let asked = 0;
  transport.send = (q) => {
    if (q.t !== "conv.before") return send(q);
    asked++;
    // Every page holds one step, and more stands before it.
    transport.emit({
      ...model.page!,
      t: "conv.page",
      re: q.id,
      start: `fixture:next:${300 - asked}`,
      fromStart: false,
      events: [{ id: `${300 - asked}:0`, kind: "thinking", text: "" }],
    });
  };
  t.after(() => model.dispose());
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  model.earlier(0);
  await settle();
  assert.equal(asked, 1);
  assert.equal(model.readingEarlier, false);
  model.earlier();
  await settle();
  assert.equal(asked, 6);
});

test("a box's text that can't be fetched says why, as its conversation would", () => {
  const model = new HubStore();
  model.fetching.set("f1", { handle: "h", m: "box:host", key: "k" });
  (model as unknown as { receive(m: object): void }).receive({
    t: "err",
    re: "f1",
    code: "box_failed",
    msg: "",
  });
  assert.equal(model.error, "The conversation couldn’t be read from Host.");
});

test("a page sent anew with joins replaces only from its own start", () => {
  const model = new HubStore();
  const receive = (more: object) =>
    (model as unknown as { receive(m: object): void }).receive({
      t: "conv.page",
      m: "box:host",
      key: "k",
      stream: { key: "k", gen: "g", pv: "p" },
      liveness: { state: "live" },
      cursor: "c",
      fromStart: false,
      more: false,
      ...more,
    });
  const text = (id: string, text = id) => ({ id, kind: "text", text });
  model.route = "/a/box:host/a-1/c/k";
  const ids = () => model.pages.get("box:host/k")!.events.map((e) => e.id);
  // As the pages read one by one have left it: from the first message.
  receive({
    start: "k:g:1",
    fromStart: true,
    agents: { old: { desc: "Old" } },
    events: ["1:0", "50:0", "200:0", "250:0"].map((id) => text(id)),
  });
  const joined = { reason: "replaced", joins: true };
  receive({
    start: "k:g:200",
    reset: joined,
    events: [text("200:0", "new"), text("300:0")],
  });
  assert.deepEqual(ids(), ["1:0", "50:0", "200:0", "300:0"]);
  const page = model.pages.get("box:host/k")!;
  assert.equal((page.events[2] as { text: string }).text, "new");
  assert.equal(page.start, "k:g:1");
  assert.equal(page.fromStart, true);
  assert.deepEqual(Object.keys(page.agents!), ["old"]);
  receive({
    start: "k:g:200",
    reset: { reason: "replaced" },
    events: [text("200:0")],
  });
  assert.deepEqual(ids(), ["200:0"]);
  assert.equal(model.pages.get("box:host/k")!.start, "k:g:200");
  assert.equal(model.pages.get("box:host/k")!.fromStart, false);
});

test("what's written to a box agent goes with it over a /clear, after what its new field has", () => {
  const model = new HubStore();
  model.agents = ["a-1", "a-2", "a-3"].map((term) => ({
    m: "box:host",
    term,
    box: { box: "host", agent: term },
    conv: { key: `claude/${term}`, liveness: "live" },
  })) as Agent[];
  model.agents.push({
    m: "local",
    term: "t1",
    conv: { key: "claude/t1", liveness: "live" },
  } as Agent);
  const of = (key: string) =>
    `${key.startsWith("t") ? "local" : "box:host"}/claude/${key}`;
  model.drafts = {
    [of("a-1")]: "one",
    [of("a-2")]: "two",
    [of("a-2-new")]: "written since",
    [of("a-3")]: "three",
    [of("t1")]: "a terminal's",
  };
  const file = (id: string, state: string) =>
    ({ id, name: id, media: "", bytes: 1, state, progress: 5 }) as never;
  model.boxFiles.restore({ [of("a-1")]: [file("f1", "ready")] });
  const tray = model.boxFiles as unknown as {
    set(key: string, files: unknown[]): void;
    attempts: Map<string, AbortController>;
  };
  tray.set(of("a-1"), [file("f1", "ready"), file("f2", "uploading")]);
  const upload = new AbortController();
  tray.attempts.set("f2", upload);
  const upsert = model.agents.map((a) => ({
    ...a,
    conv: {
      ...a.conv,
      key: a.term === "a-3" ? a.conv!.key : `${a.conv!.key}-new`,
    },
  }));
  (model as unknown as { receive(m: object): void }).receive({
    t: "agents.delta",
    v: 1,
    upsert,
  });
  assert.deepEqual(model.drafts, {
    [of("a-1-new")]: "one",
    // The new field had words already, from another tab: neither's are lost.
    [of("a-2-new")]: "written since\ntwo",
    [of("a-3")]: "three",
    [of("t1")]: "a terminal's",
  });
  assert.deepEqual(
    model.boxFiles.of(of("a-1-new")).map((f) => [f.id, f.state]),
    [
      ["f1", "ready"],
      ["f2", "waiting"], // it starts again, for the field it's in now
    ],
  );
  assert.equal(upload.signal.aborted, true);
  assert.deepEqual(model.boxFiles.keys, [of("a-1-new")]);
});

for (const t of ["agents.delta", "agents.snapshot"])
  test(`what's written before a box agent's conversation is known is found in it, as told by ${t}`, () => {
    const model = new HubStore();
    const agent = (term: string, key?: string) =>
      ({
        m: "box:host",
        term,
        box: { box: "host", agent: term },
        ...(key ? { conv: { key, liveness: "live" } } : {}),
      }) as Agent;
    const of = (term: string) => `box:host/codex/${term}`,
      address = (term: string) => `/a/box:host/${term}`;
    model.agents = [
      agent("a-new"),
      agent("a-other"),
      agent("a-later"),
      agent("a-known", "codex/a-known"),
    ];
    model.route = address("a-new");
    model.setDraft("> quoted\n\nand the first");
    model.drafts = {
      ...model.drafts,
      [address("a-other")]: "the second",
      [address("a-later")]: "too early",
      // Left there by an app from before this: the conversation's field has other words by now.
      [address("a-known")]: "left behind",
      [of("a-known")]: "written since",
      [address("a-unlisted")]: "from the last run",
    };
    const file = (id: string) =>
      ({
        id,
        name: id,
        media: "",
        bytes: 1,
        blob: id,
      }) as never;
    model.boxFiles.restore({
      [address("a-new")]: [file("f1")],
      [address("a-known")]: [file("f2")],
      [of("a-known")]: [file("f3")],
    });
    const told = [
      agent("a-new", "codex/a-new"),
      agent("a-other", "codex/a-other"),
      agent("a-later"),
      agent("a-known", "codex/a-known"),
      agent("a-unlisted", "codex/a-unlisted"),
    ];
    (model as unknown as { receive(m: object): void }).receive({
      t,
      v: 1,
      ...(t === "agents.delta"
        ? { upsert: told }
        : { epoch: "e", agents: told, machines: [], boxes: [] }),
    });
    assert.equal(model.draftKey, of("a-new"));
    assert.equal(model.draft, "> quoted\n\nand the first");
    assert.deepEqual(model.drafts, {
      [of("a-new")]: "> quoted\n\nand the first",
      [of("a-other")]: "the second",
      [address("a-later")]: "too early",
      [of("a-known")]: "written since\nleft behind",
      [of("a-unlisted")]: "from the last run",
    });
    const files = (key: string) => model.boxFiles.of(key).map((f) => f.id);
    assert.deepEqual(files(of("a-new")), ["f1"]);
    assert.deepEqual(files(of("a-known")), ["f3", "f2"]);
    assert.deepEqual(model.boxFiles.keys.sort(), [of("a-known"), of("a-new")]);
  });

test("that a conversation began with a /clear stays known with what comes later", () => {
  const model = new HubStore();
  const receive = (more: object) =>
    (model as unknown as { receive(m: object): void }).receive({
      t: "conv.page",
      m: "box:host",
      key: "k",
      stream: { key: "k", gen: "g", pv: "p" },
      liveness: { state: "live" },
      cursor: "c",
      start: "k:g:1",
      fromStart: true,
      more: false,
      events: [],
      ...more,
    });
  const cleared = { at: 5, before: "claude/old" };
  receive({ cleared });
  receive({});
  assert.deepEqual(model.pages.get("box:host/k")!.cleared, cleared);
});

/** A mock hub whose host can start Codex too. */
function codexHost() {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  hub.boxes.boxes.find((b) => b.box === "host")!.harnesses.push("codex");
  return hub;
}

// An app from before New agent had records of its own reads and writes these.
const older = ["agentStart", "agentChoice"] as const;

test("nothing New agent holds is where an app from before its records looks", async (t) => {
  const { model, storage, start, sent } = await starter(t, codexHost());
  model.agentStart.choose(model, { harness: "codex" });
  holdReply(model);
  void start("For Codex");
  await settle();
  assert.equal(sent().length, 1);
  assert.equal(
    (storage.get("drafts") as Record<string, string>)?.["/new"],
    undefined,
  );
  for (const key of older) assert.equal(storage.get(key), undefined);
});

test("what an app from before the records saved is taken over once", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const file = {
    id: "f1",
    name: "notes.md",
    media: "text/markdown",
    bytes: 8,
    blob: "x",
  };
  const storage = new Map<string, unknown>([
    ["drafts", { "/new": "go", "c:other": "kept" }],
    ["boxFiles", { "/new": [file] }],
    ["agentChoice", { harness: "codex", place: { box: "host", folder: "d" } }],
  ]);
  const first = await starter(t, hub, storage);
  first.model.navigate("/new");
  assert.equal(first.model.draft, "go");
  assert.equal(first.model.agentStart.choice.harness, "codex");
  assert.deepEqual(
    first.model.boxFiles.of("new-agent").map((f) => f.name),
    ["notes.md"],
  );
  assert.deepEqual(storage.get("drafts"), { "c:other": "kept" });
  assert.equal(storage.get("agentChoice"), undefined);
  // What such an app writes afterwards is its own.
  storage.set("drafts", { "/new": "typed there" });
  storage.set("agentChoice", { harness: "claude" });
  first.model.dispose();
  const second = await starter(t, hub, storage);
  second.model.navigate("/new");
  assert.equal(second.model.draft, "go");
  assert.equal(second.model.agentStart.choice.harness, "codex");
});

test("an older app's late reply leaves a waiting start to be sent again", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const a = await starter(t, hub);
  holdReply(a.model);
  void a.start("go");
  await settle();
  // As it does once its own start is answered.
  a.storage.set("agentChoice", { harness: "claude" });
  a.storage.delete("agentStart");
  const again = await creator(t, hub, a.storage);
  assert.equal(again.sent.filter((m) => m.t === "agent.start").length, 1);
});

/** Refuses a model's start once it's let through. */
function refuseStart(model: HubStore) {
  let release!: () => void;
  const gate = new Promise<void>((done) => (release = done));
  const ask = model.askRequest.bind(model);
  model.askRequest = async (message) => {
    if (message.t !== "agent.start") return ask(message);
    await gate;
    return { t: "err", re: message.id, code: "not_supported", msg: "" };
  };
  return release;
}

for (const [answer, words] of [
  ["started", ""],
  ["refused", "go"],
  ["none", "go"],
] as const)
  test(`New agent goes on after the box a start waits for was deleted: ${answer}`, async (t) => {
    const hub = new MockHub(fixtures);
    hub.boxes.load("host");
    hub.boxes.load("running");
    const { model, storage } = await starter(t, hub);
    const start = model.agentStart;
    model.boxSupport = { ...model.boxSupport!, delete: true };
    const box = model.boxes.find((b) => b.box !== "host")!;
    start.choose(model, { place: { box: box.box, folder: "" } });
    model.navigate("/new");
    model.setDraft("go");
    const release = (answer === "refused" ? refuseStart : holdReply)(model);
    const asked: { box: string; key: string }[] = [];
    const ask = model.askRequest.bind(model);
    model.askRequest = (message) => {
      if (message.t === "agent.start") asked.push(message);
      return ask(message);
    };
    void start.press(model, model.draft);
    await settle();
    assert.ok(start.waiting);
    const receive = (change: object) =>
      (model as unknown as { receive(m: object): void }).receive({
        t: "agents.delta",
        ...change,
      });
    receive({
      v: 100,
      remove: model.agents.filter((a) => a.box?.box === box.box),
      boxUpsert: [{ ...box, phase: "deleting" }],
    });
    if (answer === "none") {
      t.mock.method(Date, "now", () => 2 ** 42);
      start.watch(model);
      receive({ v: 101, boxRemove: [box.box] });
      assert.ok(start.stalled(model));
      start.giveUp(model);
    } else {
      release();
      await settle();
      receive({ v: 101, boxRemove: [box.box] });
    }
    await settle();
    assert.equal(start.waiting, false);
    assert.equal(model.route, "/new");
    assert.equal(model.draft, words);
    assert.equal(start.place(model), undefined);
    assert.equal(start.ready(model, "go"), false);
    start.choose(model, { place: { box: "host", folder: "" } });
    assert.ok(start.ready(model, "go"));
    release();
    void start.press(model, "go");
    await settle();
    assert.deepEqual(
      asked.map((m) => m.box),
      [box.box, "host"],
    );
    assert.notEqual(asked[0]!.key, asked[1]!.key);
    const kept = (storage.get("newStarts") ?? []) as { box: string }[];
    assert.ok(kept.every((s) => s.box === "host"));
  });

test("words stay with the harness they were written under, past another tab's start", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const a = await starter(t, hub);
  const b = await starter(t, hub, a.storage);
  b.model.agentStart.choose(b.model, {
    place: { box: "host", folder: "d/noclip" },
    harness: "codex",
  });
  const release = holdReply(a.model);
  const pressed = a.start("For Claude");
  await settle();
  b.model.navigate("/new");
  b.model.setDraft("For Codex");
  release();
  await pressed;
  await settle();
  const again = await creator(t, hub, a.storage);
  again.model.navigate("/new");
  assert.equal(again.model.draft, "For Codex");
  assert.equal(again.model.agentStart.choice.harness, "codex");
});

test("words stay with the harness they were shown with, picked or not", async (t) => {
  const hub = codexHost();
  const a = await starter(t, hub);
  a.model.navigate("/new");
  a.model.setDraft("Fix it");
  const shown = a.model.agentStart.pick(a.model)!.harness;
  await settle();
  const host = hub.boxes.boxes.find((b) => b.box === "host")!;
  host.harnesses = host.harnesses.filter((h) => h !== shown);
  const again = await creator(t, hub, a.storage);
  again.model.navigate("/new");
  assert.equal(again.model.draft, "Fix it");
  assert.equal(again.model.agentStart.pick(again.model)!.harness, shown);
});

test("a refused start gives its own message back, whatever another's success cleared", async (t) => {
  const tab = tabs(t);
  const hub = codexHost();
  tab("a");
  const a = await starter(t, hub);
  tab("b");
  const b = await starter(t, hub, a.storage);
  b.model.agentStart.choose(b.model, { harness: "codex" });
  const letA = holdReply(a.model),
    letB = refuseStart(b.model);
  tab("a");
  const first = a.start("deploy");
  await settle();
  tab("b");
  const second = b.start("deploy");
  await settle();
  letA();
  await first;
  await settle();
  assert.ok(b.model.agentStart.waiting);
  letB();
  await second;
  await settle();
  const given = async () => {
    const again = await creator(t, hub, a.storage);
    again.model.navigate("/new");
    return again.model;
  };
  const one = await given();
  assert.equal(one.draft, "deploy");
  assert.equal(one.agentStart.choice.harness, "codex");
  assert.equal(one.agentStart.refusal?.code, "not_supported");
  // Another tab's draft, written over it, takes it from no one.
  a.model.navigate("/new");
  a.model.setDraft("something else");
  const two = await given();
  assert.equal(two.draft, "deploy");
  // What's written over it stays, and emptying the field discards it.
  two.setDraft("deploy, and report");
  assert.equal((await given()).draft, "deploy, and report");
  two.setDraft("");
  assert.deepEqual(a.storage.get("newStarts"), []);
});

test("a refusal leaves a draft written since in another tab", async (t) => {
  const tab = tabs(t);
  const hub = codexHost();
  tab("a");
  const a = await starter(t, hub);
  tab("b");
  const b = await starter(t, hub, a.storage);
  const release = refuseStart(a.model);
  tab("a");
  const pressed = a.start("deploy");
  await settle();
  b.model.navigate("/new");
  b.model.setDraft("write the docs");
  release();
  await pressed;
  await settle();
  tab("b");
  const again = await creator(t, hub, a.storage);
  again.model.navigate("/new");
  assert.equal(again.model.draft, "write the docs");
  assert.equal(keys(a.storage).length, 1);
});

test("of two tabs that take over at once, the later keeps what the first took", async (t) => {
  const hub = codexHost();
  const place = { box: "host", folder: "d" };
  const storage = new Map<string, unknown>([
    ["drafts", { "/new": "go" }],
    ["agentChoice", { harness: "codex", place }],
    [
      "agentStart",
      {
        key: "k1",
        box: "host",
        harness: "codex",
        folder: "d",
        message: { rid: "r1", text: "go" },
        unsure: true,
      },
    ],
  ]);
  const first = await starter(t, hub, storage);
  // An older app's unsure start is still shown as one.
  assert.ok(first.model.agentStart.unsure);
  // The second tab looked for the new record before the first had written it, and for the old
  // ones after it had cleared them.
  const get = storage.get.bind(storage);
  let missed = false;
  storage.get = (key) =>
    key === "newForm" && !missed ? void (missed = true) : get(key);
  const second = await starter(t, hub, storage);
  assert.deepEqual(keys(storage), ["k1"]);
  second.model.navigate("/new");
  assert.equal(second.model.draft, "go");
  assert.equal(second.model.agentStart.choice.harness, "codex");
  assert.ok(second.model.agentStart.unsure);
});

test("a start's success empties only the draft that was sent, and keeps another's files", async (t) => {
  const kept = { name: "notes.md", media: "text/markdown", bytes: 8 };
  const place = { box: "host", folder: "d/noclip" };
  for (const [since, words, files] of [
    [() => {}, "", []],
    // The same words for another folder, with another file.
    [
      (b: HubStore, hub: MockHub) => {
        b.agentStart.choose(b, { place: { box: "host", folder: "other" } });
        b.boxFiles.remove(b, "new-agent", "f1");
        const blob = hub.attach.begin(kept);
        b.boxFiles.putBack(b, "new-agent", [{ ...kept, blob }]);
        b.setDraft("go");
      },
      "go",
      ["another"],
    ],
    // Other words with the file that was sent.
    [(b: HubStore) => b.setDraft("and then"), "and then", ["sent"]],
  ] as const) {
    const hub = new MockHub(fixtures);
    hub.boxes.load("host");
    const blob = hub.attach.begin(kept);
    const storage = new Map<string, unknown>([
      ["newForm", { place, files: ["f1"] }],
      ["boxFiles", { "new-agent": [{ ...kept, id: "f1", blob }] }],
    ]);
    const a = await starter(t, hub, storage);
    const b = await starter(t, hub, storage);
    const release = holdReply(a.model);
    const pressed = a.start("go");
    await settle();
    assert.equal(a.sent().length, 1);
    b.model.navigate("/new");
    since(b.model, hub);
    await settle();
    release();
    await pressed;
    await settle();
    const again = await creator(t, hub, storage);
    again.model.navigate("/new");
    assert.equal(again.model.draft, words);
    assert.deepEqual(
      again.model.boxFiles
        .of("new-agent")
        .map((f) => (f.blob === blob ? "sent" : "another")),
      files,
    );
  }
});

test("a late refusal leaves what was written since, in a tab that asked again", async (t) => {
  // The second tab's first ask gets no reply: its wait mustn't outlast the test.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const tab = tabs(t);
  const hub = codexHost();
  tab("a");
  const a = await starter(t, hub);
  const releaseA = refuseStart(a.model);
  const pressed = a.start("deploy");
  await settle();
  // The other tab loads with the start waiting, and is the first to be refused.
  const make = hub.transport.bind(hub);
  hub.transport = (device) => {
    const transport = make(device);
    const send = transport.send.bind(transport);
    transport.send = (m) => {
      if (m.t !== "agent.start") send(m);
    };
    return transport;
  };
  tab("b");
  const b = await creator(t, hub, a.storage);
  const releaseB = refuseStart(b.model);
  const retried = b.model.agentStart.retry(b.model);
  releaseB();
  await retried;
  b.model.navigate("/new");
  assert.equal(b.model.draft, "deploy");
  b.model.setDraft("deploy, and report");
  releaseA();
  await pressed;
  await settle();
  const again = await creator(t, hub, a.storage);
  again.model.navigate("/new");
  assert.equal(again.model.draft, "deploy, and report");
});

test("an older app's waiting start, once it has started, empties only its own words", async (t) => {
  for (const [field, left] of [
    ["go", ""],
    ["written since", "written since"],
  ]) {
    const hub = codexHost();
    const storage = new Map<string, unknown>([
      ["drafts", { "/new": field }],
      [
        "agentStart",
        {
          key: "k1",
          box: "host",
          harness: "claude",
          folder: "d",
          message: { rid: `b${"1".repeat(64)}`, text: "go" },
          pressed: Date.now(),
        },
      ],
    ]);
    const { model } = await starter(t, hub, storage);
    await settle();
    assert.deepEqual(keys(storage), []);
    assert.equal((storage.get("newForm") as { text: string }).text, left);
    model.dispose();
  }
});

test("a start stays while its message can't be saved", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const a = await starter(t, hub);
  const update = a.model.storage.update.bind(a.model.storage);
  a.model.storage.update = async (key, change, limit) =>
    key === "boxSends" ? false : update(key, change, limit);
  await a.start("go");
  await settle();
  assert.equal(keys(a.storage).length, 1);
  assert.equal((a.storage.get("newForm") as { text: string }).text, "go");
});

test("New agent takes no input until what's saved has been read", async (t) => {
  browser(t);
  for (const [key, value] of [
    ["newForm", { text: "saved", harness: "codex" }],
    // The first load after an update.
    ["drafts", { "/new": "saved" }],
  ] as const) {
    const storage = new Map<string, unknown>([[key, value]]);
    const hub = codexHost();
    const held: boolean[] = [];
    const { model } = await creator(t, hub, storage, (model) => {
      model.route = "/new";
      held.push(model.agentStart.held);
      model.setDraft("t");
      model.agentStart.choose(model, { harness: "claude" });
    });
    assert.equal(model.draft, "saved", key);
    assert.deepEqual(held, [true, true]);
    assert.equal(model.agentStart.held, false);
    const again = await creator(t, hub, storage);
    again.model.navigate("/new");
    assert.equal(again.model.draft, "saved", key);
  }
});

test("New agent takes input after the pairing's end, with no load of the app anew", async (t) => {
  const { model, storage } = await creator(t, codexHost());
  model.clearLocal();
  model.route = "/new";
  assert.equal(model.agentStart.held, false);
  model.setDraft("typed");
  assert.equal(model.draft, "typed");
  assert.equal((storage.get("newForm") as { text: string }).text, "typed");
});

test("an older app's start moves past a draft that's already here, whose words stay", async (t) => {
  browser(t);
  const storage = new Map<string, unknown>([
    ["newForm", { text: "new words", files: [] }],
    ["drafts", { "/new": "old words" }],
    [
      "agentStart",
      {
        key: "k1",
        box: "host",
        harness: "claude",
        folder: "d",
        message: { rid: `b${"1".repeat(64)}`, text: "go" },
        pressed: Date.now(),
      },
    ],
  ]);
  const { sent } = await creator(t, codexHost(), storage);
  await settle();
  assert.equal(sent.filter((m) => m.t === "agent.start").length, 1);
  assert.equal(storage.get("agentStart"), undefined);
  assert.equal((storage.get("newForm") as { text: string }).text, "new words");
  assert.deepEqual(storage.get("drafts"), { "/new": "old words" });
});

test("what an older app saved stays where it is while it can't be taken over", async (t) => {
  const storage = new Map<string, unknown>([["drafts", { "/new": "go" }]]);
  await creator(t, codexHost(), storage, (model) => {
    model.storage.rewrite = async () => false;
  });
  assert.deepEqual(storage.get("drafts"), { "/new": "go" });
});

test("an older app's draft keeps every word where its two copies differ", async (t) => {
  browser(t);
  for (const [journal, stored, taken] of [
    // The journal had no room for the rest of what was typed.
    ["Fix the", "Fix the tests", "Fix the tests"],
    ["Fix the tests", "Fix the", "Fix the tests"],
    [
      "Fix the tests",
      "Fix all the tests",
      "Fix the tests\n\nFix all the tests",
    ],
    // The database was read as having nothing.
    [undefined, "Fix the tests", "Fix the tests"],
  ] as const) {
    const storage = new Map<string, unknown>([["drafts", { "/new": stored }]]);
    const { model } = await creator(t, codexHost(), storage, (model) => {
      model.storage.draftJournal = () => (journal ? { "/new": journal } : {});
    });
    model.navigate("/new");
    assert.equal(model.draft, taken);
    assert.equal((storage.get("newForm") as { text: string }).text, taken);
    assert.deepEqual(storage.get("drafts"), {});
  }
});

test("what couldn't be taken from an older app is taken at a later load, after a place is picked", async (t) => {
  browser(t);
  const file = {
    id: "f1",
    name: "notes.md",
    media: "text/markdown",
    bytes: 8,
    blob: "x",
  };
  for (const [words, tray] of [
    ["go", "/new"],
    ["", "/new"],
    // An earlier build moved the files before it knew the words would follow.
    ["go", "new-agent"],
  ] as const) {
    const storage = new Map<string, unknown>([
      ["drafts", words ? { "/new": words } : {}],
      ["boxFiles", { [tray]: [file] }],
    ]);
    const hub = codexHost();
    const first = await creator(t, hub, storage, (model) => {
      model.storage.rewrite = async () => false;
    });
    first.model.agentStart.choose(first.model, {
      place: { box: "host", folder: "d/noclip" },
    });
    await settle();
    first.model.dispose();
    const { model } = await creator(t, hub, storage);
    model.navigate("/new");
    assert.equal(model.draft, words);
    assert.equal(model.agentStart.choice.place?.folder, "d/noclip");
    assert.deepEqual(
      model.boxFiles.of("new-agent").map((f) => f.name),
      ["notes.md"],
    );
    const form = storage.get("newForm") as { files: string[] };
    assert.deepEqual(form.files, ["f1"]);
    assert.deepEqual(
      (storage.get("drafts") as Record<string, string>)["/new"],
      undefined,
    );
  }
});

test("the draft here is shown while an older app's can't be looked at", async (t) => {
  browser(t);
  const storage = new Map<string, unknown>([
    ["newForm", { text: "new words", files: [] }],
    ["drafts", { "/new": "old words" }],
  ]);
  const { model } = await creator(t, codexHost(), storage, (model) => {
    model.storage.rewrite = async () => false;
  });
  model.navigate("/new");
  assert.equal(model.draft, "new words");
  assert.deepEqual(storage.get("drafts"), { "/new": "old words" });
});

/** The one file of an older app's New agent draft. */
const oldFile = {
  id: "f1",
  name: "notes.md",
  media: "text/markdown",
  bytes: 8,
  blob: "x",
};

test("words worked out in a write that aborts aren't shown without their file", async (t) => {
  browser(t);
  const storage = new Map<string, unknown>([
    ["drafts", { "/new": "go" }],
    ["boxFiles", { "/new": [oldFile] }],
  ]);
  const hub = codexHost();
  const first = await creator(t, hub, storage, (model) => {
    // No room: what's to be written is worked out, and then the transaction aborts.
    model.storage.rewrite = async (keys, change) => {
      change(Object.fromEntries(keys.map((key) => [key, storage.get(key)])));
      return false;
    };
  });
  first.model.navigate("/new");
  assert.equal(first.model.draft, "");
  first.model.dispose();
  const { model } = await creator(t, hub, storage);
  model.navigate("/new");
  assert.equal(model.draft, "go");
  assert.deepEqual(
    model.boxFiles.of("new-agent").map((f) => f.name),
    ["notes.md"],
  );
});

test("an older draft that was taken and sent doesn't come back from the journal", async (t) => {
  browser(t);
  const journal: Record<string, string> = { "/new": "go" };
  const hub = codexHost();
  const file = { ...oldFile, blob: hub.attach.begin(oldFile) };
  const storage = new Map<string, unknown>([
    ["drafts", { "/new": "go" }],
    ["boxFiles", { "/new": [file] }],
  ]);
  let ended = true;
  const stored = (model: HubStore) => {
    model.storage.draftJournal = () => ({ ...journal });
    model.storage.journalDrafts = (drafts, keys) => {
      if (ended) return;
      for (const key of keys ?? [])
        if (drafts[key] === undefined) delete journal[key];
        else journal[key] = drafts[key];
    };
  };
  // The app ends once the database has the draft: the journal and the file stay as they were.
  (await creator(t, hub, storage, stored)).model.dispose();
  storage.set("boxFiles", { "/new": [file] });
  ended = false;
  const second = await creator(t, hub, storage, stored);
  second.model.agentStart.choose(second.model, {
    place: { box: "host", folder: "d/noclip" },
  });
  second.model.navigate("/new");
  assert.equal(second.model.draft, "go");
  await second.model.agentStart.press(second.model, second.model.draft);
  await settle();
  assert.equal(second.sent.filter((m) => m.t === "agent.start").length, 1);
  assert.equal(journal["/new"], undefined);
  second.model.dispose();
  const { model } = await creator(t, hub, storage, stored);
  model.navigate("/new");
  assert.equal(model.draft, "");
  assert.deepEqual(model.boxFiles.of("new-agent"), []);
});

test("older words go once a later draft has them, unless a file of theirs isn't in it", async (t) => {
  browser(t);
  for (const [tray, left] of [
    [[], undefined],
    [[oldFile], "go"],
  ] as const) {
    const storage = new Map<string, unknown>([
      ["newForm", { text: "go ahead", files: [] }],
      ["drafts", { "/new": "go" }],
      ["boxFiles", { "/new": tray }],
    ]);
    const { model } = await creator(t, codexHost(), storage);
    model.navigate("/new");
    assert.equal(model.draft, "go ahead");
    assert.equal(
      (storage.get("drafts") as Record<string, string>)["/new"],
      left,
    );
  }
});

test("a late refusal doesn't bring back a message another tab has delivered", async (t) => {
  const tab = tabs(t);
  const hub = codexHost();
  tab("a");
  const a = await starter(t, hub);
  const release = refuseStart(a.model);
  const pressed = a.start("deploy");
  await settle();
  // The other tab loads with the start waiting, asks, and the agent starts.
  tab("b");
  await creator(t, hub, a.storage);
  assert.deepEqual(keys(a.storage), []);
  release();
  await pressed;
  await settle();
  assert.equal((a.storage.get("newForm") as { text: string }).text, "");
});

test("a sent file stays stored while the start and draft that name it couldn't be cleared", async (t) => {
  browser(t);
  const kept = { name: "notes.md", media: "text/markdown", bytes: 8 };
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const blob = hub.attach.begin(kept);
  const storage = new Map<string, unknown>([
    ["newForm", { place: { box: "host", folder: "d/noclip" }, files: ["f1"] }],
    ["boxFiles", { "new-agent": [{ ...kept, id: "f1", blob }] }],
  ]);
  const a = await starter(t, hub, storage);
  a.model.storage.rewrite = async () => false;
  await a.start("go");
  await settle();
  assert.equal(
    (storage.get("boxFiles") as Record<string, unknown[]>)["new-agent"]!.length,
    1,
  );
});

test("a start's message is saved before the start is dropped", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const a = await starter(t, hub);
  const rewrite = a.model.storage.rewrite.bind(a.model.storage);
  let messages: number | undefined;
  // How many messages are saved as the start goes.
  a.model.storage.rewrite = (of, change) => {
    const done = rewrite(of, change);
    if (!keys(a.storage).length) {
      const sends = a.storage.get("boxSends") as { messages: unknown[] };
      messages = sends?.messages.length ?? 0;
    }
    return done;
  };
  await a.start("go");
  await settle();
  assert.equal(messages, 1);
});

test("what the hub said of a first message before the app closed is still said", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("host");
  const a = await starter(t, hub);
  holdReply(a.model);
  void a.start("go");
  await settle();
  a.model.dispose();
  // The retry is answered with no push, and the query is slow.
  const make = hub.transport.bind(hub);
  hub.transport = (device) => {
    const transport = make(device);
    const subscribe = transport.subscribe.bind(transport);
    transport.subscribe = (listen) =>
      subscribe((m) => {
        if (m.t !== "box.send.state") listen(m);
      });
    const send = transport.send.bind(transport);
    transport.send = (m) => {
      if (m.t !== "send.query") send(m);
    };
    return transport;
  };
  const again = await creator(t, hub, a.storage);
  await settle();
  assert.equal(again.model.boxSends.all.length, 1);
  assert.ok(again.model.boxSends.all[0]!.state);
});

test("a refused Resume says what the hub's host refused", () => {
  const code = "box_unavailable";
  assert.equal(
    notReady("resume", "host", { code, msg: code }),
    "Can’t resume: the host isn’t ready.",
  );
  assert.equal(
    notReady("continue", "host", { code, msg: "the host was started with …" }),
    "Can’t continue: the host was started with …",
  );
});
