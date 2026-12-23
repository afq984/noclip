import type { TranscriptEvent } from "../shared/protocol.ts";

/** What stands for an event on the screen: its row, the block and group it's in, and what was
 * opened there. A box numbers its IDs anew at times, and `uid` stays (api.md §2.9). Never for
 * merging or sorting. */
export const placeKey = (event: TranscriptEvent) => event.uid ?? event.id;

const isStep = (event: TranscriptEvent) =>
  event.kind === "call" || event.kind === "result" || event.kind === "thinking";

/** The same consecutive step groups drive rendering and unmeasured heights. */
export function groupEvents(
  events: TranscriptEvent[],
  split?: (event: TranscriptEvent) => boolean,
): TranscriptEvent[][] {
  const chunks: TranscriptEvent[][] = [];
  // A plan is a row of its own, never one of a number of steps, with its result wherever that
  // came.
  const plans = new Map<string, TranscriptEvent[]>();
  for (const event of events) {
    if (event.kind === "notice" && event.code === "channel") continue;
    if (event.kind === "call" && event.tool === "proposal") {
      const chunk: TranscriptEvent[] = [event];
      plans.set(event.callId, chunk);
      chunks.push(chunk);
      continue;
    }
    const plan = event.kind === "result" && plans.get(event.callId);
    if (plan) {
      plan.push(event);
      continue;
    }
    const previous = chunks.at(-1);
    if (
      isStep(event) &&
      !split?.(event) &&
      previous &&
      isStep(previous[0]!) &&
      !split?.(previous[0]!) &&
      !(previous[0]!.kind === "call" && previous[0]!.tool === "proposal")
    )
      previous.push(event);
    else chunks.push([event]);
  }
  return chunks;
}
