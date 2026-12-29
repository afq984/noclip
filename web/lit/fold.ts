import type { TranscriptEvent } from "../shared/protocol.ts";
import { answers } from "./answers.ts";
import { groupEvents, ownRow, placeKey } from "./grouping.ts";
import { parseMarkdown } from "./markdown.ts";

// A finished turn folds to what was said: its steps, thinking and short remarks stand behind one
// line under the message that began it.

type Call = Extract<TranscriptEvent, { kind: "call" }>;
type Result = Extract<TranscriptEvent, { kind: "result" }>;

/** From one message to the next: a turn, or a part of one where a message came during it. */
type Stretch = {
  /** The message it stands under; none where that isn't loaded. */
  opens: TranscriptEvent | undefined;
  events: TranscriptEvent[];
  /** What it keeps to itself when folded. */
  hides: TranscriptEvent[];
  /** Whether its turn is the last one here, which may still run. */
  tail: boolean;
  /** Whether it ended with an error or by Stop, or was cut off: then its steps explain it. */
  broken: boolean;
  /** Whether its turn said anything. */
  said: boolean;
  /** Its calls that have no result. */
  unanswered: Call[];
  /** The calls of its whose results say they run on. */
  onward: Set<string>;
  steps: number;
  failed: number;
  /** How long it worked, without the waits for the user; none where a time is missing. */
  ms: number | undefined;
  /** When its last record was written; 0 where that isn't said. */
  last: number;
  /** The rows that all of `hides` take, once reckoned. */
  rows?: { thinking: boolean; count: number };
};

const at = (e: TranscriptEvent | undefined) =>
  e?.ts ? Date.parse(e.ts) : undefined;

/** An event never changes, so what takes reading it is read once: this runs again for every new
 * page, also while a text is being written. */
function once<E extends object, T>(of: (event: E) => T) {
  const known = new WeakMap<E, T>();
  return (event: E) => {
    let found = known.get(event);
    if (found === undefined) known.set(event, (found = of(event)));
    return found;
  };
}

/** A short remark on the way: up to 300 characters, with no heading, list, table or code, and no
 * file it names that can be opened. */
export const remark = once(
  (e: Extract<TranscriptEvent, { kind: "text" }>) =>
    !e.more &&
    !e.links?.length &&
    !e.boxLinks?.length &&
    e.text.length <= 300 &&
    parseMarkdown(e.text).every(
      (block) => !["heading", "list", "table", "code"].includes(block.kind),
    ),
);

const ending = once((e: Result) => e.status);

const read = new WeakMap<readonly TranscriptEvent[], Stretch[]>();

/** Read once for each page of events. */
function stretches(events: readonly TranscriptEvent[]) {
  let found = read.get(events);
  if (!found) read.set(events, (found = split(events)));
  return found;
}

