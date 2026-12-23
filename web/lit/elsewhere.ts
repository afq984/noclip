import { html, nothing } from "lit";
import type { Agent } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { time } from "./presentation.ts";

/** The strip above the field: where else the session is, or was, and what that holds up. */
export function elsewhereStrip(
  model: HubStore,
  a: Agent,
  press: (() => void) | undefined,
) {
  const e = a.elsewhere;
  const under = model.catchUps.of(model, a);
  if (!e && !under) return nothing;
  if (!e || e.state === "written")
    return html`<div
      class="elsewhere elsewhere--written"
      data-testid="elsewhere"
      role="status"
    >
      <p>
        This conversation went on in a terminal. The agent has to catch up
        first.
      </p>
      <button
        type="button"
        class="btn"
        data-once
        ?disabled=${!model.online || !press}
        aria-disabled=${!!under}
        @click=${under ? nothing : press}
      >
        ${under === "stopping" ? "Stopping…" : under ? "Starting…" : "Stop and resume"}
      </button>
    </div>`;
  const where = e.terminal
    ? "open in a terminal"
    : `in use by another ${a.harnessName ?? "program"}`;
  const since = e.since === undefined ? "" : ` since ${time(e.since)}`;
  return html`<div class="elsewhere" data-testid="elsewhere" role="status">
    <p>
      Also
      ${where}${since}${e.pid === undefined ? nothing : html`<span class="elsewhere-pid">${` · process ${e.pid}`}</span>`}.
      Messages wait until ${e.terminal ? "it’s closed there" : "it ends"}.
    </p>
  </div>`;
}
