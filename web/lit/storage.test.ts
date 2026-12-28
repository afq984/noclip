import { test } from "node:test";
import assert from "node:assert/strict";
import { setImmediate } from "node:timers";
import { LocalData } from "./storage.ts";

test("the synchronous draft journal survives navigation before the IndexedDB debounce", (t) => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  const memory = new Map<string, string>();
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    value: {
      getItem: (key: string) => memory.get(key) ?? null,
      setItem: (key: string, value: string) => memory.set(key, value),
    },
  });
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, "localStorage", previous);
    else Reflect.deleteProperty(globalThis, "localStorage");
  });
  const first = new LocalData();
  memory.set(
    "hub-lit-draft-recovery",
    '{"local/claude/fixture":"previous draft"}',
  );
  assert.deepEqual(first.draftJournal(), {
    "local/claude/fixture": "previous draft",
  });
  first.journalDrafts({ "local/claude/fixture": "just typed" });
  assert.deepEqual(new LocalData().draftJournal(), {
    "local/claude/fixture": "just typed",
  });
  first.journalDrafts({ "local/claude/fixture": "" });
  assert.deepEqual(new LocalData().draftJournal(), {
    "local/claude/fixture": "",
  });
  memory.set("hub-lit-draft-recovery", "bad JSON");
  assert.equal(first.draftJournal(), undefined);
});

test("a page's write of some drafts leaves what another page has written", (t) => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  const memory = new Map<string, string>();
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    value: {
      getItem: (key: string) => memory.get(key) ?? null,
      setItem: (key: string, value: string) => memory.set(key, value),
    },
  });
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, "localStorage", previous);
    else Reflect.deleteProperty(globalThis, "localStorage");
  });
  const one = new LocalData(),
    other = new LocalData();
  // Neither has heard of the other's: each passes only what it holds itself.
  one.journalDrafts({ a: "one's", c: "both had" }, ["a", "c"]);
  other.journalDrafts({ b: "other's" }, ["b"]);
  assert.deepEqual(one.draftJournal(), {
    a: "one's",
    b: "other's",
    c: "both had",
  });
  one.journalDrafts({ a: "one's" }, ["c"]);
  assert.deepEqual(one.draftJournal(), { a: "one's", b: "other's" });
});

test("a page opened before a pairing ended writes nothing back", (t) => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  const memory = new Map<string, string>();
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    value: {
      getItem: (key: string) => memory.get(key) ?? null,
      setItem: (key: string, value: string) => memory.set(key, value),
      removeItem: (key: string) => memory.delete(key),
    },
  });
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, "localStorage", previous);
    else Reflect.deleteProperty(globalThis, "localStorage");
  });
  const here = new LocalData(),
    other = new LocalData();
  here.journalDrafts({ a: "draft" });
  here.end();
  assert.equal(memory.get("hub-lit-draft-recovery"), undefined);
  other.journalDrafts({ a: "written back" });
  here.journalDrafts({ a: "while deleting" });
  assert.equal(memory.get("hub-lit-draft-recovery"), undefined);
  assert.equal(new LocalData().unfinished, true);
  assert.equal(other.stale, false);
  here.ended();
  assert.equal(other.stale, true);
  assert.equal(here.stale, false);
  other.journalDrafts({ a: "written back" });
  assert.equal(memory.get("hub-lit-draft-recovery"), undefined);
  here.journalDrafts({ a: "the next pairing's" });
  assert.deepEqual(new LocalData().draftJournal(), { a: "the next pairing's" });
});

