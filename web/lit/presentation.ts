import "./age.ts";
import { attachmentName } from "../shared/files.ts";
import { driverShown, endedAsking, lostOutcome } from "./driver-word.ts";
import { mustCatchUp } from "./catch-up.ts";
import { html, nothing } from "lit";
import type { Agent, Status } from "../shared/protocol.ts";
export const statusWords: Record<Status, string> = {
  blocked: "Needs you",
  idle: "Idle",
  working: "Working",
  done: "Done",
  unknown: "Unknown",
};
/** A newer hub may send a status this build doesn't know: it reads as Unknown. */
export const stateWord = (status: Status) =>
  statusWords[status] ?? statusWords.unknown;
export const statusMarks: Record<Status, string> = {
  blocked: "▲",
  idle: "○",
  working: "◐",
  done: "●",
  unknown: "◌",
};
/** The one status word the header, list and live region use. */
export function statusWord(a: Agent) {
  // Whatever it was at: it's the agent that ends, not a turn.
  if (a.driver?.state === "stopping") return "Stopping…";
  if (mustCatchUp(a)) return "Has to catch up";
  // A box's or host agent is blocked on its `questions`; it never carries an `ask`.
  const asked = a.status === "blocked" ? a.questions?.[0] : undefined;
  if (asked?.kind === "plan") return "Has a plan";
  return a.ask?.kind === "question" || asked || endedAsking(a)
    ? "Has a question"
    : a.ask?.kind === "permission"
      ? "Needs approval"
      : (driverShown(a)?.word ??
        (lostOutcome(a) ? "Cut off" : stateWord(a.status)));
}
/** "as of 09:56" for a last-known state, or "" when the hub gave no time. */
export const asOf = (a: Agent) =>
  a.asOf === undefined ? "" : `as of ${time(a.asOf)}`;
/** Oldest first; an agent the hub gave no time for goes after the others. */
export const bySince = (a: Agent, b: Agent) =>
  (a.since ?? Number.MAX_SAFE_INTEGER) - (b.since ?? Number.MAX_SAFE_INTEGER);
export function status(a: Agent, now = Date.now()) {
  const catchUp = mustCatchUp(a);
  const mark = catchUp
    ? "blocked"
    : (driverShown(a)?.mark ?? (lostOutcome(a) ? "unknown" : a.status));
  // A box agent out of contact keeps its last-known state, dated, not timed.
  const since = a.turnStartedAt ?? a.since;
  const age =
    a.driver?.state === "stopping"
      ? nothing
      : a.box && a.stale
        ? asOf(a) && ` · ${asOf(a)}`
        : !catchUp && a.status === "working" && since !== undefined
          ? html` ·
              <hub-age .since=${since} .now=${now} precise></hub-age>`
          : nothing;
  return html`<span class=${`status ${catchUp ? "blocked" : a.status}`}
    ><span aria-hidden="true" class=${`mark mark--${mark}`}></span
    >${statusWord(a)}${age}</span
  >`;
}
export const lineCount = (n: number) => `${n} ${n === 1 ? "line" : "lines"}`;
export function time(time: number) {
  return new Date(time).toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}

/** The time of day of what happened today, else its day. */
export function dayOrTime(at: number) {
  const then = new Date(at),
    now = new Date();
  if (then.toDateString() === now.toDateString()) return time(at);
  return then.toLocaleDateString("en-GB", {
    day: "numeric",
    month: "short",
    ...(then.getFullYear() === now.getFullYear() ? {} : { year: "numeric" }),
  });
}
/** A home folder, where a path starts with one: a host's, a box's or a Mac's. */
const userHome = /^(?:\/(?:home|Users)\/[^/]+|\/root)(?=\/|$)/;
/** A file as its row names it: from the agent's folder, else from home (`cwd` comes with `~`,
 * event paths don't). */
export function shownPath(path: string, cwd?: string) {
  const short = path.replace(userHome, "~");
  const from = [short, path].find((p) => cwd && p.startsWith(`${cwd}/`));
  return from ? from.slice(cwd!.length + 1) : short;
}

/** A diff's file by name, and for a moved or copied one where to. Git's quoted names can have
 * line breaks and marks that turn the text around: they're shown, not acted on. */
export const namedFile = (file: {
  path: string;
  moveTo?: string | undefined;
}) =>
  attachmentName(file.path) +
  (file.moveTo ? ` → ${attachmentName(file.moveTo)}` : "");

/** `namedFile` for the eye: each name keeps to itself, so that two written from the right don't
 * change places around the arrow. */
export const shownFile = (file: {
  path: string;
  moveTo?: string | undefined;
}) =>
  html`<bdi>${attachmentName(file.path)}</bdi>${
      file.moveTo ? html` → <bdi>${attachmentName(file.moveTo)}</bdi>` : nothing
    }`;
