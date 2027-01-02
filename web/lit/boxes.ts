import { leftSays } from "./left.ts";
import { line2Says, planSays } from "./plain-line.ts";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
import {
  boxReason,
  boxStatus,
  boxWarnings,
  startsItself,
  type BoxStatus,
} from "../shared/box-status.ts";
import type { Agent, Box, BoxReason } from "../shared/protocol.ts";
import type { BoxPress } from "./box-asks.ts";
import type { HubStore } from "./model.ts";
import { lostOutcome, lostTrack, stoppedUnready } from "./driver-word.ts";

export function stoppedNote(box: Box) {
  switch (boxReason(box)) {
    case "start_failed":
      return "didn't start.";
    case "exited":
      return "stopped by itself.";
    case "pending_install":
      return "isn't installed yet.";
    default:
      return "is stopped.";
  }
}

export function boxOf(model: HubStore, a: Agent | undefined) {
  return a?.box ? model.boxes.find((box) => box.box === a.box?.box) : undefined;
}
/** "Host" where a box says "Box" and its name (app-start-agent-ux.md §3). */
export const boxName = (box: Box) =>
  box.kind === "host" ? "Host" : `Box ${box.label}`;
/** What to call the machine or box at an address: never the bare address. */
export function placeName(model: HubStore, m: string) {
  const box = model.boxes.find((box) => boxMachine(box.box) === m);
  if (box) return boxName(box);
  if (isBoxTarget(m)) return m === boxMachine("host") ? "Host" : "Box";
  return "Host";
}
/** Whether an address is this computer: its local History or its Host agents. */
export const thisComputer = (m: string) =>
  m === "local" || m === boxMachine("host");
/** The key in `read` that says this device has had its first list of agents from the hub. */
export const firstList = "first list";
/** Where `read` keeps how many results of a box's or host agent this device has seen. */
export const resultsSeen = (a: Agent) => `results ${a.m}/${a.term}`;
/** Where `read` keeps that this device has had a start that failed on screen. By run: a later
 * attempt that fails too is news again. */
export const failureSeen = (a: Agent) =>
  `failed ${a.m}/${a.term} ${a.driver?.run}`;
/**
 * The row's status. The hub leaves a box's or host agent "idle" while agents of its own run
 * behind its turn (api.md, "Background work"): it's still working. It says no "done" of one
 * either, so that is one that has finished with a result this device hasn't opened.
 */
export function shownStatus(model: HubStore, a: Agent) {
  if (!a.box || a.status !== "idle") return a.status;
  if (a.background?.agents) return "working";
  // Nothing is Done before the first list: a stored one may be from before this was kept.
  return model.read[firstList] &&
    a.completionSeq > (model.read[resultsSeen(a)] ?? 0)
    ? "done"
    : "idle";
}
const counted = (n: number, what: string) => `${n} ${what}${n > 1 ? "s" : ""}`;
/** A row's second line for work in the background: its agents, or, with no turn open, its
 * commands, which may never end. */
export function backgroundLine(a: Agent) {
  const { agents, commands } = a.background ?? {};
  if (agents && (a.status === "idle" || a.status === "working"))
    return counted(agents, "subagent");
  if (commands && a.status === "idle")
    return `${counted(commands, "command")} running`;
}
/**
 * What a row's second line says of the agent itself: what it asks first, then its work in the
 * background, then what it's doing or last wrote (`line2`).
 */
