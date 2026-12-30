import { driverNote } from "../shared/box-status.ts";
import type { Agent } from "../shared/protocol.ts";

/** A turn that ended without a result and without the user's doing. One that the user's own Stop
 * cut off is shown as stopped (api.md §2.9, `userStopped`). Of an agent noclip has lost track of,
 * `userStopped` says nothing: that was an earlier run's Stop, and it waits for the user now. */
export const lostOutcome = (a: Pick<Agent, "outcome" | "driver">) =>
  a.driver?.cutOff
    ? a.driver.state === "stopped"
    : a.outcome === "unknown" && (!a.driver?.userStopped || lostTrack(a));
/** The user stopped it, and its last task never finished: cut by this Stop, or before it with none
 * finished since. The harness may have answered for the turn that was cut (`interrupted` says so)
 * or not (`outcome` does). */
export const stoppedMidway = (
  a: Pick<Agent, "outcome" | "interrupted" | "turn" | "driver">,
) =>
  !!a.driver?.userStopped &&
  (a.outcome === "unknown"
    ? !lostTrack(a)
    : a.driver.state === "stopped" && a.interrupted === "user" && !a.turn);
const cutOffBy = {
  user: "Stopped",
  itself: "Cut off",
  noclip: "Stopped by noclip",
};
/** The grey line above the first message after cut-off work. A way of cutting off that this build
 * doesn't know says nothing. */
export function cutOffLine(by: keyof typeof cutOffBy | undefined) {
  const who = by && cutOffBy[by];
  return who
    ? `${who} while it was working. What it was writing then may be missing.`
    : undefined;
}
/** The user stopped it before it was ready: no failure to tell them of. With an outcome,
 * `userStopped` is about that turn's run instead, and a failure since is one. */
export const stoppedUnready = (a: Pick<Agent, "outcome" | "driver">) =>
  a.driver?.state === "failed" && !!a.driver.userStopped && !a.outcome;
/** noclip has lost track of it: it may still run, but noclip follows it no further and writes it
 * nothing but what stops it. Such an agent's `outcome` says only that it waits for the user. */
export const lostTrack = ({ driver: d }: Pick<Agent, "driver">) =>
  (d?.state === "starting" ||
    d?.state === "initializing" ||
    d?.state === "live") &&
  !!(d.reason || d.loss);
/** Its last turn ended with a question, and the next message answers it. A question within a turn
 * has a card instead (`questions`). */
export const endedAsking = (
  a: Pick<Agent, "box" | "status" | "turn" | "questions">,
) => !!a.box && a.status === "blocked" && !a.turn && !a.questions?.length;
/** What a box or host agent's driver says beyond its status (api.md §2.9): the word, the
 * driver's own line under it, if it has one, and the word's own mark, if it has one. A stopped or
 * failed agent's status is "unknown". */
export function driverShown(
  a: Agent,
): { word: string; line?: string; mark?: "error" | "ended" } | undefined {
  const d = a.driver;
  if (
    d?.cutOff &&
    (d.state === "stopped" || d.state === "stopping" || d.state === "failed")
  ) {
    const line =
      d.cutOff === "protocol"
        ? "noclip couldn't read its output"
        : d.cutOff === "limit"
          ? "noclip fell behind its output"
          : undefined;
    return {
      word:
        d.state === "stopped"
          ? "Cut off"
          : d.state === "failed"
            ? "Couldn't start"
            : "Stopping…",
      ...(d.state === "failed" ? { mark: "error" as const } : {}),
      ...(line ? { line } : {}),
    };
  }
  const stopped = { word: "Stopped", mark: "ended" } as const;
  switch (d?.state) {
    case "failed":
      if (stoppedUnready(a)) return stopped;
      // The harness wrote `error`: it's shown as text, and decides nothing.
      return {
        word: "Couldn't start",
        mark: "error",
        line: d.error?.split("\n").find((l) => l.trim()) ?? driverNote(d),
      };
    case "stopped":
      // A turn cut off without a result is the thing to know.
      return lostOutcome(a) ? undefined : stopped;
    case "stopping":
      return d.loss || d.reason
        ? { word: "Stopping…", line: driverNote(d) }
        : { word: "Stopping…" };
    case "unconfirmed":
      return { word: "Unknown", line: driverNote(d) };
    case "starting":
    case "initializing":
    case "live":
      if (lostTrack(a)) return { word: "Lost track", line: driverNote(d) };
      return d.state === "live" ? undefined : { word: "Starting…" };
  }
}
