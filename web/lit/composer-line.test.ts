import assert from "node:assert/strict";
import { test } from "node:test";
import type { Agent, Box, Driver } from "../shared/protocol.ts";
import { boxHold } from "./boxes.ts";
import {
  composerLine,
  resumeNote,
  sendHint,
  takesModel,
  turnToStop,
} from "./composer-line.ts";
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
const model = (on: Box, more: { off?: string } = {}) =>
  ({
    boxes: [on],
    boxSupport: {
      harnesses: [],
      sendResumes: true,
      ...(more.off ? { off: more.off } : {}),
    },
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
/** What the line says of an agent with nothing typed. */
const said = (on: Box, a: Agent, sendLabel = "Send", draft = "") => {
  const m = {
    ...model(on),
    draft,
    key: "k",
    sendLabel,
    commands: { taken: () => [] },
  } as unknown as HubStore;
  return sendHint(m, a, {
    held: boxHold(m, a),
    mode: undefined,
    planOpen: false,
    behind: false,
  }).hint;
};

test("a stopping agent is held, and Send resumes it once it has ended", () => {
  assert.deepEqual(line(box, agent(box, { state: "stopping" })), {
    show: "hint",
    text: "Can't send: the agent is stopping",
    whole: true,
  });
  for (const on of [box, host])
    for (const driver of [ended, { state: "failed", resume: true }] as const) {
      assert.equal(said(on, agent(on, driver)), "Send resumes the agent");
      assert.equal(
        said(on, agent(on, driver), "Hold"),
        "offline; sends when you reconnect",
      );
    }
  // A stopped host starts itself for it.
  const down: Box = { ...host, phase: "stopped" };
  assert.equal(said(down, agent(down, ended)), "Send resumes the agent");
  assert.equal(
    said(box, agent(box, { state: "failed" })),
    "Can't send: the agent didn't start",
  );
});

test("boxes being off holds a box's agent, and says nothing of the host's", () => {
  const off = { off: "no user units" };
  const said = line(box, agent(box, ended), off);
  assert.deepEqual(said, {
    show: "hint",
    text: "Can't send yet. Boxes are off: no user units",
    whole: true,
  });
  assert.equal(boxHold(model(host, off), agent(host, ended)), "");
  assert.equal(boxHold(model(host, off), agent(host, { state: "live" })), "");
});

test("a stopped box offers Start box", () => {
  const stopped: Box = { ...box, phase: "stopped" };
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

test("a model can be changed where the hub names it, or takes one for the next turn", () => {
  const harnesses = [
    { kind: "now", name: "Now" },
    { kind: "later", name: "Later", modelNextTurn: true },
  ];
  const m = {
    ...model(host),
    boxSupport: { harnesses },
  } as unknown as HubStore;
  const takes = (kind: string, change: Partial<Agent>, on = m) =>
    takesModel(on, { ...agent(host, { state: "live" }), kind, ...change });
  assert.equal(takes("now", { model: "Big 1.0" }), true);
  assert.equal(takes("now", {}), false);
  assert.equal(takes("later", {}), true);
  assert.equal(takes("later", {}, model(host)), false); // a hub that doesn't say so
  const run = "j1";
  for (const driver of [
    { state: "stopped", run },
    { state: "initializing", run },
    { state: "live", run, reason: "stalled" },
  ] as const)
    assert.equal(takes("later", { driver }), false);

  // "/model" alone opens the picker, also where every other command goes as a message.
  const hint = (kind: string, draft: string) =>
    sendHint(
      {
        ...m,
        draft,
        key: "k",
        sendLabel: "Send",
        commands: { taken: () => [] },
      } as unknown as HubStore,
      { ...agent(host, { state: "live" }), kind },
      { held: "", mode: undefined, planOpen: false, behind: false },
    ).hint;
  assert.equal(hint("later", "/model"), "");
  assert.match(hint("later", "/compact"), /goes as a message/);
  assert.match(hint("now", "/model"), /goes as a message/);
});

test("an unknown outcome holds nothing that a Send can resume", () => {
  const unknown = (driver: Omit<Driver, "run">) =>
    boxHold(model(box), {
      ...agent(box, driver),
      outcome: "unknown",
    } as Agent);
  assert.equal(unknown(ended), "");
  // What follows the resume takes a message, as it does otherwise.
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

test("a resume's refusal is said above the field only where no message took it", () => {
  const a = agent(box, ended);
  const note = (messages: object[], on = box) =>
    resumeNote(
      {
        ...model(on),
        boxResumes: { of: () => ({ trouble: { text: "Can’t resume: no." } }) },
        boxSends: { of: () => messages },
      } as unknown as HubStore,
      agent(on, ended),
    );
  assert.equal(note([]), "Can’t resume: no.");
  assert.equal(note([{ notResumed: {} }]), "Can’t resume: no.");
  assert.equal(note([{ resumes: {} }]), undefined);
  assert.equal(note([], { ...box, phase: "stopped" }), undefined);
  assert.equal(resumeNote(model(box), a), undefined);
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

test("what can't run as a command is said, unless it answers a question", () => {
  const codex = {
    kind: "codex",
    name: "Codex",
    midTurn: true,
    terminalOnly: ["diff"],
  };
  const hint = (
    draft: string,
    a: Partial<Agent> = {},
    more: Partial<Parameters<typeof sendHint>[2]> = {},
    waits = false,
  ) =>
    sendHint(
      {
        ...model(host),
        boxSupport: { harnesses: [codex] },
        draft,
        key: "k",
        sendLabel: "Queue",
        commands: {
          taken: () => [
            { name: "compact", bare: true, alone: true },
            { name: "sweep", files: true, gone: true },
          ],
        },
        boxSends: { aloneWaits: () => waits },
        online: true,
      } as unknown as HubStore,
      {
        ...agent(host, { state: "live" }),
        kind: "codex",
        harnessName: "Codex",
        ...a,
      },
      { held: "", mode: undefined, planOpen: false, behind: false, ...more },
    );
  assert.deepEqual(hint("/diff"), {
    hint: "Codex's /diff doesn't work in noclip.",
    whole: true,
  });
  assert.match(hint("/diff it").hint, /^This goes as a message: /);
  assert.match(hint("/diff it", {}, { mode: "message" }).hint, /^Goes in once/);
  assert.match(hint("/sweep", {}, { mode: "message" }).hint, /no longer has/);
  assert.match(hint("/diff", {}, { mode: "answer" }).hint, /^Answers/);
  assert.equal(hint("/diff", {}, { held: "Can't send" }).hint, "Can't send");

  // A command with a turn of its own waits for the end of this one, and so does all behind it.
  const safe = "goes in at a safe point, without interrupting",
    after = "goes in after this turn";
  assert.equal(hint("Go on").hint, safe);
  assert.equal(hint("/compact").hint, after);
  assert.equal(hint("Go on", { turnAlone: true }).hint, after);
  assert.equal(hint("Go on", {}, {}, true).hint, after);
});

test("a question that ended the turn is said to be answered by any message", () => {
  const says = (draft: string, a: Partial<Agent> = {}) =>
    said(
      host,
      { ...agent(host, { state: "live" }), status: "blocked", ...a },
      "Send",
      draft,
    );
  assert.equal(says(""), "");
  assert.equal(says("What did you ask?"), "Answers the question");
  assert.match(says("/clear"), / yet\. This answers the question\.$/);
  assert.match(
    says("/clear", { status: "idle" }),
    / yet\. This goes as a message\.$/,
  );
});