export function rowSays(a: Agent, driven: { line?: string } | undefined) {
  // The agent's last words belong to the task before the one that was cut off. Where the row's
  // word already says "Cut off", it keeps its line.
  const said = () =>
    a.interrupted && !a.turn && !lostOutcome(a)
      ? "Last task interrupted"
      : line2Says(a);
  // The first words of a box agent's first question: a plan is written in Markdown.
  const [asked] = (a.status === "blocked" && a.questions) || [],
    words = asked?.parts[0]?.question;
  return (
    (asked?.kind === "plan" && words ? planSays(words) : words) ??
    // Messages to it wait meanwhile, and nothing else would show it.
    (a.elsewhere?.state === "open"
      ? a.elsewhere.terminal
        ? "Open in a terminal"
        : "In use elsewhere"
      : undefined) ??
    backgroundLine(a) ??
    leftSays(a) ??
    (driven
      ? (driven.line ?? said())
      : (said() ??
        (a.status === "unknown" && !lostOutcome(a) ? "Status unknown" : "")))
  );
}
/** The counts the conversation's header puts after the state's word. */
export function backgroundCounts(a: Agent) {
  const { agents, commands } = a.background ?? {};
  if (agents)
    return [
      counted(agents, "subagent"),
      ...(commands ? [counted(commands, "command")] : []),
    ];
  return commands ? [`${counted(commands, "command")} running`] : [];
}
/** How full the agent's context is, in whole percent rounded down, where its harness says. */
export function contextFull(a: Agent) {
  const context = a.context;
  return context && context.limit > 0
    ? Math.min(100, Math.floor((100 * context.used) / context.limit))
    : undefined;
}
/** 850, 124k, 1.2M: rounded down, as the share is. */
export function tokens(n: number) {
  return n < 1000
    ? `${n}`
    : n < 1_000_000
      ? `${Math.floor(n / 1000)}k`
      : `${Math.floor(n / 100_000) / 10}M`;
}
/** What ⋯ says of it, in the two parts it may wrap between. */
export function contextSays(a: Agent | undefined) {
  const full = a && contextFull(a);
  return full === undefined
    ? undefined
    : ([
        `Context ${full}% full`,
        `· ${tokens(a!.context!.used)} of ${tokens(a!.context!.limit)}`,
      ] as const);
}
/** What the header says after "Context", from 75% on, of an agent that goes on. */
export function contextNear(a: Agent) {
  const full = contextFull(a),
    run = a.driver?.state;
  return full !== undefined &&
    full >= 75 &&
    run !== "stopped" &&
    run !== "failed"
    ? `${full}% full`
    : undefined;
}
/** Nothing in the box is at work: every agent of it has stopped or couldn't start. */
function allEnded(model: HubStore, box: string) {
  const all = model.listed.filter((a) => a.box?.box === box);
  return (
    !!all.length &&
    all.every(
      (a) => a.driver?.state === "stopped" || a.driver?.state === "failed",
    )
  );
}
/**
 * Whether a box's "Stopped · 7" fold is open: as the user left it, and else closed. But not
 * where there is nothing but ended agents, as after the computer restarts: then they're what
 * the user came for. One opened for that stays open while the page does, or the other rows
 * would go as the first one resumes.
 */
export function showsStopped(model: HubStore, box: string) {
  const chosen = model.folded[`stopped:${box}`];
  if (chosen !== undefined) return chosen;
  if (!allEnded(model, box)) return model.stoppedKeptOpen.has(box);
  // Not by a list saved by an earlier run, which the hub's may soon replace.
  if (model.ready) model.stoppedKeptOpen.add(box);
  return true;
}
/** Opens or closes the fold. A closing is kept only where it would otherwise be open. */
export function toggleStopped(model: HubStore, box: string) {
  const open = !showsStopped(model, box);
  model.stoppedKeptOpen.delete(box);
  model.setFold(
    `stopped:${box}`,
    open ? true : allEnded(model, box) ? false : undefined,
  );
}
/**
 * Whether an agent's row goes in that fold: it has stopped, and there's nothing more to say of
 * it. One that lost a turn's outcome stays out, as does one that couldn't start until it has been
 * on screen. So does the one that's open,
 * while the fold is closed: a tap inside an open fold moves no row.
 */
export function inStoppedFold(model: HubStore, a: Agent) {
  const ended =
    a.driver?.state === "stopped" ||
    stoppedUnready(a) ||
    (a.driver?.state === "failed" && !!model.read[failureSeen(a)]);
  if (!a.box || !ended || lostOutcome(a)) return false;
  const open = model.agent?.m === a.m && model.agent.term === a.term;
  return !open || showsStopped(model, a.box.box);
}
/** Whether a box's "Managed · 20" fold is open: closed by default unless the user opened it. */
export function showsManaged(model: HubStore, box: string) {
  return model.folded[`managed:${box}`] === true;
}
/** Opens or closes a box's Managed fold. */
export function toggleManaged(model: HubStore, box: string) {
  model.setFold(`managed:${box}`, showsManaged(model, box) ? undefined : true);
}
/**
 * Whether an agent's row goes in a box's Managed fold: started by another agent, not already in
 * Stopped, and not needing attention outside it (an unseen start failure or a lost turn outcome).
 * The open agent stays outside while the fold is closed: a tap inside an open fold moves no row.
 */
