import { commentsOf, keepComment, quote } from "./comments.ts";
import { Session, mockAuth } from "../client/index.ts";
import { mock, test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setImmediate } from "node:timers/promises";
import { MockHub } from "../shared/mockhub.ts";
import type { Fixtures } from "../shared/mockhub.ts";
import type {
  BoxSend,
  BoxSendState,
  ClientMessage,
  HubMessage,
  TranscriptEvent,
} from "../shared/protocol.ts";
import { runOver, type SavedBoxSends } from "./box-send.ts";
import { copied } from "./box-copies.ts";
import { resumeRefused } from "./box-resume.ts";
import { HubStore } from "./model.ts";
import { boxHold, boxNote, conversationBoxNote } from "./boxes.ts";
import { composerLine, resumeOffered } from "./composer-line.ts";
import { boxDropped } from "../shared/recovery.ts";

const fixtures = Object.fromEntries(
  ["agents", "claude", "codex", "long", "fetch"].map((name) => [
    name,
    JSON.parse(
      readFileSync(
        new URL(`../shared/fixtures/${name}.json`, import.meta.url),
        "utf8",
      ),
    ),
  ]),
) as unknown as Fixtures;
const settle = async () => {
  for (let i = 0; i < 8; i++) await setImmediate();
};
type T = { after: (fn: () => void) => void };
/** "recovering" is a box that takes nothing yet, which the hub answers "not now". */
function boxHub(scenario: "background" | "working" | "recovering" | "ended") {
  const hub = new MockHub(fixtures);
  hub.boxes.load(
    `agent-${scenario === "recovering" ? "background" : scenario}`,
  );
  if (scenario === "recovering") hub.boxes.restart();
  return hub;
}
/** One run of the app on a box agent's conversation, over `storage`. */
async function run(
  t: T,
  hub: MockHub,
  storage = new Map<string, unknown>(),
  /** What the connection loses, either way. */
  lost: (m: ClientMessage | HubMessage) => boolean = () => false,
) {
  const model = new HubStore();
  model.route = "/a/box:b-scenario/a-scenario";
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
  });
  model.storage.get = async <T>(key: string) => storage.get(key) as T;
  const sent: ClientMessage[] = [];
  const transport = hub.transport();
  const send = transport.send.bind(transport);
  transport.send = (m) => {
    sent.push(m);
    if (!lost(m)) send(m);
  };
  const subscribe = transport.subscribe.bind(transport);
  transport.subscribe = (listener) =>
    subscribe((m) => {
      if (!lost(m)) listener(m);
    });
  t.after(() => model.dispose());
  await model.start(new Session(transport, mockAuth, model.resume));
  await settle();
  return {
    model,
    storage,
    sent,
    transport,
    posted: () => sent.filter((m): m is BoxSend => m.t === "box.send"),
    saved: () => storage.get("boxSends") as SavedBoxSends,
  };
}

test("a message is saved before it's posted, and a later run posts it again under its rid", async (t) => {
  // A request without a reply: its wait mustn't outlast the test.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = boxHub("background");
  hub.holdSendRequests(true);
  const first = await run(t, hub);
  await first.model.compose("Check the links.");
  await settle();
  const [asked] = first.posted();
  assert.ok(
    first.model.boxSends.sendingNow(first.model, first.model.boxSends.all[0]!),
  );
  assert.equal(asked!.box, "b-scenario");
  assert.equal(asked!.agent, "a-scenario");
  const seen = first.model.agent!.completionSeq;
  assert.deepEqual(asked!.aim, { run: "j-scenario", seen });
  assert.match(asked!.rid, /^b[0-9a-f]{64}$/);
  assert.equal(first.saved().messages[0]!.posted, true);
  first.model.dispose();

  // A turn that ended since may have asked something, which the user hadn't seen.
  hub.boxes.scene("a-scenario", { completionSeq: seen + 1 });
  const second = await run(t, hub, first.storage);
  assert.equal(second.model.agent!.completionSeq, seen + 1);
  assert.deepEqual(
    second.posted().map((m) => [m.rid, m.payload, m.aim]),
    [[asked!.rid, { text: "Check the links." }, { run: "j-scenario", seen }]],
  );
  hub.holdSendRequests(false);
  await settle();
  assert.equal(hub.inspect().sends.length, 1);
  assert.deepEqual(second.model.boxSends.all, []);
  assert.deepEqual(second.saved().messages, []);
});

test("a first message is asked about and never posted, also by a later run", async (t) => {
  const hub = boxHub("background");
  const rid = `b${"5".repeat(64)}`;
  const storage = new Map<string, unknown>([
    [
      "boxSends",
      {
        since: 0,
        messages: [
          {
            box: "b-scenario",
            agent: "a-scenario",
            run: "j-scenario",
            rid,
            text: "one",
            createdAt: 1,
            posted: true,
            first: true,
          },
        ],
      },
    ],
  ]);
  const { sent, posted } = await run(t, hub, storage);
  assert.deepEqual(
    sent.filter((m) => m.t === "send.query").map((m) => m.rids),
    [[rid]],
  );
  assert.equal(posted().length, 0);
});

test("only a push moves the cursor, which the next resume names", async (t) => {
  const hub = boxHub("working");
  const { model, saved } = await run(t, hub);
  await model.compose("Then the README.");
  await settle();
  // The first state answers the request.
  assert.equal(model.boxSends.all[0]!.state!.state, "queued");
  assert.equal(model.resume().boxSends.since, 0);
  // Its place in the queue changed, which is a push.
  const second = await run(t, hub);
  await second.model.compose("And the index.");
  await settle();
  hub.setStatus("box:b-scenario", "a-scenario", "idle");
  await settle();
  assert.ok(model.resume().boxSends.since > 0);
  assert.equal(saved().since, model.resume().boxSends.since);
});

test("a phone paired again neither posts nor asks about what its old device wrote", async (t) => {
  const hub = boxHub("background");
  const old = { box: "b-scenario", agent: "a-scenario", run: "j-scenario" };
  const storage = new Map<string, unknown>([
    [
      "boxSends",
      {
        device: "dev_old",
        since: 9,
        messages: [
          { ...old, rid: `b${"1".repeat(64)}`, text: "one", createdAt: 1 },
          {
            ...old,
            rid: `b${"2".repeat(64)}`,
            text: "two",
            createdAt: 2,
            posted: true,
          },
        ],
      },
    ],
  ]);
  const { model, sent, saved } = await run(t, hub, storage);
  assert.deepEqual(
    model.boxSends.all.map((m) => [m.text, m.elsewhere]),
    [
      ["one", true],
      ["two", true],
    ],
  );
  assert.equal(
    sent.some((m) => m.t === "box.send" || m.t === "send.query"),
    false,
  );
  assert.equal(saved().device, "dev_phone");
  assert.equal(saved().since, 0);
});

