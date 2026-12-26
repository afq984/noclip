import assert from "node:assert/strict";
import { test } from "node:test";
import type { Agent, Box, Driver } from "../shared/protocol.ts";
import { boxHold } from "./boxes.ts";
import { composerLine, sendHint, turnToStop } from "./composer-line.ts";
import type { HubStore } from "./model.ts";

// The pairs that can meet on the composer's line.

const box: Box = { box: "b1", label: "one", harnesses: [], phase: "running" };
const host: Box = { ...box, box: "host", label: "Host", kind: "host" };
const agent = (on: Box, driver: Omit<Driver, "run">) =>
  ({
    m: `box:${on.box}`,
    term: "a1",
    box: { box: on.box, agent: "a1" },
    driver: { run: "j1", ...driver },
  }) as Agent;
const model = (on: Box, more: { off?: string; sendNote?: string } = {}) =>
  ({
    boxes: [on],
    boxSupport: { harnesses: [], ...(more.off ? { off: more.off } : {}) },
    sendNote: more.sendNote ?? "",
    draftKey: "a1",
    drafts: {},
    boxFiles: { of: () => [] },
    boxResumes: { of: () => undefined },
    agentStops: { of: () => undefined, underWay: () => false },
    boxAsks: {
      stopped: () => false,
      pending: () => undefined,
      failure: () => "",
    },
  }) as unknown as HubStore;
const line = (on: Box, a: Agent, more: Parameters<typeof model>[1] = {}) => {
  const m = model(on, more);
  const held = boxHold(m, a);
  return composerLine(m, a, { hint: held || "how it goes", held });
};
const ended = { state: "stopped", resume: true } as const;

test("a stopping agent is held, and offered Resume once it has ended", () => {
  assert.deepEqual(line(box, agent(box, { state: "stopping" })), {
    show: "hint",
    text: "Can't send: the agent is stopping",
    whole: true,
  });
  assert.equal(line(box, agent(box, ended))?.show, "resume");
});

test("boxes being off holds a box's agent, and says nothing of the host's", () => {
  const off = { off: "no user units" };
  const said = line(box, agent(box, ended), off);
  assert.deepEqual(said, {
    show: "hint",
    text: "Can't send yet. Boxes are off: no user units",
    whole: true,
  });
  assert.equal(line(host, agent(host, ended), off)?.show, "resume");
  assert.equal(boxHold(model(host, off), agent(host, { state: "live" })), "");
});

test("a refusal of what was sent comes before Resume and before Start box", () => {
  const sendNote = "Not sent.";
  const refused = { show: "refused", text: sendNote };
  assert.deepEqual(line(box, agent(box, ended), { sendNote }), refused);
  const stopped: Box = { ...box, phase: "stopped" };
  assert.deepEqual(line(stopped, agent(stopped, ended), { sendNote }), refused);
  assert.equal(line(stopped, agent(stopped, ended))?.show, "start-box");
});

test("a closed box offers neither, only its Stop", () => {
  for (const on of [box, host]) {
    const closed: Box = { ...on, reason: "closed" };
    assert.equal(line(closed, agent(closed, ended))?.show, "stop-box");
  }
});

