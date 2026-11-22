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
export const statusMarks: Record<Status, string> = {
  blocked: "▲",
  idle: "○",
  working: "◐",
  done: "●",
  unknown: "◌",
};
export function status(a: Agent, now = Date.now()) {
  const word =
    a.ask?.kind === "question"
      ? "Has a question"
      : a.ask?.kind === "permission"
        ? "Needs approval"
        : statusWords[a.status];
  return html`<span class=${`status ${a.status}`}
    ><span aria-hidden="true" class=${`mark mark--${a.status}`}></span
    >${word}${a.status === "working" ? html` · <hub-age .since=${a.turnStartedAt ?? a.since} .now=${now} precise></hub-age>` : nothing}</span
  >`;
}
export function time(time: number) {
  return new Date(time).toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}
