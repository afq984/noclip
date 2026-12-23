import { test } from "node:test";
import assert from "node:assert/strict";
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
