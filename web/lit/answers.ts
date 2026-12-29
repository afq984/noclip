import type { Clip, TranscriptEvent } from "../shared/protocol.ts";

type Said = Extract<TranscriptEvent, { kind: "text" }>;

/** A text that may be part of an answer: one sent to the user while the turn went on isn't. */
const closing = (e: TranscriptEvent) => e.kind === "text" && !e.toUser;

/** A turn's answer: what the agent said after its last step. */
export type Answer = { parts: Said[]; at: number | undefined };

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
    while (end > from && !closing(events[end - 1]!)) end--;
    let first = end;
    while (first > from && closing(events[first - 1]!)) first--;
    from = to;
    tail = undefined;
    if (first === end) continue;
    const parts = events.slice(first, end) as Said[];
    // One that is still being written isn't whole.
    if (parts.some((p) => p.more?.writing)) continue;
    const { id, ts } = parts.at(-1)!;
    tail = { parts, at: ts ? Date.parse(ts) : undefined };
    byID.set(id, tail);
  }
  return { byID, tail };
}

/** What stands directly above an answer's line: the text it ends with, at `end`, and all the
 * agent's text before that up to the next thing on screen that isn't its text. `seen` says what
 * each event is on screen. `open`: nothing closes it off here, so it may begin further back. */
export function textAbove(
  events: readonly TranscriptEvent[],
  end: number,
  seen: (e: TranscriptEvent) => "text" | "other" | "none",
) {
  const parts: Said[] = [];
  let i = end;
  for (; i >= 0; i--) {
    const e = events[i]!,
      as = seen(e);
    if (as === "other") break;
    if (as === "text") parts.unshift(e as Said);
  }
  return { parts, open: i < 0 };
}