test("a stuck host or box is stopped from the line, a healthy one isn't", () => {
  for (const on of [box, host]) {
    const stuck: Box = { ...on, router: "restart" };
    const said = line(stuck, agent(stuck, { state: "live" }));
    assert.equal(said?.show, "stop-box");
    assert.match((said as { text: string }).text, /^Can't send yet: /);
    assert.equal(line(on, agent(on, { state: "live" }))?.show, "hint");
    // One that still takes messages keeps its line, though its list offers Stop.
    const changed: Box = { ...on, reason: "settings_changed" };
    assert.equal(
      line(changed, agent(changed, { state: "live" }))?.show,
      "hint",
    );
  }
});

test("a hold while a turn is open leaves no Stop", () => {
  const working = { ...agent(box, { state: "live" }), turn: "t1" };
  const turn = (on: Box, a: Agent, more: Parameters<typeof model>[1] = {}) => {
    const m = { ...model(on, more), draft: "" } as unknown as HubStore;
    return turnToStop(m, a, boxHold(m, a));
  };
  assert.equal(turn(box, working), "t1");
  assert.equal(turn({ ...box, router: "recovering" }, working), undefined);
  assert.equal(turn(box, working, { off: "no user units" }), undefined);
  for (const driver of [
    { state: "stopping" },
    { state: "live", reason: "stalled" },
  ] as const)
    assert.equal(turn(box, { ...agent(box, driver), turn: "t1" }), undefined);
  // A draft of only a file is something to send.
  const attached = {
    ...model(host),
    draft: "",
    boxFiles: { of: () => [{}] },
  } as unknown as HubStore;
  assert.equal(
    turnToStop(attached, { ...agent(host, { state: "live" }), turn: "t1" }, ""),
    undefined,
  );
  // Nor is one of only comments.
  const commented = {
    ...model(host),
    draft: "",
    drafts: { "comments:box:host/a1": JSON.stringify([{ id: "c" }]) },
  } as unknown as HubStore;
  assert.equal(
    turnToStop(
      commented,
      { ...agent(host, { state: "live" }), turn: "t1" },
      "",
    ),
    undefined,
  );
  // A host's agent isn't held by boxes being off.
  const hosted = { ...agent(host, { state: "live" }), turn: "t1" };
  assert.equal(turn(host, hosted, { off: "no user units" }), "t1");
});

test("an agent of a harness that this version can't start is only ended", () => {
  const left = (driver: Omit<Driver, "run">) =>
    ({
      ...agent(host, driver),
      harnessName: "Other",
      transcript: false,
      turn: "t1",
    }) as Agent;
  const said = (a: Agent, sent: object[] = []) => {
    const m = {
      ...model(host),
      draft: "",
      boxSends: { of: () => sent },
    } as unknown as HubStore;
    const held = boxHold(m, a);
    assert.equal(turnToStop(m, a, held), undefined);
    return sendHint({ ...m, key: "k" } as HubStore, a, {
      held,
      mode: undefined,
      planOpen: false,
      behind: false,
    }).hint;
  };
  const no = "Can't send to Other with this version of noclip";
  for (const state of ["starting", "initializing", "live"] as const)
    assert.equal(said(left({ state })), no);
  assert.equal(
    said(left({ state: "live" }), [{ state: { state: "queued" } }]),
    `${no}. What's waiting goes out after an update.`,
  );
  assert.equal(said(left({ state: "live" }), [{ rejected: "too_large" }]), no);
  assert.equal(
    said(left({ state: "live", reason: "output_unusable" })),
    "Can't send: stop the agent first",
  );
  assert.equal(
    said(left({ state: "stopped" })),
    "Can't resume Other with this version of noclip",
  );
});

test("an unknown outcome asks for a Resume only where there is one", () => {
  const unknown = (driver: Omit<Driver, "run">) =>
    boxHold(model(box), {
      ...agent(box, driver),
      outcome: "unknown",
    } as Agent);
  assert.equal(unknown(ended), "Resume the agent to send");
  // What follows a tap on Resume takes a message, as it does otherwise.
  assert.equal(unknown({ state: "starting" }), "");
  assert.equal(unknown({ state: "initializing" }), "");
  assert.equal(
    unknown({ state: "stopping" }),
    "Can't send: the agent is stopping",
  );
  assert.equal(
    unknown({ state: "live", reason: "stalled" }),
    "Can't send: stop the agent first",
  );
  assert.equal(
    unknown({ state: "stopped" }),
    "Can't send: the agent is stopped",
  );
});

test("nothing is said beside Stop until it has something to say", () => {
  const working = { ...agent(box, { state: "live" }), turn: "t1" };
  const beside = (stop?: string) =>
    composerLine(model(box), working, {
      hint: "goes in at a safe point",
      held: "",
      turn: "t1",
      stop,
    });
  assert.equal(beside(), undefined);
  assert.deepEqual(beside("Stopping…"), {
    show: "hint",
    text: "Stopping…",
    whole: true,
  });
});

test("what waits behind a plan has Stop beside it", () => {
  const m = model(box);
  assert.deepEqual(
    composerLine(m, agent(box, { state: "live" }), {
      hint: "Waits until you press Stop",
      held: "",
      waitStop: "t1",
    }),
    { show: "wait", text: "Waits until you press Stop" },
  );
});
