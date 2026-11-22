import "./event.ts";
import { html } from "lit";
import type { TranscriptEvent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { repeat } from "lit/directives/repeat.js";
import { groupEvents } from "./grouping.ts";

/** Group consecutive calls/results without changing event identities or their order. */
export function blocks(events: TranscriptEvent[], model: HubStore) {
  return repeat(
    groupEvents(events),
    (chunk) => chunk[0]!.id,
    (chunk) => {
      const calls = chunk.filter((e) => e.kind === "call");
      const render = () =>
        chunk.map((e) => {
          if (e.kind === "result" && calls.some((c) => c.callId === e.callId))
            return null;
          const result =
            e.kind === "call"
              ? (chunk.find(
                  (x) => x.kind === "result" && x.callId === e.callId,
                ) as Extract<TranscriptEvent, { kind: "result" }> | undefined)
              : undefined;
          return html`<hub-event
            .event=${e}
            .result=${result}
            .orphan=${e.kind === "result"}
            .model=${model}
          ></hub-event>`;
        });
      const failures = chunk.filter(
        (e) =>
          e.kind === "result" &&
          (e.status === "error" || e.status === "denied"),
      ).length;
      const kinds = [
        ["exec", "command", "commands"],
        ["edit", "edit", "edits"],
        ["read", "read", "reads"],
        ["search", "search", "searches"],
        ["fetch", "fetch", "fetches"],
        ["delete", "delete", "deletes"],
        ["move", "move", "moves"],
        ["task", "subagent", "subagents"],
        ["other", "other", "others"],
      ] as const;
      const parts = kinds.flatMap(([tool, singular, plural]) => {
        const count = calls.filter((e) =>
          tool === "other"
            ? ["plan", "question", "other"].includes(e.tool)
            : e.tool === tool,
        ).length;
        return count ? [`${count} ${count === 1 ? singular : plural}`] : [];
      });
      const thoughts = chunk.filter((e) => e.kind === "thinking").length;
      if (thoughts)
        parts.push(`${thoughts} ${thoughts === 1 ? "thought" : "thoughts"}`);
      const steps =
        calls.length + chunk.filter((e) => e.kind === "thinking").length;
      return steps >= 3
        ? html`<details class="steps folded-steps">
            <summary
              class="step step--summary"
              data-event-id=${`steps:${chunk[0]!.id}`}
            >
              <span class="chev" aria-hidden="true">›</span
              ><span class="tool">${steps} steps</span
              ><span class="target"
                >${parts.join(", ")}${failures ? ` · ${failures} failed` : ""}</span
              >${failures ? html`<span class="chip chip--danger">✕ ${failures}</span>` : null}
            </summary>
            ${render()}
          </details>`
        : steps || chunk.some((e) => e.kind === "result")
          ? html`<div class="steps">${render()}</div>`
          : render();
    },
  );
}
