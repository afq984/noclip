import test from "node:test";
import assert from "node:assert/strict";
import { asShown } from "./agent-stop.ts";
import type { Agent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

test("an agent is starting until its first message is in, of this run and this pairing", () => {
  const agent = {
    status: "idle",
    driver: { state: "live", run: "j-2" },
  } as Agent;
  const said = (first: object) =>
    asShown(
      {
        agentStops: { underWay: () => false },
        boxSends: { of: () => [{ first: true, run: "j-2", ...first }] },
      } as unknown as HubStore,
      agent,
    ).driver!.state;
  assert.equal(said({}), "starting");
  assert.equal(said({ state: { state: "queued" } }), "starting");
  assert.equal(said({ state: { state: "done" } }), "live");
  // Of an earlier run, or from before this device was paired again: neither is asked after.
  assert.equal(said({ run: "j-1" }), "live");
  assert.equal(said({ elsewhere: true }), "live");
});
