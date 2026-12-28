import assert from "node:assert/strict";
import { test } from "node:test";
import type { Agent, ClientMessage, LeftCommand } from "../shared/protocol.ts";
import { beforeResume, leftSays, LeftEnds } from "./left.ts";
import type { HubStore } from "./model.ts";

const command = (pid: number): LeftCommand => ({
  run: "j",
  pid,
  start: pid,
  since: 0,
  command: `sleep ${pid}`,
});
const agent = (state: string, commands?: LeftCommand[], run = "j") =>
  ({
    m: "box:host",
    term: "a",
    box: { box: "host", agent: "a" },
    driver: { state, run },
    ...(commands ? { left: { commands } } : {}),
  }) as unknown as Agent;

test("an ended agent's row says what it left, and a resumed one's doesn't", () => {
  assert.equal(
    leftSays(agent("stopped", [command(1), command(2)])),
    "2 commands left running",
  );
  assert.equal(
    leftSays(agent("failed", [command(1)])),
    "1 command left running",
  );
  assert.equal(leftSays(agent("live", [command(1)], "k")), undefined);
  assert.equal(
    beforeResume(agent("live", [command(1)], "k"), [command(1)]),
    " before Resume",
  );
  assert.equal(beforeResume(agent("stopped", [command(1)]), [command(1)]), "");
  assert.equal(leftSays(agent("stopped", [])), undefined);
});

test("a row is ending, then ended or not, and End is back after no answer", async () => {
  const ends = new LeftEnds();
  let now = 1000;
  ends.now = () => now;
  const sent: ClientMessage[] = [];
  let answer: object | undefined = { t: "ok" };
  const model = {
    online: true,
    id: () => "1",
    askRequest: async (m: ClientMessage) => (sent.push(m), answer),
  } as unknown as HubStore;
  const both = agent("stopped", [command(1), command(2)]);
  await ends.end(model, both, [command(1)]);
  assert.deepEqual(sent[0], {
    t: "agent.endLeft",
    id: "1",
    box: { box: "host", agent: "a" },
    commands: [{ run: "j", pid: 1, start: 1 }],
  });
  assert.equal(ends.state(both, command(1)), "ending");
  assert.equal(ends.state(both, command(2)), "");
  now += 20_000;
  assert.equal(ends.state(both, command(1)), "stuck");
  const one = agent("stopped", [command(2)]);
  assert.equal(ends.state(one, command(1)), "ended");
  assert.deepEqual(
    ends.rows(one).map((c) => c.pid),
    [1, 2],
  );
  ends.toggle(one);
  ends.toggle(one);
  assert.deepEqual(
    ends.rows(one).map((c) => c.pid),
    [2],
  );
  answer = undefined;
  await ends.end(model, one, [command(2)]);
  assert.equal(ends.state(one, command(2)), "");
});

test("the open list's rows stay: what ends keeps its place, and what is new is counted", () => {
  const ends = new LeftEnds();
  const pids = (a: Agent) => ends.rows(a).map((c) => c.pid);
  const three = agent("stopped", [command(2), command(3), command(4)]);
  ends.toggle(three);
  const two = agent("stopped", [command(1), command(3), command(4)]);
  assert.deepEqual(pids(two), [2, 3, 4]);
  assert.equal(ends.unseen(two), 1);
  assert.equal(ends.state(two, command(2)), "ended");
  assert.equal(ends.state(two, command(3)), "");
  assert.deepEqual(pids(agent("stopped", [])), [2, 3, 4]);
  // The hub can't tell: nothing is said to have ended, and the rows stay.
  assert.deepEqual(pids(agent("stopped")), [2, 3, 4]);
  assert.equal(ends.state(agent("stopped"), command(3)), "");
  assert.deepEqual(pids(two), [2, 3, 4]);
  ends.toggle(two);
  assert.deepEqual(pids(two), [1, 3, 4]);
});

test("a closed list is empty while the hub can't tell", () => {
  assert.deepEqual(new LeftEnds().rows(agent("stopped")), []);
});
