import type { Clip, TranscriptEvent } from "../shared/protocol.ts";

type Said = Extract<TranscriptEvent, { kind: "text" }>;

/** A turn's answer: what the agent said after its last step. */
export type Answer = {
  parts: Said[];
  at: number | undefined;
  /** It begins with the first event here: where earlier ones aren't loaded, it may have begun
   * among those. */
  leads: boolean;
};

/** Whether a turn starts here. A message the harness took mid-turn starts none. */
export const starts = (e: TranscriptEvent) =>
  e.kind === "user" && e.source === "prompt" && !e.mid;

type Answers = {
  /** Each turn's answer, by the ID of the text it ends with. */
  byID: Map<string, Answer>;
  /** That of the turn that is last here, which may still run and so have none yet. */
  tail: Answer | undefined;
};

/** Read once for each page of events: every turn on screen asks. */
const read = new WeakMap<readonly TranscriptEvent[], Answers>();

/** A turn's answer is its last run of text, also when steps follow it. */
export function answers(events: readonly TranscriptEvent[]): Answers {
  let found = read.get(events);
  if (!found) read.set(events, (found = find(events)));
  return found;
}

function find(events: readonly TranscriptEvent[]): Answers {
  const byID = new Map<string, Answer>();
  let tail: Answer | undefined;
  let from = 0;
  for (let to = 1; to <= events.length; to++) {
    if (to < events.length && !starts(events[to]!)) continue;
    let end = to;
    while (end > from && events[end - 1]!.kind !== "text") end--;
    let first = end;
    while (first > from && events[first - 1]!.kind === "text") first--;
    from = to;
    tail = undefined;
    if (first === end) continue;
    const parts = events.slice(first, end) as Said[];
    const leads = first === 0;
    // One that is still being written isn't whole.
    if (parts.some((p) => p.more?.writing)) continue;
    const { id, ts } = parts.at(-1)!;
    tail = { parts, at: ts ? Date.parse(ts) : undefined, leads };
    byID.set(id, tail);
  }
  return { byID, tail };
}
