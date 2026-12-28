import test from "node:test";
import assert from "node:assert/strict";
import type { Agent } from "../shared/protocol.ts";
import { contextFull, contextNear, contextSays, tokens } from "./boxes.ts";

const agent = (used: number, limit = 200_000, more: object = {}) =>
  ({ context: { used, limit }, ...more }) as Agent;

test("how full a context is rounds down and stops at 100", () => {
  assert.equal(contextFull(agent(149_999)), 74);
  assert.equal(contextFull(agent(150_000)), 75);
  assert.equal(contextFull(agent(210_000)), 100);
  assert.equal(contextFull({} as Agent), undefined);
  assert.equal(contextFull(agent(1, 0)), undefined);
  assert.equal(contextSays({} as Agent), undefined);
  assert.deepEqual(contextSays(agent(124_900)), [
    "Context 62% full",
    "· 124k of 200k",
  ]);
});

test("the header says it from 75%, of an agent that goes on", () => {
  assert.deepEqual(contextNear(agent(149_999)), []);
  assert.deepEqual(contextNear(agent(164_000)), ["Context 82% full"]);
  for (const state of ["stopped", "failed"])
    assert.deepEqual(
      contextNear(agent(164_000, 200_000, { driver: { state } })),
      [],
    );
});

test("tokens are written short, rounded down", () => {
  assert.deepEqual(
    [850, 1000, 124_999, 999_999, 1_000_000, 1_250_000].map(tokens),
    ["850", "1k", "124k", "999k", "1M", "1.2M"],
  );
});
