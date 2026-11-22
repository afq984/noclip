import { Session, mockAuth } from "../client/index.ts";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setImmediate } from "node:timers/promises";
import { MockHub } from "../shared/mockhub.ts";
import type { Fixtures } from "../shared/mockhub.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";
import { HubStore, echoCovered, lastPrompt, mergeEvents } from "./model.ts";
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
const settle = async () => {
  for (let i = 0; i < 8; i++) await setImmediate();
};
async function setup(
  t: { after: (fn: () => void) => void },
  route = "/a/local/claude",
) {
  const hub = new MockHub(fixtures);
  const model = new HubStore();
  model.route = route;
  t.after(() => model.dispose());
  await model.start(new Session(hub.transport(), mockAuth, model.resume));
  await settle();
  return { model, hub };
}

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
    await write(key, value);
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
    await save(key, value);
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
    await settle();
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
  await settle();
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
