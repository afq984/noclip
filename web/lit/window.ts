import type { TranscriptEvent } from "../shared/protocol.ts";
import { groupEvents, placeKey } from "./grouping.ts";

export interface Turn {
  id: string;
  events: TranscriptEvent[];
  estimate: number;
}
/** Window by whole prompt turns, keeping a code block or expanded tool intact. */
export function turns(events: TranscriptEvent[]): Turn[] {
  const result: Turn[] = [];
  for (const event of events) {
    if (!result.length || (event.kind === "user" && event.source === "prompt"))
      result.push({ id: placeKey(event), events: [], estimate: 0 });
    const turn = result.at(-1)!;
    turn.events.push(event);
  }
  for (const turn of result) {
    for (const chunk of groupEvents(turn.events)) {
      const steps = chunk.filter(
        (event) => event.kind === "call" || event.kind === "thinking",
      ).length;
      // Folded groups render one summary; paired results live inside their call.
      if (steps >= 3) {
        turn.estimate += 56;
        continue;
      }
      const calls = new Set(
        chunk.flatMap((event) => (event.kind === "call" ? [event.callId] : [])),
      );
      for (const event of chunk) {
        if (event.kind === "result" && calls.has(event.callId)) continue;
        turn.estimate +=
          event.kind === "thinking" ||
          event.kind === "call" ||
          event.kind === "result"
            ? 46
            : event.kind === "user"
              ? 66 + (event.text.split("\n").length - 1) * 22
              : 40 +
                ("text" in event
                  ? Math.max(
                      event.text.split("\n").length,
                      Math.ceil(event.text.length / 80),
                    ) * 22
                  : 22);
      }
    }
    turn.estimate += 8;
  }
  return result;
}
export function offsets(
  items: Turn[],
  measured: Map<string, number>,
): number[] {
  const positions = [0];
  for (const item of items)
    positions.push(
      positions.at(-1)! + (measured.get(item.id) ?? item.estimate),
    );
  return positions;
}
export function indexAt(positions: number[], offset: number): number {
  let lo = 0,
    hi = positions.length - 1;
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (positions[mid]! <= offset) lo = mid;
    else hi = mid - 1;
  }
  return Math.min(lo, Math.max(0, positions.length - 2));
}
