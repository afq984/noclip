import { isBoxTarget } from "../shared/box-address.ts";
import { boxReason, boxStatus, type BoxStatus } from "../shared/box-status.ts";
import type { Agent, Box, BoxReason } from "../shared/protocol.ts";
import type { BoxPress } from "./box-asks.ts";
import type { HubStore } from "./model.ts";

export function boxOf(model: HubStore, a: Agent | undefined) {
  return a?.box ? model.boxes.find((box) => box.box === a.box?.box) : undefined;
}
/** Agents as the list shows them: box by box, each box's rows by `term`, then the terminals'.
 * A box agent's `term` is its ID, which begins with its creation time (hub-13b2-plan.md), so a
 * new agent goes last and no row moves, whatever order the hub sent them in. */
export function listOrder(model: HubStore) {
  const boxes = model.boxes.map((box) => box.box);
  const place = (a: Agent) => (a.box ? boxes.indexOf(a.box.box) : boxes.length);
  const id = (a: Agent) => (a.box ? a.term : "");
  return [...model.agents].sort(
    (a, b) =>
      place(a) - place(b) || (id(a) < id(b) ? -1 : id(a) > id(b) ? 1 : 0),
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
  "Not installed",
  "Failed",
  "Needs a restart",
  "Not confirmed",
  "Still running",
  "Closed",
]);
export const boxWaits = (note: string) => waiting.has(note);
// With boxes off, the hub checks on no box: one recorded as running may or may not be.
const unchecked = (box: Box, off: boolean) => off && box.phase === "running";
/** The word a box's heading shows, or "" while it runs normally. */
export function boxNote(box: Box, off = false) {
  if (unchecked(box, off)) return "Not checked";
  const { status } = boxStatus(box);
  // An incompatible box needs a restart whatever else is said of it.
  if (status === "restart") return words.restart;
  const reason = boxReason(box);
  return (reason && reasonWords[reason]) || words[status];
}
/** The sentence under a box's heading, for what a word can't say. */
export function boxWhy(box: Box, off = false) {
  if (unchecked(box, off)) return "Boxes are off, so noclip can't check it.";
  return boxReason(box) ? boxStatus(box).why : "";
}
/** What a box offers (app-boxes-buttons-ux.md §1): the action in its sheet, and the button under
 * its heading, which only a box that waits for the user has. */
export type BoxOffer = {
  press: BoxPress;
  button: "" | "Start" | "Stop…" | "Check again";
};
export function boxOffer(box: Box, off = false): BoxOffer | undefined {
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
/** Why the composer can't send to a box agent, or "" when it can. */
export function boxHold(model: HubStore, a: Agent) {
  const box = boxOf(model, a);
  if (!a.box) return "";
  // The app sends no box message yet, and the hub refuses a terminal send that names a box
  // (api.md §2.9).
  if (isBoxTarget(a.m)) return "Can't send to agents in boxes yet";
  if (!box) return "Can't send: this agent's box is gone";
  const off = !!model.boxSupport?.off;
  // Not by the word: a running box whose settings changed still takes work. The router says
  // whether it does (api.md §2.9), and a closed box refuses everything.
  if (
    unchecked(box, off) ||
    box.phase !== "running" ||
    box.router ||
    boxReason(box) === "closed"
  )
    return `Can't send yet: box ${box.label} · ${boxNote(box, off)}`;
  return a.outcome === "unknown" ? "Resume the agent to send" : "";
}