function split(events: readonly TranscriptEvent[]): Stretch[] {
  const answered = new Set(
    [...answers(events).byID.values()].flatMap((a) => a.parts.map((p) => p.id)),
  );
  const results = new Map<string, Result>();
  const calls = new Map<string, Call>();
  for (const e of events)
    if (e.kind === "result") results.set(e.callId, e);
    else if (e.kind === "call") calls.set(e.callId, e);
  /** Whether a call, with its result, may be out of sight: not what was said between the two. */
  const step = (call: Call) =>
    !ownRow(call) && !results.get(call.callId)?.channel;
  const hideable = (e: TranscriptEvent) => {
    switch (e.kind) {
      case "thinking":
        return true;
      case "call":
        return step(e);
      case "result": {
        const call = calls.get(e.callId);
        return !e.channel && (!call || step(call));
      }
      case "text":
        return !e.toUser && !answered.has(e.id) && remark(e);
      default:
        return false;
    }
  };

  const found: Stretch[] = [];
  let turn = 0;
  const turns: { said: boolean; of: Stretch[] }[] = [{ said: false, of: [] }];
  let now: TranscriptEvent[] = [];
  const close = () => {
    if (!now.length) return;
    const first = now[0]!;
    const opens =
      first.kind === "user" && first.source === "prompt" ? first : undefined;
    const unanswered: Call[] = [];
    const onward = new Set<string>();
    let steps = 0,
      failed = 0,
      waited = 0,
      timed = true,
      broken = false,
      end: number | undefined;
    for (const e of now) {
      if (e.kind === "text") turns[turn]!.said = true;
      if (
        e.kind === "call" ||
        e.kind === "result" ||
        e.kind === "text" ||
        e.kind === "thinking"
      )
        end = at(e) ?? end;
      if (e.kind === "thinking") steps++;
      else if (e.kind === "call") {
        const result = results.get(e.callId);
        if (!ownRow(e)) steps++;
        else if (result) {
          const asked = at(e),
            answered = at(result);
          if (asked === undefined || answered === undefined) timed = false;
          else waited += answered - asked;
        }
        if (!result) unanswered.push(e);
        else if (ending(result) === "running") onward.add(e.callId);
      } else if (e.kind === "result") {
        const status = ending(e);
        if (status === "error" || status === "denied") failed++;
        if (status === "stopped") broken = true;
      } else if (
        e.kind === "notice" &&
        ["failed", "interrupted", "cut-off"].includes(e.code)
      )
        broken = true;
    }
    const from = at(opens);
    const stretch: Stretch = {
      opens,
      events: now,
      hides: now.filter(hideable),
      tail: false,
      broken,
      said: false,
      unanswered,
      onward,
      steps,
      failed,
      ms:
        timed && from !== undefined && end !== undefined
          ? Math.max(0, end - from - waited)
          : undefined,
      last: end ?? 0,
    };
    found.push(stretch);
    turns[turn]!.of.push(stretch);
    now = [];
  };
  for (const e of events) {
    if (e.kind === "user" && e.source === "prompt") {
      close();
      if (!e.mid && found.length) {
        turns.push({ said: false, of: [] });
        turn++;
      }
    }
    now.push(e);
  }
  close();
  // A turn that ended badly stays as a whole, also the part before a message sent during it.
  for (const t of turns) {
    const broken = t.of.some((s) => s.broken) || endsBadly(t.of);
    for (const s of t.of) {
      s.said = t.said;
      s.broken = broken;
    }
  }
  for (const s of turns.at(-1)!.of) s.tail = true;
  return found;
}

/** A "cut" or an "error" notice ends a turn only where the agent did nothing after: an error
 * of a step it went on from is a failed step's. */
function endsBadly(turn: Stretch[]) {
  const last = turn
    .flatMap((s) => s.events)
    .findLast((e) =>
      e.kind === "notice"
        ? e.code === "cut" || e.code === "error"
        : ["text", "call", "result", "thinking"].includes(e.kind),
    );
  return last?.kind === "notice";
}

/** What the reader of a conversation has seen and chosen of its turns. */
export type FoldView = {
  /** The last record there was when the conversation was opened: a turn that ended by then is
   * folded. Unset until the hub has answered, so that all of what was kept from before folds. */
  since: number | undefined;
  /** The turns that ran while the conversation was on screen. */
  live: Set<string>;
  /** Opened or closed by hand. */
  chosen: Map<string, boolean>;
  /** Whether one earlier page has been asked for, the folded ones not filling the screen. */
  filled: boolean;
};

export const foldView = (): FoldView => ({
  since: undefined,
  live: new Set(),
  chosen: new Map(),
  filled: false,
});

/** The line that stands for, or above, what a turn keeps to itself. */
export type FoldLine = {
  /** By which it's found on screen, as a row is by its event. */
  id: string;
  /** What the reader's choice is kept by. */
  keys: string[];
  open: boolean;
  words: string;
};

export type Folds = {
  /** The line of the turn whose beginning isn't loaded, above all there is. */
  top: FoldLine | undefined;
  /** The other lines, by the ID of the message each stands under. */
  below: Map<string, FoldLine>;
  /** The IDs of the events that aren't drawn. */
  hidden: Set<string>;
  /** The line that stands for each of them, by the reader's key of the event. */
  standsFor: Map<string, FoldLine>;
  /** Whether the last turn here ran while on screen and is over. */
  ended: boolean;
};

export const noFolds: Folds = {
  top: undefined,
  below: new Map(),
  hidden: new Set(),
  standsFor: new Map(),
  ended: false,
};