export function inManagedFold(model: HubStore, a: Agent) {
  if (
    !a.box ||
    !a.startedBy ||
    inStoppedFold(model, a) ||
    lostOutcome(a) ||
    (a.driver?.state === "failed" && !model.read[failureSeen(a)])
  )
    return false;
  const open = model.agent?.m === a.m && model.agent.term === a.term;
  return !open || showsManaged(model, a.box.box);
}
/** Whether an agent's row sits inside a closed box fold (Stopped or Managed). */
export function inClosedFold(model: HubStore, a: Agent | undefined) {
  if (!a?.box) return false;
  return (
    (inStoppedFold(model, a) && !showsStopped(model, a.box.box)) ||
    (inManagedFold(model, a) && !showsManaged(model, a.box.box))
  );
}
/** When a box's agent was started, or last resumed where the hub says: else when it was
 * created, which its ID begins with, in ms (api.md §2.9, "agent.start"). "Continue here" makes
 * a new agent. */
const begun = (a: Agent) =>
  a.driver?.startedAt ??
  parseInt(/^a-([0-9a-f]{12})-/.exec(a.term)?.[1] ?? "0", 16);
/** Agents as the list shows them: box by box. A box's rows go newest
 * first, by when each was started or resumed, then its managed ones, and after them its stopped
 * ones, each in the same order. No row moves as work begins or ends, whatever order the hub sent
 * them in. */
export function listOrder(model: HubStore) {
  const boxes = model.boxes.map((box) => box.box);
  const place = (a: Agent) => (a.box ? boxes.indexOf(a.box.box) : boxes.length);
  const fold = (a: Agent) =>
    inStoppedFold(model, a) ? 2 : inManagedFold(model, a) ? 1 : 0;
  return model.listed.sort(
    (a, b) =>
      place(a) - place(b) ||
      fold(a) - fold(b) ||
      begun(b) - begun(a) ||
      (a.term < b.term ? 1 : a.term > b.term ? -1 : 0),
  );
}
// The heading's word for each of the contract's statuses (api.md §2.9).
const words: Record<BoxStatus, string> = {
  preparing: "Preparing…",
  incomplete: "Setup failed",
  pending: "Not installed",
  stopped: "Stopped",
  starting: "Starting…",
  running: "",
  recovering: "Recovering",
  restart: "Needs a restart",
  stopping: "Stopping…",
  failed: "Failed",
  deleting: "Deleting…",
  unknown: "Unknown",
};
/** Reasons whose word says more than the status does. */
const reasonWords: Partial<Record<BoxReason, string>> = {
  settings_changed: "Needs a restart",
  stalled: "Needs a restart",
  recovery_failed: "Needs a restart",
  start_unconfirmed: "Not confirmed",
  stop_unconfirmed: "Not confirmed",
  unit_active: "Still running",
  closed: "Closed",
};
// Orange is for a box that waits for the user; the rest are as quiet as "unreachable".
const waiting = new Set([
  "Not deleted",
  "Not installed",
  "Failed",
  "Needs a restart",
  "Not confirmed",
  "Still running",
  "Closed",
]);
export const boxWaits = (note: string) => waiting.has(note);
// With boxes off, the hub checks on no box: one recorded as running may or may not be.
const unchecked = (box: Box, off: boolean) =>
  off && box.kind !== "host" && box.phase === "running";
