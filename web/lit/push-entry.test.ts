import { test } from "node:test";
import assert from "node:assert/strict";
import { PushEntry } from "./push-entry.ts";
import type { Agent, Ask } from "../shared/protocol.ts";
const ask: Ask = {
  id: "one",
  hash: "hash",
  exact: "exact",
  kind: "permission",
  parsed: true,
  title: "Run tests?",
  options: [{ n: "1", key: "1", label: "Yes", role: "approve" }],
  openedAt: 0,
  asOf: 0,
};
const agent = (dialog?: Ask): Agent => ({
  m: "local",
  term: "one",
  name: "one",
  kind: "claude",
  status: "blocked",
  since: 0,
  completionSeq: 0,
  queued: 0,
  stale: false,
  asOf: 0,
  ...(dialog ? { ask: dialog } : {}),
});
for (const state of ["live", "changed", "gone"] as const)
  test(`push hand-off reconciles ${state}`, () => {
    const entry = new PushEntry();
    entry.open({ t: "push.open", url: "/a/local/one", ask });
    assert.equal(entry.checking, true);
    assert.equal(entry.preview("/a/local/one")?.ask?.id, ask.id);
    entry.reconcile([
      agent(
        state === "gone"
          ? undefined
          : state === "changed"
            ? { ...ask, id: "two" }
            : ask,
      ),
    ]);
    assert.equal(entry.value?.phase, state);
    assert.equal(entry.pending, false);
    entry.dispose();
  });
test("unconfirmed push becomes holdable after three seconds; malformed copies are ignored", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const entry = new PushEntry();
  entry.open({ t: "push.open", url: "/a/local/one", ask: {} });
  assert.equal(entry.value, undefined);
  entry.open({ t: "push.open", url: "/a/local/one", ask });
  t.mock.timers.tick(2999);
  assert.equal(entry.checking, true);
  t.mock.timers.tick(1);
  assert.equal(entry.checking, false);
  assert.equal(entry.pending, true);
  entry.dispose();
});

test("push distinguishes a new session and an ended agent from a changed dialog", () => {
  const entry = new PushEntry();
  entry.open({ t: "push.open", url: "/a/local/one?s=claude%2Fold", ask });
  entry.reconcile([
    { ...agent(ask), conv: { key: "claude/new", liveness: "live" } },
  ]);
  assert.equal(entry.value?.phase, "new-session");
  entry.reconcile([
    { ...agent(ask), conv: { key: "claude/old", liveness: "missing" } },
  ]);
  assert.equal(entry.value?.phase, "gone");
  entry.reconcile([]);
  assert.equal(entry.value?.phase, "ended");
  entry.clear();
  assert.equal(entry.value, undefined);
});

test("hook push compares its input digest after screen merge", () => {
  const entry = new PushEntry();
  const hook: Ask = { ...ask, source: "hook", inputSha: "original" };
  entry.open({ t: "push.open", url: "/a/local/one", ask: hook });
  entry.reconcile([agent({ ...hook, hash: "screen" })]);
  assert.equal(entry.value?.phase, "live");
  entry.reconcile([agent({ ...hook, inputSha: "different" })]);
  assert.equal(entry.value?.phase, "changed");
  entry.dispose();
});
