import type { Box, BoxReason, Driver } from "./protocol.ts";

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
  | "deleting"
  | "unknown";
type Shown = { status: BoxStatus; why: string };
const phases: Record<Box["phase"], Shown> = {
  creating: { status: "preparing", why: "Preparing the box." },
  stopped: { status: "stopped", why: "" },
  starting: { status: "starting", why: "" },
  running: { status: "running", why: "" },
  stopping: { status: "stopping", why: "" },
  deleting: { status: "deleting", why: "" },
};
const loggedOut = (others: boolean) => `Your agents on Host${others ? " and in other boxes" : ""} may get logged out.`;
/** What the app says before it asks the hub to create, change or stop a box. */
export const boxWarnings = {
  choose: (others: boolean) => `Choose the logins to copy. ${loggedOut(others)}`,
  /** `others`: there are boxes beside the one that gets the logins. The app can't know before
   * the copy whether Host has a login, so it claims none. */
  create: (names: string[], others: boolean) =>
    `Your ${new Intl.ListFormat("en").format(names)} ${names.length === 1 ? "login is copied in, if Host has one" : "logins are copied in, where Host has them"}. ${loggedOut(others)}`,
  add: (name: string, others: boolean) =>
    `The box has it from its next start. Your ${name} login is copied in then, if Host has one. ${loggedOut(others)}`,
  stop: "Unfinished work may be lost; files stay.",
};
/** What a check found. The box's status doesn't change with it. */
const notes = {
  check_failed: "Couldn't check this box. Try again.",
  settings_changed: "The hub's settings changed since this box started. Stop it, then start it.",
};
const reasons: Record<Exclude<BoxReason, keyof typeof notes | "unit_active" | "incompatible">, Shown> = {
  delete_stop: { status: "deleting", why: "noclip can't tell if this box has stopped. Nothing is deleted yet." },
  delete_files: { status: "deleting", why: "Some of it couldn't be deleted. It can't be started again." },
  delete_records: { status: "deleting", why: "Its files are deleted, but noclip still has its records." },
  incomplete: { status: "incomplete", why: "Setup didn't finish, so this box can't start." },
  pending_install: { status: "pending", why: "Created, but not installed yet. Start tries again." },
  start_failed: { status: "failed", why: "The last start failed." },
  exited: { status: "failed", why: "The box stopped by itself." },
  start_unconfirmed: { status: "starting", why: "Can't confirm whether the box started." },
  stop_unconfirmed: { status: "stopping", why: "Can't confirm that the box has stopped." },
  stalled: { status: "recovering", why: "An agent's output can't be read. Stop the box, start it, then send a message." },
  recovery_failed: { status: "recovering", why: "noclip can't reopen this box. Stop it, start it, then send a message." },
  closed: { status: "failed", why: "The hub has closed this box. Its log says why; Stop still works." },
};
const known = new Set<string>([...Object.keys(notes), ...Object.keys(reasons), "unit_active", "incompatible"]);
/** The box's reason, if this build knows it. A newer hub may send another: it then says nothing. */
export const boxReason = (box: Box): BoxReason | undefined =>
  box.reason && known.has(box.reason) ? box.reason : undefined;
/** A stopped or failed host is no obstacle: the hub starts it for a start or a resume of one of
 * its agents (api.md §2.9). A closed one, or one with an unexpected process, it can't. */
export const startsItself = (box: Box) =>
  box.kind === "host" &&
  box.phase === "stopped" &&
  !["closed", "unit_active"].includes(boxReason(box) ?? "");
export function boxStatus(box: Box): Shown {
  const reason = boxReason(box);
  // A phase this build doesn't know claims nothing.
  const phase: Shown = phases[box.phase] ?? { status: "unknown", why: "" };
  if (box.router === "restart" || reason === "incompatible")
    return { status: "restart", why: "This box speaks an incompatible version. Stop it, then start it." };
  if (reason === "check_failed" || reason === "settings_changed")
    return { status: box.router ? "recovering" : phase.status, why: notes[reason] };
  // A Start leaves it alone; Stop ends it.
  if (reason === "unit_active")
    return { status: "failed", why: "An unexpected box process is running. Stop the box to end it." };
  if (reason) return reasons[reason];
  if (box.router) return { status: "recovering", why: "Reconnecting to the box." };
  return phase;
}

/** The reasons of a driver that has a line of its own. */
type Told = Exclude<
  NonNullable<Driver["reason"]>,
  "stalled" | "session_moved" | "output_unusable"
>;
const drivers: Record<Told, string> = {
  start_failed: "The agent didn't start.",
  init_failed: "The agent started but didn't become ready.",
  start_unconfirmed: "Can't tell whether the agent started. Its name and session stay reserved; stopping the box ends it.",
  exit_unknown: "Can't learn whether the agent exited. Stopping the box ends it.",
  output_lost: "Part of its output may be missing.",
};
/** What a question's card says while a box's questions can't be answered from the app. */
export const answerNote = "Can’t be answered here yet. Press Stop, then write your answer.";
/** What the app says about a box agent's driver, or "" when there's nothing to add. */
export function driverNote(driver: Driver): string {
  if (driver.state === "stopped") {
    // How it ended, once it has: nothing is left to do about the output that was lost.
    if (driver.reason === "session_moved")
      return `It switched to another conversation, which noclip doesn't show.${driver.resume ? " A message returns to this one." : ""}`;
    if (driver.reason === "output_lost") return drivers.output_lost;
  }
  if (driver.loss) return "Some of this agent’s output can’t be read. To go on, stop its box, start it, then send a message.";
  if (driver.state === "stopping") return "If it doesn't exit, stop its box.";
  // One that noclip has lost track of (lit/driver-word.ts): what to do, on its row.
  if (driver.reason === "stalled" || driver.reason === "session_moved" || driver.reason === "output_unusable")
    return `Stop it, then ${driver.state === "live" ? "send a message" : "try again"}`;
  return driver.reason ? drivers[driver.reason] : "";
}
