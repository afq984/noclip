import { driverNote } from "../shared/box-status.ts";
import type { Agent } from "../shared/protocol.ts";

/** A turn that ended without a result, without the user's doing, and that's still the thing to say.
 * One that the user's own Stop cut off is shown as stopped. A resumed run keeps the outcome until
 * it's live, in case it fails, and says nothing of it meanwhile (api.md §2.9). */
export const lostOutcome = (a: Pick<Agent, "outcome" | "driver">) =>
  a.outcome === "unknown" &&
  !a.driver?.userStopped &&
  a.driver?.state !== "starting" &&
  a.driver?.state !== "initializing";
/** What a box or host agent's driver says beyond its status (api.md §2.9): the word, and the
 * driver's own line under it, if it has one. A stopped or failed agent's status is "unknown". */
export function driverShown(
  a: Agent,
): { word: string; line?: string } | undefined {
  const d = a.driver;
  switch (d?.state) {
    case "failed":
      // The harness wrote `error`: it's shown as text, and decides nothing.
      return {
        word: "Couldn't start",
        line: d.error?.split("\n").find((l) => l.trim()) ?? driverNote(d),
      };
    case "stopped":
      // A turn cut off without a result is the thing to know.
      return lostOutcome(a) ? undefined : { word: "Stopped" };
    case "stopping":
      return d.loss || d.reason
        ? { word: "Stopping…", line: driverNote(d) }
        : { word: "Stopping…" };
    case "unconfirmed":
      return { word: "Unknown", line: driverNote(d) };
    case "starting":
    case "initializing":
    case "live":
      // With a reason or a loss the hub follows the agent no further.
      if (d.reason || d.loss)
        return { word: "Not followed", line: driverNote(d) };
      return d.state === "live" ? undefined : { word: "Starting…" };
  }
}