/** The word a box's heading shows, or "" while it runs normally. */
export function boxNote(box: Box, off = false, pending?: BoxPress | "delete") {
  if (pending === "delete") return words.deleting;
  if (pending === "stop") return words.stopping;
  if (box.deletion) return "Not deleted";
  if (unchecked(box, off)) return "Not checked";
  // Nothing for the user to fix, whatever stopped it.
  if (startsItself(box)) return words.stopped;
  const { status } = boxStatus(box);
  // An incompatible box needs a restart whatever else is said of it.
  if (status === "restart") return words.restart;
  const reason = boxReason(box);
  return (reason && reasonWords[reason]) || words[status];
}
/** Keep the conversation in place until the hub confirms the request. */
export function conversationBoxNote(model: HubStore, box: Box) {
  if (model.boxAsks.pending(box) === "delete") return words.deleting;
  // A host that starts itself is said where the user acts.
  if (startsItself(box)) return "";
  return boxNote(box, !!model.boxSupport?.off).replace("…", "");
}
/** The sentence under a box's heading: only what its word and button don't say. */
export function boxWhy(box: Box, off = false) {
  if (unchecked(box, off)) return "";
  const host = box.kind === "host";
  switch (boxReason(box)) {
    case "check_failed":
      return `Couldn't check ${host ? "the host" : "this box"}.`;
    case "incomplete":
      return "It can't start. Create a new box.";
    case "start_failed":
      // A host that starts itself has nothing to mend.
      if (startsItself(box)) return "";
      return box.why
        ? `Didn't start: ${box.why}`
        : "Didn't start. The hub's log says why.";
    case "start_unconfirmed":
    case "stop_unconfirmed":
      return host
        ? boxStatus(box).why.replace("the box", "the host")
        : boxStatus(box).why;
  }
  return "";
}
/** What a box offers (app-boxes-buttons-ux.md §1): the action in its sheet, and the button under
 * its heading, which only a box that waits for the user has. */
export type BoxOffer = {
  press: BoxPress;
  button: "" | "Start" | "Stop…" | "Check again";
};
export const canDelete = (m: HubStore, b: Box) =>
  m.boxSupport?.delete &&
  !m.boxSupport.off &&
  b.kind !== "host" &&
  b.reason !== "closed" &&
  b.phase !== "deleting" &&
  (b.phase !== "creating" || b.reason === "incomplete");

export function boxOffer(box: Box, off = false): BoxOffer | undefined {
  const offer = offered(box, off);
  if (box.kind !== "host") return offer;
  // The host starts itself, and a Stop of it ends every agent on it: it has a button only
  // where that doesn't mend it, and no ⋯.
  if (!startsItself(box) && offer?.button) return offer;
}
function offered(box: Box, off: boolean): BoxOffer | undefined {
  if (
    off ||
    !["creating", "stopped", "starting", "running", "stopping"].includes(
      box.phase,
    )
  )
    return;
  const stop = (button: BoxOffer["button"] = ""): BoxOffer => ({
    press: "stop",
    button,
  });
  const reason = boxReason(box);
  if (box.router === "restart" || reason === "incompatible")
    return stop("Stop…");
  const up = box.phase === "running" || box.phase === "starting";
  switch (reason) {
    case "incomplete":
      return;
    case "stalled":
    case "recovery_failed":
    case "settings_changed":
    case "unit_active":
    case "closed":
    case "stop_unconfirmed":
      return stop("Stop…");
    case "start_unconfirmed":
      return stop("Check again");
    case "check_failed":
      if (up) return stop("Check again");
  }
  if (box.phase === "stopped") return { press: "start", button: "Start" };
  return up ? stop() : undefined;
}
const sheetWhys: Partial<Record<BoxReason, string>> = {
  unit_active: "A process noclip didn't expect is running.",
  closed: "The hub's log says why.",
  check_failed: "Couldn't check this box.",
};
/** The sheet's sentence on why the box waits. */
export function boxSheetWhy(box: Box) {
  const reason = boxReason(box);
  // Of the host it says what follows the Stop: its title has the state.
  if (box.kind === "host")
    return reason === "closed"
      ? "It stays closed; the hub's log says why."
      : "The host starts again with the next agent or message.";
  if (box.router === "restart") return boxStatus(box).why;
  if (!reason || reason === "incomplete" || reason === "pending_install")
    return "";
  return sheetWhys[reason] ?? boxStatus(box).why;
}
/** What Stop would end. */
export function stopWarning(box: Box, agents: Agent[], deleting = false) {
  // Nothing can be running in a box that's just starting.
  if (!deleting && box.phase === "starting" && !box.reason && !box.router)
    return "Files stay.";
  const host = box.kind === "host";
  // Out of touch, the list shows what was last seen, not what runs.
  const reason = boxReason(box);
  const known =
    box.phase === "running" &&
    !box.router &&
    reason !== "closed" &&
    reason !== "stop_unconfirmed";
  // Those whose process still runs. One that waits for an answer would lose its turn too.
  const runs = agents.filter(
    (a) => a.driver?.state !== "stopped" && a.driver?.state !== "failed",
  );
  const count = runs.length;
  const unfinished = runs.filter(
    (a) =>
      ["working", "blocked", "unknown"].includes(a.status) ||
      a.background?.agents ||
      a.background?.commands,
  ).length;
  if (deleting) {
    if (
      box.phase === "creating" ||
      (box.phase === "stopped" &&
        !["unit_active", "check_failed"].includes(reason ?? ""))
    )
      return "";
    if (!known)
      return "Can't tell what's running in it. Everything in it will be stopped.";
    if (!count) return "";
    return `${count === 1 ? "1 agent is" : count + " agents are"} running${unfinished ? ", " + unfinished + " with unfinished work" : ""}. ${count === 1 ? "It" : "They"} will be stopped.`;
  }
  if (!known)
    return `${host ? "Ends every host agent." : "Can't tell what's running."} ${boxWarnings.stop}`;
  if (!count) return "No agents running. Files stay.";
  const what = `${count} agent${count > 1 ? "s" : ""}`;
  if (host)
    return `Ends ${what}${unfinished ? `, ${unfinished} in the middle of work` : ""}. Files stay.`;
  if (!unfinished) return `${what} running. Files stay.`;
  const whose = unfinished < count ? `${what} running, ${unfinished}` : what;
  return `${whose} with unfinished work. It may be lost; files stay.`;
}
/** Whether noclip shows an agent's conversation and writes to it. It can't to a box's or host
 * agent that a later version left, whose harness this one can't start. */