test("a message the hub had and no longer knows is not posted again", async (t) => {
  const hub = boxHub("background");
  const rid = `b${"3".repeat(64)}`;
  const state = {
    t: "box.send.state",
    rid,
    version: 4,
    at: 1,
    state: "sending",
  };
  const storage = new Map<string, unknown>([
    [
      "boxSends",
      {
        since: 4,
        messages: [
          {
            box: "b-scenario",
            agent: "a-scenario",
            run: "j-scenario",
            rid,
            text: "one",
            createdAt: 1,
            posted: true,
            state,
          },
        ],
      },
    ],
  ]);
  const { model, posted } = await run(t, hub, storage);
  const [m] = model.boxSends.all;
  assert.equal(m!.state!.state, "done");
  assert.equal("outcome" in m!.state! && m!.state.outcome, "unconfirmed");
  assert.deepEqual(posted(), []);
  // The hub's highest version is lower than the cursor: it lost records.
  assert.equal(model.resume().boxSends.since, 0);
});

test("a start's first message is kept and shown once, whichever answer brings it", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("running");
  const rid = `b${"4".repeat(64)}`;
  const start = {
    t: "agent.start",
    id: "s1",
    key: "k1",
    box: "b-scenario",
    harness: "claude",
    message: { rid, text: "Write the docs." },
  } as const;
  hub.boxes.failNext("not_written");
  // The app goes before the reply: the next run repeats the request.
  const first = await run(t, hub);
  first.transport.send(start);
  first.model.dispose();
  await settle();
  const { model, saved, posted } = await run(t, hub, first.storage);
  assert.equal(model.boxSends.all.length, 0);
  const reply = await model.askRequest({ ...start, id: model.id() });
  assert.ok(reply?.t === "ok");
  const message = {
    rid,
    box: "b-scenario",
    agent: reply.agent!,
    run: reply.run!,
    text: "Write the docs.",
  };
  model.boxSends.adopt(model, message);
  model.boxSends.adopt(model, message);
  await settle();
  assert.equal(model.boxSends.all.length, 1);
  assert.equal(saved().messages.length, 1);
  // The hub saved it with the start: it's only ever asked about.
  assert.equal(posted().length, 0);
  const [m] = model.boxSends.all;
  assert.equal(m!.state!.state, "done");
  assert.equal("reason" in m!.state! && m!.state.reason, "not_written");
  assert.equal(hub.inspect().sends.length, 1);
});

