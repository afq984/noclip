import type { Agent, BoxQuestion, HubMessage } from "./protocol.ts";

/** The bounds api.md §2.9 puts on what a box message carries, in encoded bytes. */
export const boxLimits = {
  label: 64,
  folder: 256,
  model: 128,
  name: 64,
  question: 1024,
  questions: 3072,
  /** One agents.snapshot, agents.page or agents.delta. */
  page: 64 * 1024, sends: 100,
};
/** A value's size as the hub's encoder writes it: Go spends six bytes on <, >, & and two line separators. */
export const encodedBytes = (v: unknown) =>
  new TextEncoder().encode(JSON.stringify(v).replace(/[<>&\u2028\u2029]/g, "\\u0000")).length;

/** The oldest open questions that fit, each cut to size, and how many are left out. */
export function shownQuestions(open: BoxQuestion[]) {
  const shown: BoxQuestion[] = [];
  for (const q of open) {
    let next = q;
    // The whole item counts. One that is too big keeps only as much of its first question's text as fits.
    let text = [...(q.parts[0]?.question ?? "")];
    while (encodedBytes(next) > boxLimits.question) {
      next = { id: q.id, since: q.since, parts: [{ question: text.join("") }], clipped: true };
      text = text.slice(0, Math.floor(text.length * 0.9));
    }
    if (encodedBytes([...shown, next]) > boxLimits.questions) break;
    shown.push(next);
  }
  return { shown, more: open.length - shown.length };
}

type Snapshot = Extract<HubMessage, { t: "agents.snapshot" }>;
const over = (a: Agent) => (a.driver?.state === "stopped" || a.driver?.state === "failed") && !a.outcome ? 1 : 0;
/**
 * A snapshot as the messages that carry it: whole records at one epoch and v, none left out, each message
 * within `limit`. Agents that have ended, with nothing unknown, come last.
 */
export function snapshotPages(snapshot: Snapshot, limit = boxLimits.page): HubMessage[] {
  const { epoch, v } = snapshot;
  const pages: Agent[][] = [[]];
  let room = limit - encodedBytes({ ...snapshot, agents: [], more: true });
  for (const a of [...snapshot.agents].sort((a, b) => over(a) - over(b))) {
    const size = encodedBytes(a) + 1;
    if (size > room && pages.at(-1)!.length) {
      pages.push([]);
      room = limit - encodedBytes({ t: "agents.page", epoch, v, agents: [], more: true });
    }
    pages.at(-1)!.push(a);
    room -= size;
  }
  const more = (i: number) => (i < pages.length - 1 ? { more: true as const } : {});
  return [
    { ...snapshot, agents: pages[0]!, ...more(0) },
    ...pages.slice(1).map((agents, i) => ({ t: "agents.page" as const, epoch, v, agents, ...more(i + 1) })),
  ];
}
