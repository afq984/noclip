import assert from "node:assert/strict";
import { test } from "node:test";
import type { Agent } from "../shared/protocol.ts";
import { reportOf, sessionOf } from "./harness.ts";
import type { HubStore } from "./model.ts";

test("an earlier hub's harness starts anywhere, and a report with places stays as it is", () => {
  const says = (more: object) =>
    reportOf(
      {
        boxSupport: { harnesses: [{ kind: "one", name: "One", ...more }] },
      } as unknown as HubStore,
      "one",
    )!;
  const earlier = says({ agents: true });
  assert.deepEqual(earlier.places, ["host", "box"]);
  assert.ok(earlier.models && earlier.midTurn);
  for (const report of [
    { agents: true, places: ["host"] },
    { agents: false, places: ["host"] },
    { agents: false },
  ])
    assert.deepEqual(says(report), { kind: "one", name: "One", ...report });
});

test("an agent's session has either name", () => {
  assert.equal(sessionOf({ sessionId: "s" } as Agent), "s");
  assert.equal(sessionOf({ session: "s" } as Agent), "s");
  assert.equal(sessionOf({} as Agent), undefined);
  assert.equal(sessionOf(undefined), undefined);
});