export function lasted(ms: number) {
  const s = Math.max(1, Math.round(ms / 1000));
  return s < 60
    ? `${s}s`
    : s < 3600
      ? `${Math.floor(s / 60)}m ${s % 60}s`
      : `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
}

export function folds(
  events: readonly TranscriptEvent[],
  view: FoldView,
  now: {
    /** Whether the last turn here still runs. */
    running: boolean;
    /** Whether this call's subagent or command still runs. */
    runs: (call: string) => boolean;
    thinkingHidden: boolean;
    /** Whether the conversation has more before these events. */
    earlier: boolean;
    /** Whether the times say how long it worked: a terminal agent's wait for a permission
     * isn't recorded. */
    timed: boolean;
    /** The events a chat message stands at, which stay. */
    cards?: ReadonlyMap<string, unknown> | undefined;
  },
): Folds {
  const found: Folds = {
    top: undefined,
    below: new Map(),
    hidden: new Set(),
    standsFor: new Map(),
    ended: false,
  };
  for (const s of stretches(events)) {
    const keys = [...(s.opens ? [s.opens] : []), s.events.at(-1)!].map(
      placeKey,
    );
    if (s.tail && now.running) {
      for (const key of keys) view.live.add(key);
      continue;
    }
    if (s.tail && keys.some((key) => view.live.has(key))) found.ended = true;
    if (!s.said || s.broken || s.unanswered.some((c) => !now.runs(c.callId)))
      continue;
    const still = new Set(
      [...s.unanswered.map((c) => c.callId), ...s.onward].filter(now.runs),
    );
    const hides = new Set(
      s.hides.filter(
        (e) =>
          !now.cards?.has(e.id) &&
          !((e.kind === "call" || e.kind === "result") && still.has(e.callId)),
      ),
    );
    if (
      (hides.size === s.hides.length
        ? allRows(s, now.thinkingHidden)
        : rows(s, hides, now.thinkingHidden)) < 3
    )
      continue;
    const chosen = keys
      .map((key) => view.chosen.get(key))
      .find((c) => c !== undefined);
    // A turn that ended on screen stands as it did, with no line: one coming in above its answer
    // would push down what's being read.
    if (
      chosen === undefined &&
      (keys.some((key) => view.live.has(key)) ||
        (view.since !== undefined && s.last > view.since))
    )
      continue;
    const open = chosen ?? false;
    // What's counted of a turn whose beginning isn't loaded would be a part.
    const partly = !s.opens && now.earlier;
    const line: FoldLine = {
      // By its last record, which stays when the beginning arrives.
      id: `turn:${keys.at(-1)!}`,
      keys,
      open,
      words: [
        s.opens && now.timed && s.ms !== undefined
          ? `Worked for ${lasted(s.ms)}`
          : "Worked",
        ...(s.steps && !partly
          ? [`${s.steps} ${s.steps === 1 ? "step" : "steps"}`]
          : []),
        ...(s.failed && !partly ? [`${s.failed} failed`] : []),
      ].join(" · "),
    };
    if (s.opens) found.below.set(s.opens.id, line);
    else found.top = line;
    if (!open)
      for (const e of hides) {
        found.hidden.add(e.id);
        found.standsFor.set(placeKey(e), line);
      }
  }
  return found;
}

function allRows(s: Stretch, thinking: boolean) {
  if (s.rows?.thinking !== thinking)
    s.rows = { thinking, count: rows(s, new Set(s.hides), thinking) };
  return s.rows.count;
}

/** How many rows these would take away: a group of steps is one, and so is a step by itself or a
 * remark. */
function rows(s: Stretch, hides: Set<TranscriptEvent>, thinking: boolean) {
  let found = 0;
  for (const chunk of groupEvents(s.events)) {
    const steps = chunk.filter(
      (e) => e.kind === "call" || e.kind === "thinking",
    );
    const gone = steps.filter(
      (e) => hides.has(e) && !(thinking && e.kind === "thinking"),
    ).length;
    if (steps.length >= 3) found += gone ? 1 : 0;
    else if (steps.length) found += gone;
    else if (chunk.some((e) => hides.has(e))) found++;
  }
  return found;
}