test("after not now it waits 5 s, and a change of the agent gets one try", async (t) => {
  mock.timers.enable({ apis: ["setTimeout", "Date"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("recovering");
  const { model, posted } = await run(t, hub);
  const after = async (ms: number) => {
    mock.timers.tick(ms);
    await settle();
  };
  await model.compose("When you're up.");
  await settle();
  assert.equal(posted().length, 1);
  assert.equal(model.boxSends.all[0]!.state, undefined);
  await after(4999);
  assert.equal(posted().length, 1);
  await after(1);
  assert.equal(posted().length, 2);
  // The wait has doubled. A second one waits behind it, in order.
  await model.compose("And then this.");
  await after(8000);
  assert.equal(posted().length, 2);
  hub.boxes.recover();
  await settle();
  await after(999);
  assert.equal(posted().length, 2);
  await after(1);
  assert.deepEqual(
    posted().map((m) => "text" in m.payload && m.payload.text),
    ["When you're up.", "When you're up.", "When you're up.", "And then this."],
  );
  // The first started a turn; the second is held behind it.
  assert.deepEqual(
    model.boxSends.all.map((m) => [m.text, m.state?.state]),
    [["And then this.", "queued"]],
  );
  const held = posted()[2]!.heldMs;
  assert.ok(held >= 14_000 && held < 15_000, `${held}`);
});

test("a message the hub put off doesn't read as sending while it's tried again", async (t) => {
  mock.timers.enable({ apis: ["setTimeout", "Date"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("recovering");
  const { model, posted } = await run(t, hub);
  await model.compose("When you're up.");
  await settle();
  hub.holdSendRequests(true);
  mock.timers.tick(5000);
  await settle();
  assert.equal(posted().length, 2);
  assert.equal(model.boxSends.sendingNow(model, model.boxSends.all[0]!), false);
});

for (const reload of [false, true])
  test(`a delivered message the agent then refuses is shown again${reload ? ", also across a reload" : ""}`, async (t) => {
    const hub = boxHub("background");
    // The harness queues it and doesn't say it started on it.
    hub.boxes.failNext("waiting");
    let app = await run(t, hub);
    await app.model.compose("After this, the index.");
    await settle();
    const taken = app.model.boxSends.all[0]!.state!;
    assert.ok(taken.state === "done" && taken.outcome === "delivered");
    assert.ok(!boxDropped(taken));
    // The conversation has it, under the uid by which the app hides its own copy.
    assert.ok(taken.promptUid);
    assert.equal(
      app.model.page!.events.filter((e) => e.uid === taken.promptUid).length,
      1,
    );
    if (reload) app.model.dispose();
    hub.refuseWaiting();
    if (reload) app = await run(t, hub, app.storage);
    await settle();
    const [kept] = app.model.boxSends.all;
    const state = kept!.state!;
    assert.ok(state.state === "done" && state.outcome === "failed");
    assert.ok(state.version > taken.version);
    assert.ok(boxDropped(state));
    assert.equal(kept!.text, "After this, the index.");
  });

test("what's sent, shown and saved has only the newlines and tabs a box takes", async (t) => {
  // A request without a reply: its wait mustn't outlast the test.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = boxHub("background");
  hub.holdSendRequests(true);
  const app = await run(t, hub);
  app.model.setDraft("a\r\nb\rc\u0007\u001b\u007fd\te\u0085");
  await app.model.compose();
  await settle();
  const clean = "a\nb\ncd\te\u0085";
  assert.equal(app.model.boxSends.all[0]!.text, clean);
  assert.equal(app.saved().messages[0]!.text, clean);
  const { payload } = app.posted()[0]!;
  assert.equal("text" in payload && payload.text, clean);
  assert.equal(app.model.draft, "");
  // With nothing left, nothing is sent and the draft stays.
  app.model.setDraft("\u0007\r\n");
  await app.model.compose();
  await settle();
  assert.equal(app.model.boxSends.all.length, 1);
  assert.equal(app.model.draft, "\u0007\r\n");
});

test("one the hub put off can be cancelled, and its text is the draft again", async (t) => {
  const hub = boxHub("recovering");
  const app = await run(t, hub);
  await app.model.compose("When you're up.");
  await settle();
  const [m] = app.model.boxSends.all;
  assert.equal(app.model.boxSends.cancellable(app.model, m!), "yes");
  app.model.setDraft("Typed since.");
  app.model.boxSends.takeBack(app.model, m!);
  assert.equal(app.model.boxSends.all.length, 0);
  assert.equal(app.model.draft, "Typed since.\nWhen you're up.");
});

test("one that waits in the hub can be cancelled, and its text is the draft again", async (t) => {
  mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("working");
  const app = await run(t, hub);
  const of = () =>
    app.model.boxSends.cancellable(app.model, app.model.boxSends.all[0]!);
  await app.model.compose("/clear");
  await app.model.compose("And then this.");
  await settle();
  const [m] = app.model.boxSends.all;
  assert.equal(m!.state!.state, "queued");
  // Most go at once: a button that comes and goes would only flicker.
  mock.timers.tick(999);
  assert.equal(of(), undefined);
  mock.timers.tick(1);
  assert.equal(of(), "yes");
  assert.ok(!app.model.boxSends.unconfirmed(m!));
  app.model.setDraft("Typed since.");
  const back = app.model.boxSends.takeBack(app.model, m!);
  assert.equal(of(), "wait");
  void app.model.boxSends.takeBack(app.model, m!);
  await back;
  assert.deepEqual(
    app.sent.filter((m) => m.t === "send.cancel").map((x) => x.rid),
    [m!.rid],
  );
  assert.deepEqual(
    app.model.boxSends.all.map((m) => m.text),
    ["And then this."],
  );
  assert.equal(app.model.draft, "Typed since.\n/clear");
  assert.equal(app.saved().messages.length, 1);
});

test("a new agent's first message has no Cancel, nor has one from before a new pairing", async (t) => {
  mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => mock.timers.reset());
  for (const [special, want] of [
    [{}, "yes"],
    [{ first: true }, undefined],
    [{ elsewhere: true }, undefined],
  ] as const) {
    const hub = boxHub("working");
    const app = await run(t, hub);
    await app.model.compose("One.");
    await settle();
    app.model.dispose();
    const saved = app.saved();
    Object.assign(saved.messages[0]!, special);
    const later = await run(t, hub, app.storage);
    mock.timers.tick(1000);
    const [m] = later.model.boxSends.all;
    assert.equal(later.model.boxSends.cancellable(later.model, m!), want);
  }
});

test("one the agent got first stays, and one given back elsewhere waits there", async (t) => {
  mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("working");
  const app = await run(t, hub);
  await app.model.compose("One.");
  await settle();
  mock.timers.tick(1000);
  // The user goes to another page before the answer.
  let [m] = app.model.boxSends.all;
  const back = app.model.boxSends.takeBack(app.model, m!);
  app.model.route = "/";
  await back;
  const [left] = app.model.boxSends.all;
  assert.equal(
    left!.state!.state === "done" && left!.state!.outcome,
    "cancelled",
  );
  assert.equal(app.model.boxSends.cancellable(app.model, left!), undefined);
  assert.equal(app.model.draft, "");

  app.model.route = "/a/box:b-scenario/a-scenario";
  await settle();
  await app.model.compose("Two.");
  await settle();
  mock.timers.tick(1000);
  m = app.model.boxSends.all[1];
  hub.holdPageReplies("box.send.state", true);
  hub.setStatus("box:b-scenario", "a-scenario", "idle");
  await app.model.boxSends.takeBack(app.model, m!);
  assert.ok(app.sent.some((x) => x.t === "send.cancel" && x.rid === m!.rid));
  assert.equal(app.model.boxSends.all[1]!.text, "Two.");
  assert.equal(app.model.draft, "");
});

test("a try under way can't be cancelled, and neither can one that lost an answer", async (t) => {
  mock.timers.enable({ apis: ["setTimeout", "Date"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("recovering");
  const first = await run(t, hub);
  const of = (app: typeof first) =>
    app.model.boxSends.cancellable(app.model, app.model.boxSends.all[0]!);
  await first.model.compose("When you're up.");
  await settle();
  assert.equal(of(first), "yes");
  hub.holdSendRequests(true);
  mock.timers.tick(5000);
  await settle();
  assert.equal(first.posted().length, 2);
  assert.equal(of(first), "wait");
  first.model.boxSends.takeBack(first.model, first.model.boxSends.all[0]!);
  assert.equal(first.model.boxSends.all.length, 1);
  // The app goes without the answer: from now on the hub may have it, whatever it says next.
  first.model.dispose();
  const second = await run(t, hub, first.storage);
  assert.equal(of(second), undefined);
  hub.holdSendRequests(false);
  mock.timers.tick(60_000);
  await settle();
  assert.ok(second.model.boxSends.all[0]!.notNow);
  assert.equal(of(second), undefined);
});

/** What a waiting message's line says of it, and whether it has a Cancel. */
const line = ({ model }: { model: HubStore }, i: number) => {
  const m = model.boxSends.all[i]!;
  return [
    model.boxSends.sendingNow(model, m),
    model.boxSends.cancellable(model, m),
  ];
};

test("a message just sent reads sending from the first, with no Cancel", async (t) => {
  // A request without a reply: its wait mustn't outlast the test.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = boxHub("working");
  hub.holdSendRequests(true);
  const app = await run(t, hub);
  const one = app.model.compose("One.");
  // Before it's saved or posted.
  assert.equal(app.posted().length, 0);
  assert.deepEqual(line(app, 0), [true, undefined]);
  await one;
  await settle();
  // One behind it, which waits for the first's answer.
  await app.model.compose("Two.");
  await settle();
  assert.equal(app.posted().length, 1);
  assert.deepEqual(line(app, 1), [true, undefined]);
  hub.online(false);
  await settle();
  assert.deepEqual(line(app, 1), [false, "yes"]);
});

test("one behind a message the hub put off is held with it", async (t) => {
  const app = await run(t, boxHub("recovering"));
  await app.model.compose("One.");
  await settle();
  await app.model.compose("Two.");
  await settle();
  assert.deepEqual(line(app, 0), [false, "yes"]);
  assert.deepEqual(line(app, 1), [false, "yes"]);
});

/** A state saying that the agent has started on the app's first message. */
const startedOn = (app: Awaited<ReturnType<typeof run>>, promptUid: string) => {
  const m = app.model.boxSends.all[0]!;
  app.model.boxSends.receive(app.model, {
    t: "box.send.state",
    rid: m.rid,
    version: (m.state?.version ?? 0) + 1,
    at: Date.now(),
    state: "done",
    outcome: "delivered",
    receipt: ["acknowledged", "started"],
    promptUid,
  });
};

test("a message the agent started on waits for the conversation to show it, but not for ever", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = boxHub("working");
  const storage = new Map<string, unknown>();
  const app = await run(t, hub, storage);
  await app.model.compose("One.");
  await settle();
  // The conversation doesn't show it yet, as on a slow link.
  const before = app.model.boxSends.all[0]!;
  startedOn(app, "not-shown");
  // A confirmation from before the receipt must not send a second copy.
  await app.model.boxSends.again(app.model, before);
  assert.equal(app.model.boxSends.all[0]!.rid, before.rid);
  t.mock.timers.tick(9_999);
  assert.equal(app.model.boxSends.all.length, 1);
  // A later run of the app waits again, and lets it go.
  app.model.dispose();
  const next = await run(t, hub, storage);
  assert.equal(next.model.boxSends.all.length, 1);
  t.mock.timers.tick(10_000);
  assert.equal(next.model.boxSends.all.length, 0);
});

test("a message the conversation already shows goes once the agent starts on it", async (t) => {
  const hub = boxHub("working");
  const app = await run(t, hub);
  await app.model.compose("One.");
  await settle();
  const uid = app.model.page!.events.find((e) => e.uid)?.uid ?? "shown";
  hub.append(
    "box:b-scenario",
    "claude/a-scenario",
    "One.",
    undefined,
    true,
    uid,
  );
  await settle();
  startedOn(app, uid);
  assert.equal(app.model.boxSends.all.length, 0);
});

test("the first row of unknown sender after a message may be it while its copy stands", async (t) => {
  const hub = boxHub("working");
  const storage = new Map<string, unknown>();
  let app = await run(t, hub, storage);
  type User = Extract<TranscriptEvent, { kind: "user" }>;
  const row = async (id: number, from?: User["from"], uid?: string) => {
    hub.appendEvents("box:b-scenario", "claude/a-scenario", [
      {
        id: `${900000000 + id}:0`,
        kind: "user",
        source: "prompt",
        text: "One.",
        ...(from ? { from } : {}),
        ...(uid ? { uid } : {}),
      },
    ]);
    await settle();
  };
  const rows = () =>
    [...copied(app.model)].map((id) => Number(id.split(":")[0]) % 10);
  await row(1, {});
  hub.boxes.failNext("waiting");
  await app.model.compose("One.");
  await settle();
  await app.model.compose("Two.");
  await settle();
  await row(2, { agent: "a-2" });
  await row(3, { mixed: true });
  await row(4, {});
  await row(5, {});
  const [m, second] = app.model.boxSends.all;
  assert.equal(m!.state?.state, "queued");
  assert.deepEqual(rows(), []); // the agent can't have it yet
  const says = (rid: string, state: object) => {
    app.model.boxSends.receive(app.model, {
      t: "box.send.state",
      rid,
      version: (app.model.boxSends.all.at(-1)!.state?.version ?? 0) + 1,
      at: Date.now(),
      promptUid: `uid-${rid}`,
      ...state,
    } as BoxSendState);
  };
  says(m!.rid, { state: "sending" });
  assert.deepEqual(rows(), [4]);
  // Each message has a row of its own, also in the next run of the app.
  const two = second!.rid;
  says(two, { state: "sending" });
  assert.deepEqual(rows(), [4, 5]);
  app.model.dispose();
  app = await run(t, hub, storage);
  assert.deepEqual(rows(), [4, 5]);
  // Once the hub knows a message's own row, no other is held to be it.
  await row(4, undefined, `uid-${m!.rid}`);
  assert.deepEqual(rows(), [5]);
  for (const [outcome, may] of [
    ["unknown", [5]],
    ["unconfirmed", [5]],
    ["refused", []],
    ["cancelled", []],
  ] as const) {
    says(two, { state: "done", outcome });
    assert.deepEqual(rows(), may, outcome);
  }
  says(two, { state: "done", outcome: "unconfirmed" });
  app.model.boxSends.dismiss(app.model, app.model.boxSends.all.at(-1)!);
  assert.deepEqual(rows(), []);
});

test("with boxes off the message is kept, and the app says why it can't go", async (t) => {
  const hub = boxHub("working");
  const app = await run(t, hub);
  hub.boxes.off = "The hub listens on TCP.";
  await app.model.compose("One.");
  await settle();
  assert.equal(app.model.boxSends.all[0]!.rejected, undefined);
  assert.deepEqual(line(app, 0), [false, "yes"]);
  hub.restart();
  hub.online(true);
  await settle();
  assert.equal(app.model.boxSends.all.length, 1);
  assert.equal(
    boxHold(app.model, app.model.agent!),
    "Can't send yet. Boxes are off: The hub listens on TCP.",
  );
});

test("without a connection the copy stays, and waits anew once it's back", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const hub = boxHub("working");
  const app = await run(t, hub);
  await app.model.compose("One.");
  await settle();
  startedOn(app, "not-shown");
  t.mock.timers.tick(4_000);
  hub.online(false);
  await settle();
  t.mock.timers.tick(60_000);
  assert.equal(app.model.boxSends.all.length, 1);
  hub.online(true);
  await settle();
  t.mock.timers.tick(9_999);
  assert.equal(app.model.boxSends.all.length, 1);
  t.mock.timers.tick(1);
  assert.equal(app.model.boxSends.all.length, 0);
});

test("a message that goes out as the agent moves on after a /clear leaves no copy in the field", async (t) => {
  const hub = boxHub("working");
  const app = await run(t, hub);
  const { model } = app;
  const { update } = model.storage;
  for (const typed of ["next task", "next task, and more"]) {
    const held: (() => void)[] = [];
    model.storage.update = async (key, change) => {
      if (key === "boxSends")
        await new Promise<void>((done) => held.push(done));
      return update(key, change);
    };
    model.setDraft("next task");
    const going = model.compose("next task");
    await settle();
    const from = model.key;
    hub.clear("a-scenario");
    await settle();
    assert.notEqual(model.key, from);
    assert.equal(model.draft, "next task");
    const before = app.posted().length;
    const repeated = model.compose();
    await settle();
    if (typed !== model.draft) model.setDraft(typed);
    model.storage.update = update;
    for (const save of held) save();
    await Promise.all([going, repeated]);
    await settle();
    assert.equal(app.posted().length, before + 1);
    // What was written since is no copy.
    assert.equal(model.draft, typed === "next task" ? "" : typed);
  }
  assert.equal(app.posted().length, 2);
});

test("after the field clears the same words can go again while the empty draft is saving", async (t) => {
  const app = await run(t, boxHub("working"));
  const { model } = app;
  model.setDraft("again");
  const { set } = model.storage;
  let release!: () => void;
  const held = new Promise<void>((done) => (release = done));
  model.storage.set = async (key, value) => {
    if (key === "drafts") await held;
    return set(key, value);
  };
  const first = model.compose();
  await settle();
  assert.equal(model.draft, "");
  model.setDraft("again");
  const second = model.compose();
  release();
  await Promise.all([first, second]);
  await settle();
  assert.equal(new Set(app.posted().map((m) => m.rid)).size, 2);
  assert.equal(model.draft, "");
});

test("a message the device can't save keeps its comments", async (t) => {
  const hub = boxHub("background");
  const app = await run(t, hub);
  app.model.boxes = app.model.boxes.map((b) => ({ ...b, kind: "host" }));
  app.model.boxSupport = {
    ...app.model.boxSupport!,
    comments: { bytes: 1000, count: 5 },
  };
  const a = app.model.agent!;
  keepComment(app.model, a, {
    id: "c1",
    path: "/w/f",
    ...quote(["one"], 1, 1),
    seenAt: 1,
    text: "why",
  });
  app.model.setDraft("look");
  hub.online(false);
  await settle();
  app.model.storage.update = async (key: string) => key !== "boxSends";
  await app.model.compose();
  assert.equal(commentsOf(app.model, a)[0]?.text, "why");
  assert.equal(app.model.draft, "look");
  assert.deepEqual(app.model.boxSends.all, []);
});

test("a held message that another run has taken out of the store isn't posted", async (t) => {
  const hub = boxHub("background");
  const { model, posted, saved, storage } = await run(t, hub);
  hub.online(false);
  await model.compose("Cancelled there.");
  await settle();
  assert.equal(saved().messages.length, 1);
  // Another tab's Cancel, of which this one is told nothing.
  storage.set("boxSends", { ...saved(), messages: [] });
  hub.online(true);
  await settle();
  assert.deepEqual(posted(), []);
  assert.deepEqual(model.boxSends.all, []);
  assert.deepEqual(saved().messages, []);
});

test("sending one again tells the other tabs that the old one is gone", async (t) => {
  const rid = `b${"6".repeat(64)}`;
  const old = {
    box: "b-scenario",
    agent: "a-scenario",
    run: "j-scenario",
    rid,
    text: "one",
    createdAt: 1,
    posted: true,
    rejected: "not_found",
  };
  const storage = new Map<string, unknown>([
    ["boxSends", { since: 0, messages: [old] }],
  ]);
  const { model } = await run(t, boxHub("background"), storage);
  const told: string[] = [];
  model.storage.tellRemoved = (ids) => void told.push(...ids);
  await model.boxSends.again(model, model.boxSends.all[0]!);
  // Theirs still offers to send it again, which would send it a second time.
  assert.deepEqual(told, [rid]);
});

test("deletion in another tab drops only this box, including offline work", async (t) => {
  const { model, saved, posted } = await run(t, boxHub("working"));
  const receive = (msg: object) =>
    (model as unknown as { receive(m: object): void }).receive(msg);
  model.boxSupport = { ...model.boxSupport!, delete: true };
  model.searchHistory();
  await settle();
  assert.ok(model.history.some((row) => row.m === "box:b-scenario"));
  model.online = false;
  await model.compose("First line");
  await model.compose("Second line");
  assert.equal(model.boxSends.unsent, 2);
  assert.equal(model.resume().agents, undefined);
  const key = model.draftKey;
  const page = model.pages.get(key);
  model.drafts = {
    [key]: "secret",
    ["comments:" + key]: "note",
    "box:b-scenario2/a": "neighbor",
    "box:host/a": "host",
  };
  const b = model.boxes.find((b) => b.box === "b-scenario")!;
  receive({
    t: "agents.delta",
    v: 100,
    remove: [model.agent],
    boxUpsert: [{ ...b, phase: "deleting" }],
  });
  await settle();
  assert.equal(model.route, "/a/box:b-scenario/a-scenario");
  const deleting =
    "Box agent-working is being deleted. Its conversations are gone.";
  assert.equal(model.deletedBox, deleting);
  assert.ok(!model.history.some((row) => row.m === "box:b-scenario"));
  assert.equal(model.boxSends.unsent, 0);
  assert.equal(saved().messages.length, 0);
  assert.match(
    model.error!,
    /Box agent-working is being deleted, so 2 messages weren't sent/,
  );
  assert.deepEqual(model.drafts, {
    "box:b-scenario2/a": "neighbor",
    "box:host/a": "host",
  });
  assert.equal(model.pages.has(key), false);
  receive({
    t: "agents.delta",
    v: 101,
    boxUpsert: [
      {
        ...b,
        phase: "deleting",
        reason: "delete_files",
        deletion: { why: "Home changed", left: ["/trial/home"] },
      },
    ],
  });
  assert.equal(
    model.deletedBox,
    "Box agent-working wasn't fully deleted. Its conversations are gone. Try again from the list of agents.",
  );
  assert.equal(
    model.error,
    "Box agent-working wasn't fully deleted. 2 messages weren't sent.",
  );
  receive({ t: "agents.delta", v: 102, boxRemove: [b.box] });
  assert.match(
    model.error,
    /Box agent-working was deleted, so 2 messages weren't sent/,
  );
  model.error = "";
  receive({
    t: "conv.page",
    ...page,
    m: "box:b-scenario",
    key: key.split("/")[1],
  });
  assert.equal(model.pages.has(key), false);
  assert.equal(
    model.boxes.some((x) => x.box === b.box),
    false,
  );
  assert.equal(model.deletedBox, "Box agent-working was deleted.");
  assert.equal(model.error, "");
  assert.equal(posted().length, 0);
});

test("a pending Delete shows in the conversation and hides Start until refused", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("agent-ended-stopped-box");
  const { model } = await run(t, hub);
  const a = model.agent!;
  const b = model.boxes.find((b) => b.box === a.box!.box)!;
  const line = () => {
    const held = boxHold(model, a);
    return composerLine(model, a, { held, hint: held });
  };
  model.askRequest = async (q) => ({
    t: "err" as const,
    re: q.id,
    code: "not_found" as const,
    msg: "not_found",
  });
  assert.equal(line()?.show, "start-box");
  const sent = model.boxAsks.remove(model, b);
  assert.equal(model.deletedBox, undefined);
  assert.equal(conversationBoxNote(model, b), "Deleting…");
  assert.equal(line(), undefined);
  await sent;
  assert.equal(conversationBoxNote(model, b), "Stopped");
  assert.equal(line()?.show, "start-box");
});

test("deletion shows from the press while Start finishes and until the hub reports a failure", async (t) => {
  const hub = new MockHub(fixtures);
  hub.boxes.load("starting");
  const { model } = await run(t, hub);
  model.route = "/";
  model.boxSupport = { ...model.boxSupport!, delete: true };
  const receive = (msg: object) =>
    (model as unknown as { receive(m: object): void }).receive(msg);
  const box = () => model.boxes.find((b) => b.box === "b-scenario")!;
  const heading = () => boxNote(box(), false, model.boxAsks.pending(box()));
  model.askRequest = async (q) => ({ t: "ok" as const, re: q.id });
  assert.equal(box().phase, "starting");
  const sent = model.boxAsks.remove(model, box());
  assert.equal(heading(), "Deleting…");
  receive({
    t: "agents.delta",
    v: 100,
    boxUpsert: [{ ...box(), phase: "running" }],
  });
  await sent;
  assert.equal(heading(), "Deleting…");
  receive({
    t: "agents.delta",
    v: 101,
    boxUpsert: [
      {
        ...box(),
        phase: "deleting",
        reason: "delete_files",
        deletion: { why: "Home changed", left: ["/trial/home"] },
      },
    ],
  });
  assert.equal(heading(), "Not deleted");
  model.askRequest = async () => undefined;
  const retry = model.boxAsks.remove(model, box());
  receive({ t: "agents.delta", v: 102, boxRemove: ["b-other"] });
  assert.equal(heading(), "Deleting…");
  await retry;
  assert.equal(heading(), "Not deleted");
});

test("a missed deletion is learned from the next snapshot and a lost reply never repeats the request", async (t) => {
  const { model } = await run(t, boxHub("working"));
  model.boxSupport = { ...model.boxSupport!, delete: true };
  const b = model.boxes.find((b) => b.box === "b-scenario")!;
  const requests: ClientMessage[] = [];
  model.askRequest = async (m) => {
    requests.push(m);
    return undefined;
  };
  const sent = model.boxAsks.remove(model, b);
  assert.equal(conversationBoxNote(model, b), "Deleting…");
  assert.ok(boxHold(model, model.agent!));
  await Promise.all([sent, model.boxAsks.remove(model, b)]);
  assert.equal(model.boxAsks.pending(b), undefined);
  assert.equal(boxHold(model, model.agent!), "");
  assert.equal(
    model.boxAsks.failure({ ...b }),
    "No answer from the hub. If this box is still here once you're connected, delete it again from ⋯.",
  );
  assert.equal(requests.length, 1);
  assert.equal(requests[0]!.t, "box.delete");
  model.drafts = { [model.draftKey]: "gone" };
  (model as unknown as { receive(m: object): void }).receive({
    t: "agents.snapshot",
    v: 101,
    agents: [],
    boxes: [],
  });
  await settle();
  assert.equal(model.deletedBox, "Box agent-working was deleted.");
  assert.deepEqual(model.drafts, {});
  model.route = "/a/box:b-old/old";
  assert.equal(model.deletedBox, "This box was deleted.");
  model.route = "/a/box:host/old";
  assert.equal(model.deletedBox, undefined);
  assert.equal(requests.length, 1);
});

test("a comment on a box's change waits for a hub that does box changes", async (t) => {
  for (const boxes of [false, true]) {
    const hub = boxHub("background");
    // An older hub does Host's changes, and none of a box's.
    hub.boxes.load("host");
    hub.changes.boxes = boxes;
    const storage = new Map<string, unknown>([
      [
        "boxSends",
        {
          since: 0,
          messages: [
            {
              box: "b-scenario",
              agent: "a-scenario",
              run: "j-scenario",
              rid: `b${"7".repeat(64)}`,
              text: "Look.",
              createdAt: Date.now(),
              comments: [
                {
                  id: "c",
                  path: "a.go",
                  line: 1,
                  lines: ["x"],
                  seenAt: 1,
                  text: "Why?",
                  hash: 0,
                  of: 0,
                  change: { id: "c1", revision: 1, marks: "+" },
                },
              ],
            },
          ],
        },
      ],
    ]);
    const { model, posted } = await run(t, hub, storage);
    assert.equal(posted().length, boxes ? 1 : 0);
    if (!boxes) {
      assert.equal(model.boxSends.all[0]!.rejected, "no_changes");
      assert.equal(model.boxSends.all[0]!.text, "Look.");
    }
    model.dispose();
  }
});

const driverOf = (model: HubStore) =>
  model.agents.find((a) => a.term === "a-scenario")!.driver!;
/** What each post asked: its text, the run it named, and whether to resume from it. */
const asked = (posted: BoxSend[]) =>
  posted.map((m) => {
    const q = m as Extract<BoxSend, { kind: "text" }>;
    return [q.payload.text, q.aim.run, q.resume ?? false];
  });
/** The run the hub holds each message for. */
const heldFor = (hub: MockHub) =>
  hub.inspect().sends.map((s) => (s.request.aim as { run: string }).run);
const listed = (hub: MockHub) =>
  hub.inspect().agents.find((a) => a.term === "a-scenario")!.driver!.run;

test("Send to an ended agent asks the hub to resume it, in the one request", async (t) => {
  const hub = boxHub("ended");
  let unlisted = false;
  // The list never says that the agent goes again.
  const { model, sent, posted } = await run(
    t,
    hub,
    undefined,
    (m) => unlisted && m.t === "agents.delta",
  );
  const before = driverOf(model).run;
  unlisted = true;
  await model.compose("Go on.");
  await settle();
  await model.compose("And this.");
  await settle();
  assert.equal(driverOf(model).run, before);
  assert.ok(!sent.some((m) => m.t === "agent.resume"));
  assert.deepEqual(asked(posted()), [
    ["Go on.", before, true],
    ["And this.", before, true],
  ]);
  // One run, which holds both.
  const next = listed(hub);
  assert.notEqual(next, before);
  assert.deepEqual(heldFor(hub), [next, next]);
});

test("the reply names the run that holds the message", async (t) => {
  const hub = boxHub("ended");
  const app = await run(t, hub);
  // The process isn't ready, so the message waits in the hub.
  hub.boxes.failNext("init_silent");
  await app.model.compose("Go on.");
  await settle();
  const [m] = app.model.boxSends.all;
  assert.equal(m!.state!.state, "queued");
  assert.equal(m!.run, listed(hub));
  assert.equal(m!.resumes, undefined);
  assert.equal(app.saved().messages[0]!.run, listed(hub));
});

test("where the reply that named the run is lost, the message isn't said to have missed it", async (t) => {
  const hub = boxHub("ended");
  // The answer to a post, not what the hub pushes of the same message.
  const reply = (m: ClientMessage | HubMessage) =>
    m.t === "box.send.state" && !!m.re;
  // Delivered, and the harness doesn't say it started on it.
  hub.boxes.failNext("waiting");
  const first = await run(t, hub, undefined, reply);
  await first.model.compose("Go on.");
  await settle();
  first.model.dispose();
  const later = await run(t, hub, first.storage, reply);
  const [m] = later.model.boxSends.all;
  assert.equal(m!.state!.state, "done");
  assert.ok(m!.resumes);
  assert.ok(!runOver(later.model.agent, m!));
});

for (const [failure, why] of [
  [
    "session_held",
    "Not sent: this conversation is open in another Claude Code, perhaps in a terminal. Close it there first.",
  ],
  [
    "scan_failed",
    "Not sent: noclip couldn’t check what else uses this session.",
  ],
] as const)
  test(`a resume refused as ${failure} leaves the message unsent, saying why`, async (t) => {
    const hub = boxHub("ended");
    const { model, posted } = await run(t, hub);
    const before = driverOf(model).run;
    hub.boxes.failNext(failure);
    await model.compose("Go on.");
    await settle();
    const [m] = model.boxSends.all;
    assert.deepEqual(m!.notResumed, { text: why });
    assert.equal(m!.state, undefined);
    assert.equal(model.boxSends.unsent, 0);
    assert.equal(model.draft, "");
    assert.equal(hub.inspect().sends.length, 0);
    assert.equal(listed(hub), before);
    // Send again asks again.
    await model.boxSends.again(model, m!);
    await settle();
    assert.equal(posted().length, 2);
    assert.notEqual(listed(hub), before);
    assert.equal(hub.inspect().sends.length, 1);
  });

test("a resume refused for want of a login leaves the message unsent, in the hub's words", async (t) => {
  const { model } = await run(t, boxHub("ended"));
  const msg = "box work has no Codex login. Copy it in the box's ⋯.";
  assert.equal(
    resumeRefused(
      model,
      { box: "b-scenario", agent: "a-scenario" },
      {
        t: "err",
        re: "1",
        code: "box_unavailable",
        msg,
        detail: { reason: "recovering" },
      },
    ),
    `Not sent: ${msg}`,
  );
});

test("after an incomplete check only Send anyway resumes", async (t) => {
  const hub = boxHub("ended");
  const { model, posted } = await run(t, hub);
  hub.boxes.failNext("scan_incomplete");
  await model.compose("Go on.");
  await settle();
  const [m] = model.boxSends.all;
  assert.deepEqual(m!.notResumed, {
    text: "Not sent yet: noclip couldn’t check every program. If this conversation is still open somewhere, messages can get lost.",
    anyway: true,
  });
  await model.boxSends.again(model, m!, true);
  await settle();
  assert.deepEqual(
    posted().map(
      (q) => !!(q as { acceptIncompleteScan?: true }).acceptIncompleteScan,
    ),
    [false, true],
  );
  assert.equal(hub.inspect().sends.length, 1);
});

test("offline, Send resumes nothing until the connection is back, and Cancel means never", async (t) => {
  const hub = boxHub("ended");
  const { model, posted } = await run(t, hub);
  const before = driverOf(model).run;
  hub.online(false);
  await settle();
  await model.compose("Not this.");
  await settle();
  const [m] = model.boxSends.all;
  assert.equal(model.boxSends.cancellable(model, m!), "yes");
  await model.boxSends.takeBack(model, m!);
  assert.equal(model.draft, "Not this.");
  hub.online(true);
  await settle();
  assert.equal(posted().length, 0);
  assert.equal(listed(hub), before);

  hub.online(false);
  await settle();
  await model.compose("This.");
  await settle();
  assert.equal(listed(hub), before);
  hub.online(true);
  await settle();
  assert.equal(posted().length, 1);
  assert.notEqual(listed(hub), before);
});

for (const [when, gone] of [
  ["before the hub has the request", "box.send"],
  ["before the answer", "box.send.state"],
] as const)
  test(`an app closed ${when} sends the message when it next opens, once`, async (t) => {
    const hub = boxHub("ended");
    const first = await run(t, hub, undefined, (m) => m.t === gone);
    await first.model.compose("Go on.");
    await settle();
    const made = listed(hub);
    first.model.dispose();
    await settle();
    const later = await run(t, hub, first.storage);
    await settle();
    assert.equal(hub.inspect().sends.length, 1);
    assert.deepEqual(heldFor(hub), [listed(hub)]);
    if (gone === "box.send.state") assert.equal(listed(hub), made);
    assert.equal(later.model.boxSends.all.filter((m) => !m.state).length, 0);
  });

test("the run and the state that the reply brings are saved together", async (t) => {
  const hub = boxHub("ended");
  hub.boxes.failNext("init_silent");
  const saves: SavedBoxSends[] = [];
  const storage = new (class extends Map<string, unknown> {
    override set(key: string, data: unknown) {
      if (key === "boxSends") saves.push(data as SavedBoxSends);
      return super.set(key, data);
    }
  })();
  const { model } = await run(t, hub, storage);
  const before = driverOf(model).run;
  await model.compose("Go on.");
  await settle();
  assert.equal(saves.at(-1)!.messages[0]!.run, listed(hub));
  // As the app may be closed after any of them: what's posted again is what was posted.
  for (const { messages } of saves)
    for (const m of messages)
      assert.ok(m.state || (m.run === before && m.resumes));
});

/** A hub from before Send resumes: its welcome says nothing of it. */
const older = (old: () => boolean) => (m: ClientMessage | HubMessage) => {
  if (old() && m.t === "welcome") delete m.boxes!.sendResumes;
  return false;
};
test("a hub from before Send resumes is promised nothing and sent no message to an ended agent", async (t) => {
  const hub = boxHub("ended");
  let old = false;
  const { model, posted } = await run(
    t,
    hub,
    undefined,
    older(() => old),
  );
  const a = () => model.agent!;
  assert.ok(resumeOffered(model, a()));
  hub.online(false);
  await settle();
  await model.compose("Go on.");
  await settle();
  // The hub comes back as an earlier version.
  old = true;
  hub.online(true);
  await settle();
  assert.equal(posted().length, 0);
  const [m] = model.boxSends.all;
  assert.equal(m!.notResumed!.text, "Not sent: reload noclip first.");
  assert.equal(m!.text, "Go on.");
  assert.ok(!resumeOffered(model, a()));
  const held = boxHold(model, a());
  assert.equal(held, "Reload noclip to send to this agent");
  assert.equal(composerLine(model, a(), { hint: held, held })!.show, "hint");
});

test("one such a hub may have had is still posted, to learn what became of it", async (t) => {
  const hub = boxHub("ended");
  const first = await run(t, hub, undefined, (m) => m.t === "box.send");
  await first.model.compose("Go on.");
  await settle();
  first.model.dispose();
  const later = await run(
    t,
    hub,
    first.storage,
    older(() => true),
  );
  await settle();
  assert.equal(later.posted().length, 1);
  const [m] = later.model.boxSends.all;
  assert.equal(m!.state!.state, "done");
  assert.equal(m!.text, "Go on.");
});

test("a message too old to be taken resumes nothing, and a fresh one behind it does", async (t) => {
  mock.timers.enable({ apis: ["Date"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("ended");
  const { model } = await run(t, hub);
  const before = driverOf(model).run;
  hub.online(false);
  await settle();
  await model.compose("Long ago.");
  await settle();
  mock.timers.tick(31 * 60_000);
  hub.online(true);
  await settle();
  assert.equal(model.boxSends.all[0]!.state?.state, "done");
  assert.equal(listed(hub), before);

  hub.online(false);
  await settle();
  await model.compose("Old.");
  await settle();
  mock.timers.tick(31 * 60_000);
  await model.compose("Fresh.");
  await settle();
  hub.online(true);
  await settle();
  assert.notEqual(listed(hub), before);
  assert.deepEqual(
    hub
      .inspect()
      .sends.map((s) => [
        (s.request.payload as { text: string }).text,
        s.state.state === "done" && "reason" in s.state && s.state.reason,
      ]),
    [
      ["Long ago.", "held_too_long"],
      ["Old.", "held_too_long"],
      ["Fresh.", false],
    ],
  );
});

test("a resume with no certain answer is asked again by the same message, which starts one run", async (t) => {
  mock.timers.enable({ apis: ["setTimeout", "Date"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("ended");
  const { model, posted } = await run(t, hub);
  hub.boxes.failNext("start_unknown");
  await model.compose("Go on.");
  await settle();
  const made = listed(hub);
  mock.timers.tick(5000);
  await settle();
  assert.equal(posted().length, 2);
  assert.equal(posted()[0]!.rid, posted()[1]!.rid);
  assert.equal(listed(hub), made);
  assert.deepEqual(heldFor(hub), [made]);
});

test("a box still recovering is waited for, and the message can be cancelled meanwhile", async (t) => {
  mock.timers.enable({ apis: ["setTimeout", "Date"] });
  t.after(() => mock.timers.reset());
  const hub = boxHub("ended");
  hub.boxes.restart();
  const app = await run(t, hub);
  await app.model.compose("Go on.");
  await settle();
  assert.deepEqual(line(app, 0), [false, "yes"]);
  hub.boxes.recover();
  await settle();
  mock.timers.tick(5000);
  await settle();
  assert.equal(hub.inspect().sends.length, 1);
});

test("a box that needs a restart is said of the message, which doesn't read as sending", async (t) => {
  const hub = boxHub("ended");
  const { model } = await run(t, hub);
  hub.online(false);
  await settle();
  await model.compose("Go on.");
  await settle();
  hub.boxes.boxes.find((b) => b.box === "b-scenario")!.router = "restart";
  hub.online(true);
  await settle();
  assert.match(model.boxSends.all[0]!.notResumed!.text, /^Not sent: /);
});

test("two presses before the field is cleared are one message to an ended agent, and one resume", async (t) => {
  const hub = boxHub("ended");
  const app = await run(t, hub);
  app.model.setDraft("Go on.");
  const before = listed(hub);
  await Promise.all([app.model.compose(), app.model.compose()]);
  await settle();
  assert.equal(app.posted().length, 1);
  assert.equal(hub.inspect().sends.length, 1);
  const made = listed(hub);
  assert.notEqual(made, before);
  assert.deepEqual(heldFor(hub), [made]);
});

test("a message to a running agent, posted after it was stopped elsewhere, doesn't revive it", async (t) => {
  const hub = boxHub("background");
  // The post never reaches the hub, and the app is closed.
  const first = await run(t, hub, undefined, (m) => m.t === "box.send");
  await first.model.compose("For a running agent.");
  await settle();
  first.model.dispose();
  const ended = listed(hub);
  hub.boxes.scene("a-scenario", {
    driver: { state: "stopped", run: ended, resume: true },
    status: "unknown",
  });
  const later = await run(t, hub, first.storage);
  await settle();
  assert.deepEqual(asked(later.posted()), [
    ["For a running agent.", ended, false],
  ]);
  const [m] = later.model.boxSends.all;
  const state = m!.state!;
  assert.ok(state.state === "done" && state.outcome === "refused");
  assert.equal(state.reason, "agent_gone");
  assert.equal(m!.text, "For a running agent.");
  assert.equal(driverOf(later.model).state, "stopped");
  assert.equal(listed(hub), ended);
});

test("a message refused for itself isn't said to have failed to resume", async (t) => {
  const hub = boxHub("ended");
  const { model } = await run(t, hub);
  const ask = model.askRequest.bind(model);
  // As the hub refuses a comment on a revision that no device has.
  model.askRequest = async (m) =>
    m.t === "box.send"
      ? { t: "err", re: m.id, code: "not_found", msg: "not_found" }
      : ask(m);
  await model.compose("Look at this.");
  await settle();
  const [m] = model.boxSends.all;
  assert.equal(m!.rejected, "not_found");
  assert.equal(m!.notResumed, undefined);
});