export const talksTo = (a: Agent) => a.transcript !== false;
/** Whether the hub is from before Send resumes, under an app that's newer: an update under way,
 * or a version gone back. Nothing here resumes its agents, and reloading gets the app that goes
 * with the hub. */
export const beforeSendResumes = (model: HubStore) =>
  !!model.boxSupport && !model.boxSupport.sendResumes;
/**
 * Why the composer can't send to a box agent, or "" when it can. The first that applies: its box
 * is gone; boxes are off (never the host); its box takes no work now; its own state. None holds
 * an ended agent that can be resumed, on a box that takes work or a stopped host: Send resumes it.
 */
export function boxHold(model: HubStore, a: Agent) {
  const box = boxOf(model, a);
  if (!a.box) return "";
  if (!box) return "Can't send: this agent's box is gone";
  if (model.boxAsks.pending(box) === "delete")
    return "Can't send: this box is being deleted";
  const off = !!model.boxSupport?.off;
  if (off && box.kind !== "host")
    return `Can't send yet. Boxes are off: ${model.boxSupport!.off}`;
  // An ended agent on a stopped host is held by having ended, not by the host.
  const wakes =
    startsItself(box) &&
    (a.driver?.state === "stopped" || a.driver?.state === "failed");
  // Not by the word: a running box whose settings changed still takes work. The router says
  // whether it does (api.md §2.9), and a closed box refuses everything.
  if (
    !wakes &&
    (unchecked(box, off) ||
      box.phase !== "running" ||
      box.router ||
      boxReason(box) === "closed")
  )
    return `Can't send yet: ${box.kind === "host" ? "Host" : `box ${box.label}`} · ${boxNote(box, off)}`;
  if (!a.driver) return "";
  if (a.driver.resume && talksTo(a) && beforeSendResumes(model))
    return "Reload noclip to send to this agent";
  // A starting or initializing agent takes a message too: it waits for the agent.
  const ended = {
    stopping: "Can't send: the agent is stopping",
    stopped: !talksTo(a)
      ? `Can't resume ${a.harnessName} with this version of noclip`
      : a.driver.resume
        ? ""
        : "Can't send: the agent is stopped",
    failed: a.driver.resume ? "" : "Can't send: the agent didn't start",
    unconfirmed: "Can't send: noclip can't tell what became of this agent",
    starting: "",
    initializing: "",
    live: "",
  }[a.driver.state];
  if (ended) return ended;
  if (lostTrack(a)) return "Can't send: stop the agent first";
  return talksTo(a)
    ? ""
    : `Can't send to ${a.harnessName} with this version of noclip`;
}
