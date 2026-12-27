// The line under a conversation for what its ended runs left running; left.ts holds the state.
import { html, nothing } from "lit";
import { repeat } from "lit/directives/repeat.js";
import type { LeftCommand } from "../shared/protocol.ts";
import "./age.ts";
import { beforeResume, counted, leftCount, rowId } from "./left.ts";
import type { HubStore } from "./model.ts";

/** The line at the end of the conversation, and opened, a row for each command. */
export function leftLine(model: HubStore) {
  const a = model.agent;
  if (!a?.box) return nothing;
  const ends = model.leftEnds;
  const rows = ends.rows(a);
  if (!rows.length) return nothing;
  const view = ends.of(a),
    before = beforeResume(a, rows),
    more = a.left?.more ?? 0;
  const row = (c: LeftCommand, lead: string) => {
    const state = ends.state(a, c),
      full = view.full === rowId(c);
    return html`<div
        class=${`task-row ${state === "ended" ? "task-row--ended" : ""}`}
      >
        <button
          type="button"
          class="left-command"
          aria-expanded=${full}
          @click=${() => ends.show(a, rowId(c))}
        >
          <span class="task-words"
            >${lead}<bdi><code>${c.command}</code></bdi></span
          >
        </button>
        <span class="task-time"
          ><hub-age precise .since=${c.since} .now=${model.now}></hub-age
        ></span>
        ${
          state === "ended"
            ? html`<span class="task-time">Ended</span>`
            : state === "ending"
              ? html`<span class="task-time">Ending…</span>`
              : html`${state === "stuck" ? html`<span class="task-time">It didn’t end.</span>` : nothing}<button
                    type="button"
                    class="btn left-end"
                    data-once
                    ?disabled=${!model.online}
                    @click=${() => void ends.end(model, a, [c])}
                  >
                    ${state === "stuck" ? "Try again" : "End"}
                  </button>`
        }
      </div>
      ${
        full
          ? html`<p class="left-full">
              <bdi><code>${c.command}</code></bdi
              ><br />Process ${c.pid}
            </p>`
          : nothing
      }`;
  };
  if (rows.length === 1 && !more)
    return html`<div class="tasks" data-testid="left-running">
      ${row(rows[0]!, `Left running${before} · `)}
    </div>`;
  const listed = a.left?.commands ?? [];
  return html`<div class="tasks" data-testid="left-running">
    <button
      type="button"
      class="task-row tasks-toggle"
      aria-expanded=${view.open}
      @click=${() => ends.toggle(a)}
    >
      <span
        >${listed.length ? `${counted(leftCount(a))} left running${before}` : "Left running"}</span
      ><span class="chev" aria-hidden="true"></span>
    </button>
    ${
      view.open
        ? html`<p class="muted">
              The agent started these. Something else may be using them by now.
            </p>
            <ul>
              ${repeat(rows, rowId, (c) => html`<li>${row(c, "")}</li>`)}
            </ul>
            ${more ? html`<p class="muted">and ${more} more</p>` : nothing}
            ${
              view.asking
                ? html`<p>
                      End ${counted(view.asking.length)}? What they haven’t
                      saved is lost.
                    </p>
                    <div class="task-row">
                      <button
                        type="button"
                        class="btn left-end"
                        @click=${() => ends.ask(a, undefined)}
                      >
                        Cancel</button
                      ><button
                        type="button"
                        class="btn left-end"
                        data-once
                        ?disabled=${!model.online}
                        @click=${() => void ends.end(model, a, view.asking!)}
                      >
                        End all
                      </button>
                    </div>`
                : listed.length > 1
                  ? html`<button
                      type="button"
                      class="btn left-end"
                      ?disabled=${!model.online}
                      @click=${() => ends.ask(a, listed)}
                    >
                      ${more ? `End these ${listed.length}…` : "End all…"}
                    </button>`
                  : nothing
            }`
        : nothing
    }
  </div>`;
}
