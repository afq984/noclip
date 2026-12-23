import { html, nothing } from "lit";
import { icon } from "./icons.ts";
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
  if (e?.state === "both") return bothStrip(model, a);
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
      ${
        e.both
          ? // What's said there won't reach it: said before it's lost.
            `The agent was working meanwhile, so it won’t learn what’s written there. Close it, and open it again ${
              // A turn that's open, a question included, isn't finished.
              a.status === "working" || a.status === "blocked"
                ? "when the agent has finished"
                : "to go on there"
            }.`
          : `Messages wait until ${e.terminal ? "it’s closed there" : "it ends"}.`
      }
    </p>
  </div>`;
}

/** Both went on and the program is gone. Stays until × or until the words are sent. */
function bothStrip(model: HubStore, a: Agent) {
  const words = model.terminalWords;
  const none = words.none(a);
  const getting = words.getting(a);
  return html`<div
    class="elsewhere elsewhere--written"
    data-testid="elsewhere"
    role="status"
  >
    <p>
      The agent and the terminal both went on. The agent doesn’t know what was
      said in the terminal.${none ? " Tell it again if it matters." : nothing}
    </p>
    <div class="elsewhere-actions">
      ${
        none
          ? nothing
          : html`<button
              type="button"
              class="btn"
              data-once
              ?disabled=${!model.online}
              aria-disabled=${getting}
              @click=${getting ? nothing : () => void words.put(model, a)}
            >
              Put it in the field
            </button>`
      }
      <button
        type="button"
        class="icon-btn"
        aria-label="Dismiss"
        data-once
        ?disabled=${!model.online}
        @click=${() => void words.dismiss(model, a)}
      >
        ${icon("close")}
      </button>
    </div>
  </div>`;
}

/** What a sheet that stops the agent says while a terminal is open and both went on: stopped now,
 * the terminal's side ends last, and a Resume goes on with that one. */
export function closeFirst({ elsewhere: e }: Agent) {
  if (e?.state !== "open" || !e.both) return;
  const when = e.since === undefined ? "meanwhile" : `since ${time(e.since)}`;
  return `Close the terminal first, or the agent can forget what it did ${when}.`;
}
