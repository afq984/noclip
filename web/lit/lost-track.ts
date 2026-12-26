import { html, nothing } from "lit";
import type { Agent } from "../shared/protocol.ts";

/** Above the field, in the place of "Outcome unknown", while an agent that noclip has lost track
 * of runs. `stop` opens the sheet that ⋯ opens, and isn't there where the agent can't be
 * stopped. */
export const lostTrackCard = (a: Agent, stop: (() => void) | undefined) =>
  html`<div class="outcome-card lost-track" data-testid="lost-track">
    <p>
      ${
        a.driver?.state !== "live"
          ? html`<b>noclip lost track of this agent</b> before it was ready. It
              may still be running, and it gets no messages. Stop it, then try
              again.`
          : a.driver.reason === "session_moved"
            ? html`<b>noclip lost track of this agent.</b> It switched to
                another conversation, which noclip doesn’t show, and may still
                be working there. It gets no more messages. Stop the agent, then
                Resume returns to this one.`
            : html`<b>noclip lost track of this agent.</b> It may still be
                working. What it does now may not show here, and it gets no more
                messages. The conversation is kept: stop the agent, then resume
                it.`
      }
    </p>
    ${
      stop
        ? html`<button type="button" class="btn btn-primary" @click=${stop}>
            Stop agent…
          </button>`
        : nothing
    }
  </div>`;
