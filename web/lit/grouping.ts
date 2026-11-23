import type { TranscriptEvent } from "../shared/protocol.ts";

const isStep = (event: TranscriptEvent) =>
  event.kind === "call" || event.kind === "result" || event.kind === "thinking";

/** The same consecutive step groups drive rendering and unmeasured heights. */
export function groupEvents(
  events: TranscriptEvent[],
  split?: (event: TranscriptEvent) => boolean,
): TranscriptEvent[][] {
  const chunks: TranscriptEvent[][] = [];
  for (const event of events) {
    if (event.kind === "notice" && event.code === "channel") continue;
    const previous = chunks.at(-1);
    if (
      isStep(event) &&
      !split?.(event) &&
      previous &&
      isStep(previous[0]!) &&
      !split?.(previous[0]!)
    )
      previous.push(event);
    else chunks.push([event]);
  }
  return chunks;
}
