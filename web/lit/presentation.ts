import "./age.ts";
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
  return a.ask?.kind === "question"
    ? "Has a question"
    : a.ask?.kind === "permission"
      ? "Needs approval"
      : a.outcome === "unknown"
        ? "Outcome unknown"
        : stateWord(a.status);
}
export function status(a: Agent, now = Date.now()) {
  const mark = a.outcome === "unknown" ? "unknown" : a.status;
  // A box agent out of contact keeps its last-known state, dated, not timed.
  const age =
    a.box && a.stale
      ? ` · as of ${time(a.asOf)}`
      : a.status === "working"
        ? html` ·
            <hub-age
              .since=${a.turnStartedAt ?? a.since}
              .now=${now}
              precise
            ></hub-age>`
        : nothing;
  return html`<span class=${`status ${a.status}`}
    ><span aria-hidden="true" class=${`mark mark--${mark}`}></span
    >${statusWord(a)}${age}</span
  >`;
}
export function time(time: number) {
  return new Date(time).toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}
