import type { TranscriptEvent } from "../shared/protocol.ts";

/** What stands for an event on the screen: its row, the block and group it's in, and what was
 * opened there. A box numbers its IDs anew at times, and `uid` stays (api.md §2.9). Never for
 * merging or sorting. */
export const placeKey = (event: TranscriptEvent) => event.uid ?? event.id;

const isStep = (event: TranscriptEvent) =>
  event.kind === "call" || event.kind === "result" || event.kind === "thinking";

/** Whether a call is a row of its own, something said between the user and the agent: a plan or a
 * question. */
export const ownRow = (event: TranscriptEvent) =>
  event.kind === "call" &&
  (event.tool === "proposal" || event.tool === "question");

/** The same consecutive step groups drive rendering and unmeasured heights. */
export function groupEvents(
  events: TranscriptEvent[],
  split?: (event: TranscriptEvent) => boolean,
): TranscriptEvent[][] {
  const chunks: TranscriptEvent[][] = [];
  // A plan or a question is never one of a number of steps, and has its result wherever that
  // came.
  const alone = new Map<string, TranscriptEvent[]>();
  // A presented change's card stands below its group, so no later step joins that one, and a
  // result still to come goes back to its call there.
  const ended = new Set<TranscriptEvent[]>();
  const end = (chunk: TranscriptEvent[], event: TranscriptEvent) => {
    if (event.kind !== "result" || !event.presented) return;
    ended.add(chunk);
    for (const call of chunk)
      if (
        call.kind === "call" &&
        !chunk.some((e) => e.kind === "result" && e.callId === call.callId)
      )
        alone.set(call.callId, chunk);
  };
  for (const event of events) {
    if (event.kind === "notice" && event.code === "channel") continue;
    if (event.kind === "call" && ownRow(event)) {
      const chunk: TranscriptEvent[] = [event];
      alone.set(event.callId, chunk);
      chunks.push(chunk);
      continue;
    }
    const own = event.kind === "result" && alone.get(event.callId);
    if (own) {
      own.push(event);
      end(own, event);
      continue;
    }
    const previous = chunks.at(-1);
    if (
      isStep(event) &&
      !split?.(event) &&
      previous &&
      !ended.has(previous) &&
      isStep(previous[0]!) &&
      !split?.(previous[0]!) &&
      !ownRow(previous[0]!)
    )
      previous.push(event);
    else chunks.push([event]);
    end(chunks.at(-1)!, event);
  }
  return chunks;
}
