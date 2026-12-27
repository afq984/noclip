// The line under a conversation for what its ended runs left running; left.ts holds the state.
import { html, nothing } from "lit";
import { repeat } from "lit/directives/repeat.js";
import type { LeftCommand } from "../shared/protocol.ts";
import "./age.ts";
import { beforeResume, counted, leftCount, rowId } from "./left.ts";
import type { HubStore } from "./model.ts";

/** A row's command without the folder of its program, which the pressed row shows: a phone's
 * line has no room for it. */
const short = (command: string) =>
  command.replace(
    /^\d+ together: /.test(command)
      ? /(^\d+ together: |, )(?:\.{0,2}|~)\/(?:[^\s,]*\/)?/g
      : /^()(?:\.{0,2}|~)\/(?:\S*\/)?/,
    "$1",
  );

/** The line at the end of the conversation, and opened, a row for each command. */
export function leftLine(model: HubStore) {
  const a = model.agent;
  if (!a?.box) return nothing;
  const ends = model.leftEnds;
  const rows = ends.rows(a);
  if (!rows.length) return nothing;
  const view = ends.of(a),
    before = beforeResume(a, rows),
    over = a.left?.more ?? 0,
    fresh = view.open ? ends.unseen(a) : 0;
  if (view.open && over) view.saidOver = true;
  if (view.open && fresh) view.saidNew = true;
  const row = (c: LeftCommand) => {
    const state = ends.state(a, c),
      full = view.full === rowId(c);
    return html`<div
        class=${`task-row ${state === "ended" ? "task-row--ended" : ""}`}
      >
        <button
          type="button"
          class="left-command"
          aria-expanded=${full}
          @click=${(e: Event) => {
            letGo(e);
            ends.show(a, rowId(c));
          }}
        >
          <span class="task-words"
            ><bdi><code>${short(c.command)}</code></bdi></span
          >
        </button>
        ${
          state === "ended"
            ? nothing
            : html`<span class="task-time"
                ><hub-age precise .since=${c.since} .now=${model.now}></hub-age
              ></span>`
        }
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
  const listed = a.left?.commands ?? [];
  // What End all would end: the rows on screen that still run.
  const running = rows.filter((c) => ends.state(a, c) !== "ended");
  // End is only in an opened list, so that the line, which comes and goes and counts, has
  // nothing under it that a press could end. The open list takes the same room whatever comes
  // and goes, and the transcript holds it in place (`data-hold`): what is under a finger stays
  // what it was.
  const one = rows.length === 1;
  return html`<div
    class="tasks"
    data-testid="left-running"
    ?data-hold=${view.open}
  >
    <button
      type="button"
      class="task-row tasks-toggle"
      aria-expanded=${view.open}
      @click=${() => ends.toggle(a)}
    >
      <span
        >${listed.length ? `${counted(leftCount(a))} left running${before}` : `${counted(rows.length)} ended`}</span
      ><span class="chev" aria-hidden="true"></span>
    </button>
    ${
      view.open
        ? html`<p class="muted">
              The agent started ${one ? "this" : "these"}.
              <span class=${listed.length ? "" : "left-unsaid"}
                >Something else may be using ${one ? "it" : "them"} by
                now.</span
              >
            </p>
            <ul class="left-list">
              ${repeat(rows, rowId, (c) => html`<li>${row(c)}</li>`)}
            </ul>
            ${
              view.asking
                ? html`<div class="left-question">
                    <p>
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
                        End these ${view.asking.length}
                      </button>
                    </div>
                  </div>`
                : rows.length > 1
                  ? html`<button
                      type="button"
                      class=${`btn left-end ${running.length > 1 ? "" : "left-unsaid"}`}
                      ?disabled=${!model.online}
                      @click=${(e: Event) => {
                        e.currentTarget!.dispatchEvent(
                          new Event("left-asked", { bubbles: true }),
                        );
                        ends.ask(a, running);
                      }}
                    >
                      ${over || fresh ? `End these ${running.length}…` : "End all…"}
                    </button>`
                  : nothing
            }
            ${
              view.saidOver
                ? html`<p class=${`muted ${over ? "" : "left-unsaid"}`}>
                    and ${over} more
                  </p>`
                : nothing
            }
            ${
              view.saidNew
                ? html`<p class=${`muted ${fresh ? "" : "left-unsaid"}`}>
                    and ${fresh} more. Close and reopen this list to see
                    ${fresh > 1 ? "them" : "it"}.
                  </p>`
                : nothing
            }`
        : nothing
    }
  </div>`;
}

/** What the press opens below is to be seen: the transcript stops holding the list's place, */
const letGo = (e: Event) =>
  e.currentTarget!.dispatchEvent(new Event("let-go", { bubbles: true }));
