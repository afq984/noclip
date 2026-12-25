import { test } from "node:test";
import assert from "node:assert/strict";
import type { Agent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import {
  openSubagent,
  startedBy,
  subagentEnded,
  subagentName,
  subagentOf,
} from "./subagent.ts";

const session = "claude/s1";
const task = { id: "a1", kind: "agent" as const, type: "Explore" };
const agent = (change: object = {}) =>
  ({
    m: "box:host",
    term: "a-1",
    box: { box: "host", agent: "a-1" },
    status: "idle",
    driver: { state: "live" },
    conv: { key: session, liveness: "live" },
    ...change,
  }) as unknown as Agent;
/** An app that shows this route, with this page and these agents. */
const app = (
  route: string,
  agents: Agent[],
  page: object = { subagent: { desc: "Check the links" } },
) => {
  const [, type, m, ...rest] = route.split("/");
  const on = type === "a" ? agents[0] : undefined;
  return {
    route,
    agents,
    agent: on,
    machine: m,
    key: on ? on.conv?.key : rest.join("/"),
    page,
  } as unknown as HubStore;
};
const opened = `/c/local/${session}/a1`;

test("a subagent's page knows the agent it belongs to", () => {
  const other = agent({ term: "a-2", conv: { key: "claude/s2" } });
  const boxed = agent({ m: "box:b1", term: "b-1" });
  const sub = subagentOf(app(opened, [other, boxed, agent()]));
  assert.equal(sub?.agent?.term, "a-1");
  assert.equal(sub?.home, "/a/box:host/a-1");
  assert.equal(subagentOf(app(opened, []))?.home, `/c/local/${session}`);
  assert.equal(subagentOf(app(`/c/local/${session}`, [agent()])), undefined);
  assert.equal(subagentOf(app("/a/box:host/a-1", [agent()])), undefined);
});

test("it can be opened where the hub reads its file, which isn't in a box", () => {
  const can = (a: Agent, id?: string) =>
    !!openSubagent(app(`/a/${a.m}/${a.term}`, [a]), id);
  assert.ok(can(agent(), "a1"));
  assert.ok(can(agent({ m: "mac" }), "a1"));
  assert.ok(openSubagent(app(opened, [agent()]), "a2"));
  assert.ok(!can(agent()));
  assert.ok(!can(agent({ m: "box:b1" }), "a1"));
  assert.ok(!can(agent({ conv: undefined }), "a1"));
});

test("a step names its subagent by its result, its page or the list", () => {
  const a = agent({
    background: { agents: 1, tasks: [{ ...task, call: "c" }] },
  });
  const m = app("/a/box:host/a-1", [a], { agents: { d: { agentId: "a4" } } });
  assert.equal(startedBy(m, "c", "a3"), "a3");
  assert.equal(startedBy(m, "d"), "a4");
  assert.equal(startedBy(m, "c"), "a1");
  assert.equal(startedBy(m, "e"), undefined);
});

test("Ended is said only where a running one would be listed", () => {
  const ended = (a: Agent | undefined, page?: object) =>
    subagentEnded(subagentOf(app(opened, a ? [a] : [], page))!);
  assert.ok(ended(agent()));
  assert.ok(
    ended(agent({ background: { agents: 1, tasks: [{ ...task, id: "a2" }] } })),
  );
  assert.ok(
    !ended(agent({ background: { agents: 1, tasks: [task] } })),
    "runs",
  );
  assert.ok(!ended(agent({ background: { agents: 1 } })), "an old hub");
  assert.ok(
    !ended(
      agent({ background: { agents: 3, tasks: [{ ...task, id: "a2" }] } }),
    ),
    "not all are listed",
  );
  assert.ok(!ended(agent(), { subagent: { nested: true } }), "nested");
  assert.ok(!ended(agent(), {}), "nothing known of it");
  assert.ok(!ended(undefined), "no agent");
  assert.ok(!ended(agent({ driver: undefined })), "a terminal's");
  const other = (state: string) => agent({ elsewhere: { state } });
  assert.ok(!ended(other("open")), "another program can have started it");
  assert.ok(ended(other("both")), "that program is gone");
  assert.ok(!ended(agent({ driver: { state: "stopped" } })), "not looked for");
  assert.ok(
    !ended(agent({ background: { unlisted: true } })),
    "no room for one",
  );
  assert.ok(!ended(agent({ stale: true })), "out of contact");
  assert.ok(!ended(agent({ status: "unknown" })), "unknown");
});

test("its name is what it was started as", () => {
  const name = (page: object, tasks: object[] = []) =>
    subagentName(
      subagentOf(app(opened, [agent({ background: { tasks } })], page))!,
    );
  assert.equal(name({ subagent: { desc: "Look", type: "Explore" } }), "Look");
  assert.equal(name({}, [{ ...task, description: "Listed" }]), "Listed");
  assert.equal(name({ subagent: { type: "Explore" } }), "Explore");
  assert.equal(name({}), "Subagent");
});
