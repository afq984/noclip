import { isBoxTarget } from "../shared/box-address.ts";
import type { Agent, Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

export function boxOf(model: HubStore, a: Agent | undefined) {
  return a?.box ? model.boxes.find((box) => box.box === a.box?.box) : undefined;
}
/** What keeps a box from taking work, or "" while it runs normally. */
export function boxNote(box: Box) {
  if (box.phase === "running")
    return box.router === "recovering"
      ? "Recovering"
      : box.router === "restart"
        ? "Needs a restart"
        : "";
  return {
    creating: "Creating…",
    stopped: "Stopped",
    starting: "Starting…",
    stopping: "Stopping…",
    deleting: "Deleting…",
  }[box.phase];
}
/** Why the composer can't send to a box agent, or "" when it can. */
export function boxHold(model: HubStore, a: Agent) {
  const box = boxOf(model, a);
  if (!a.box) return "";
  // The app sends no box message yet, and the hub refuses a terminal send that names a box
  // (api.md §2.9).
  if (isBoxTarget(a.m)) return "Can't send to agents in boxes yet";
  if (!box) return "Can't send: this agent's box is gone";
  const note = boxNote(box);
  if (note) return `Can't send yet: box ${box.label} · ${note}`;
  return a.outcome === "unknown" ? "Resume the agent to send" : "";
}
