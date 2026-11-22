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