/** An IndexedDB whose connections can be closed by the browser, take nothing, or go silent. */
function database(t: { after: (fn: () => void) => void }) {
  const rows = new Map<string, unknown>();
  const fake = {
    rows,
    opened: 0,
    broken: false,
    silent: false,
    /** The writes made while silent, in the order they were made. */
    held: [] as (() => void)[],
    close: () => {},
  };
  const open = () => {
    fake.opened++;
    let closed = false;
    fake.close = () => (closed = true);
    const result = {
      transaction() {
        if (closed || fake.broken)
          throw new DOMException("The connection is closing.");
        const tx = {
          oncomplete: undefined as (() => void) | undefined,
          onabort: undefined as (() => void) | undefined,
          abort: () => tx.onabort?.(),
          objectStore: () => ({
            put(value: unknown, key: string) {
              const done = () => {
                rows.set(key, value);
                tx.oncomplete?.();
              };
              if (fake.silent) fake.held.push(done);
              else setImmediate(done);
            },
            get(key: string) {
              const r = {
                result: undefined as unknown,
                onsuccess: () => {},
              };
              setImmediate(() => {
                r.result = rows.get(key);
                r.onsuccess();
              });
              return r;
            },
          }),
        };
        return tx;
      },
    };
    const request = { result, onsuccess: () => {} };
    setImmediate(() => request.onsuccess());
    return request;
  };
  const previous = Object.getOwnPropertyDescriptor(globalThis, "indexedDB");
  Object.defineProperty(globalThis, "indexedDB", {
    configurable: true,
    value: { open },
  });
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, "indexedDB", previous);
    else Reflect.deleteProperty(globalThis, "indexedDB");
  });
  return fake;
}

test("a connection the browser closed is opened again, and writes keep their order", async (t) => {
  const fake = database(t);
  const storage = new LocalData();
  assert.equal(await storage.set("a", 1), true);
  fake.close();
  assert.equal(await storage.get("a"), 1);
  fake.close();
  const both = [storage.set("a", 2), storage.set("a", 3)];
  assert.deepEqual(await Promise.all(both), [true, true]);
  assert.equal(fake.rows.get("a"), 3);
  assert.equal(fake.opened, 3);
  assert.equal(storage.warning, "");
});

test("a write the store won't take answers false and says so", async (t) => {
  const fake = database(t);
  const storage = new LocalData();
  fake.broken = true;
  assert.equal(await storage.set("a", 1), false);
  assert.match(storage.warning, /Couldn't save/);
  // Nothing read is better than "nothing saved".
  await assert.rejects(storage.get("a"));
  fake.broken = false;
  assert.equal(await storage.set("a", 2), true);
  assert.equal(storage.warning, "");
});

test("a write without an answer is waited for, unless the caller gives a limit", async (t) => {
  const fake = database(t);
  const storage = new LocalData();
  await storage.set("a", 0);
  fake.silent = true;
  let answer: boolean | undefined;
  const unlimited = storage.set("a", 1).then((done) => (answer = done));
  assert.equal(await storage.set("b", 1, 100), false);
  assert.match(storage.warning, /Couldn't save/);
  assert.equal(answer, undefined);
  fake.silent = false;
  // The browser runs overlapping writes in the order they were made.
  for (const done of fake.held) done();
  assert.equal(await unlimited, true);
  assert.equal(await storage.set("a", 2), true);
  assert.equal(fake.rows.get("a"), 2);
  assert.equal(storage.warning, "");
});

test("several values are rewritten from what all of them held", async (t) => {
  database(t);
  const storage = new LocalData();
  await storage.set("a", 1);
  await storage.set("b", 2);
  const done = await storage.rewrite(["a", "b"], ({ a, b }) => ({
    a: b,
    b: a,
  }));
  assert.equal(done, true);
  assert.deepEqual([await storage.get("a"), await storage.get("b")], [2, 1]);
});

test("a write that throws on the way answers false, and throws no further", async (t) => {
  database(t);
  const storage = new LocalData();
  const logged = t.mock.method(console, "error", () => {});
  const fault = new DOMException("No room.", "UnknownError");
  const full = () => {
    throw fault;
  };
  assert.equal(await storage.update("a", full), false);
  assert.match(storage.warning, /Couldn't save/);
  assert.equal(await storage.rewrite(["a", "b"], full), false);
  assert.deepEqual(
    logged.mock.calls.map((call) => call.arguments[0]),
    [fault, fault],
  );
});

test("a draft of only files is unsent too", async () => {
  const storage = new LocalData();
  storage.get = (async (key: string) =>
    key === "boxFiles"
      ? { "box:host/claude/a": [{ name: "a.md" }] }
      : undefined) as typeof storage.get;
  assert.equal(await storage.unsent(), "your drafts");
});
