import { test } from "node:test";
import assert from "node:assert/strict";
import type { Agent } from "../shared/protocol.ts";
import { TaskLists, atMost } from "./tasks.ts";

/** An agent with an open list, and what runs told to it: `rows` are the IDs in the list, an
 * ended one in brackets. */
function opened(...ids: string[]) {
  const lists = new TaskLists();
  const agent = (ids: string[]) =>
    ({
      m: "box:host",
      term: "a",
      background: { tasks: ids.map((id) => ({ id, kind: "agent" })) },
    }) as unknown as Agent;
  lists.toggle(agent(ids));
  return {
    runs: (...ids: string[]) => lists.seen([agent(ids)], 0),
    all: () => lists.all(agent([])),
    rows: () =>
      lists.of(agent([])).rows.map((r) => (r.ended ? `(${r.id})` : r.id)),
  };
}

test("one that starts is in view beside those that ended", () => {
  const list = opened("server", "a1", "a2", "a3", "a4", "a5");
  list.runs("server");
  assert.deepEqual(list.rows(), [
    "server",
    "(a1)",
    "(a2)",
    "(a3)",
    "(a4)",
    "(a5)",
  ]);
  list.runs("server", "a6");
  assert.deepEqual(list.rows(), [
    "server",
    "(a2)",
    "(a3)",
    "(a4)",
    "(a5)",
    "a6",
  ]);
});

test("where not all have room, only ones that run are in the list", () => {
  const list = opened("a1", "a2", "a3", "a4", "a5", "a6");
  list.runs("a1", "a3", "a4", "a5", "a6", "a7", "a8");
  assert.deepEqual(list.rows(), ["a1", "a3", "a4", "a5", "a6", "a7", "a8"]);
});

test("ended ones don't pile up beside a command that never ends", () => {
  for (const all of [false, true]) {
    const list = opened("server");
    if (all) list.all();
    for (let i = 0; i < 50; i++) {
      list.runs("server", `a${i}`);
      list.runs("server");
    }
    const rows = list.rows();
    assert.equal(rows.length, all ? 11 : atMost);
    assert.equal(rows[0], "server");
    assert.equal(rows.at(-1), "(a49)");
  }
});

test("with all shown, one that ends stays in its place", () => {
  const ids = Array.from({ length: 12 }, (_, i) => `a${i}`);
  const list = opened(...ids);
  list.all();
  list.runs(...ids.filter((id) => id !== "a3"));
  assert.deepEqual(
    list.rows(),
    ids.map((id) => (id === "a3" ? "(a3)" : id)),
  );
});
