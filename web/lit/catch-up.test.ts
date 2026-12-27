import assert from "node:assert/strict";
import { afterEach, beforeEach, mock, test } from "node:test";
import { AgentStops } from "./agent-stop.ts";
import { CatchUps } from "./catch-up.ts";
import type { HubStore } from "./model.ts";

// "Stop and resume" must never start an agent that was then stopped on purpose.

const agent = (state: "live" | "stopped", run = "j1") => ({
  m: "box:host",
  term: "a1",
  box: { box: "host", agent: "a1" },
  driver: { run, state, ...(state === "stopped" ? { resume: true } : {}) },
});
const host = (phase: "running" | "stopping") => ({
  box: "host",
  label: "Host",
  kind: "host",
  harnesses: [],
  phase,
});
// How long a Stop's trouble is said for isn't waited out.
beforeEach(() => mock.timers.enable({ apis: ["setTimeout"] }));
afterEach(() => mock.timers.reset());

/** A store of just what the two Stops and the catch-up use. */
function store(reply: object) {
  const resumed: string[] = [];
  const model = {
    online: true,
    agents: [agent("live")],
    boxes: [host("running")],
    id: () => "1",
    agentStops: new AgentStops(),
    catchUps: new CatchUps(),
    boxResumes: {
      of: () => undefined,
      press: async (_: unknown, a: { driver: { run: string } }) =>
        void resumed.push(a.driver.run),
    },
    askRequest: async () => reply,
  };
  const hub = model as unknown as HubStore;
  const press = async () => {
    model.catchUps.press(hub, hub.agents[0]!);
    await new Promise((done) => setImmediate(done));
  };
  /** The list shows the agent ended, as the hub's next one would. */
  const stopped = (run?: string) => {
    model.agents = [agent("stopped", run)];
    model.agentStops.listed(hub);
    model.catchUps.listed(hub);
  };
  return { model, hub, resumed, press, stopped };
}

test("a Stop that went through is followed by one Resume", async () => {
  const s = store({ t: "ok" });
  await s.press();
  s.stopped();
  s.stopped();
  assert.deepEqual(s.resumed, ["j1"]);
});

test("after a refused Stop, one from elsewhere starts nothing again", async () => {
  for (const code of ["box_unavailable", "agent_state", "internal"]) {
    const s = store({ t: "err", code, msg: code });
    await s.press();
    // What was said of the refusal goes with the next draft.
    s.model.agentStops.quiet();
    s.stopped();
    assert.deepEqual(s.resumed, [], code);
  }
});

test("a host that's stopping isn't started again", async () => {
  const s = store({ t: "ok" });
  await s.press();
  s.model.boxes = [host("stopping")];
  s.stopped();
  assert.deepEqual(s.resumed, []);
});

test("Stop host, pressed while it stops, starts nothing again", async () => {
  const s = store({ t: "ok" });
  await s.press();
  s.model.catchUps.cancelBox("host");
  s.stopped();
  assert.deepEqual(s.resumed, []);
});

test("another run is left alone", async () => {
  const s = store({ t: "ok" });
  await s.press();
  s.stopped("j2");
  assert.deepEqual(s.resumed, []);
});
