import type { Box, BoxReason } from "./protocol.ts";

/** The one status a box shows, from its phase, router and reason (api.md §2.9). */
export type BoxStatus =
  | "preparing"
  | "incomplete"
  | "pending"
  | "stopped"
  | "starting"
  | "running"
  | "recovering"
  | "restart"
  | "stopping"
  | "failed"
  | "deleting";
type Shown = { status: BoxStatus; why: string };
const phases: Record<Box["phase"], Shown> = {
  creating: { status: "preparing", why: "Preparing the box." },
  stopped: { status: "stopped", why: "" },
  starting: { status: "starting", why: "" },
  running: { status: "running", why: "" },
  stopping: { status: "stopping", why: "" },
  deleting: { status: "deleting", why: "" },
};
const reasons: Record<BoxReason, Shown> = {
  incomplete: { status: "incomplete", why: "Setup didn't finish, so this box can't start." },
  pending_install: { status: "pending", why: "Created, but not installed yet. Start tries again." },
  start_failed: { status: "failed", why: "The last start failed." },
  exited: { status: "failed", why: "The box stopped by itself." },
  start_unconfirmed: { status: "starting", why: "Can't confirm whether the box started." },
  stop_unconfirmed: { status: "stopping", why: "Can't confirm that the box has stopped." },
  stalled: { status: "recovering", why: "An agent's output can't be read. Stop that agent." },
};
export function boxStatus(box: Box): Shown {
  if (box.router === "restart")
    return { status: "restart", why: "This box's version is too old. Stop it, then start it." };
  if (box.reason) return reasons[box.reason];
  if (box.router) return { status: "recovering", why: "Reconnecting to the box." };
  return phases[box.phase];
}
