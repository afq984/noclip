// The opened list of what an agent's ended runs left running, and ending it. It stands over the
// conversation, at one height, so that nothing but a press on it moves what is under a finger.
import { html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { repeat } from "lit/directives/repeat.js";
import type { Agent, LeftCommand } from "../shared/protocol.ts";
import "./age.ts";
import { beforeResume, counted, rowId, rowWords } from "./left.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

@customElement("hub-left-sheet")
export class HubLeftSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The agent's machine and terminal. */
  @property() accessor m = "";
  @property() accessor term = "";
  private was: Agent | undefined;
  private shown() {
    const a = this.model.agents.find(
      (a) => a.m === this.m && a.term === this.term,
    );
    this.was = a ?? this.was;
    return a?.box && this.model.leftEnds.rows(a).length ? a : undefined;
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    // Another page took its place: it isn't open when this one is back. Not at once, as this
    // runs while the app draws.
    const { was, model } = this;
    if (was) queueMicrotask(() => model.leftEnds.close(was));
  }
  /** "End all" asks at the end of the list, which may be below what shows. */
  private async ask(a: Agent, rows: LeftCommand[]) {
    this.model.leftEnds.ask(a, rows);
    await this.updateComplete;
    this.querySelector(".left-question")?.scrollIntoView({ block: "nearest" });
  }
  protected render() {
    const a = this.shown();
    if (!a) return nothing;
    const model = this.model,
      ends = model.leftEnds;
    const rows = ends.rows(a),
      view = ends.of(a),
      over = a.left?.more ?? 0,
      fresh = ends.unseen(a);
    if (over) view.saidOver = true;
    if (fresh) view.saidNew = true;
    // While the hub can't tell what runs, nothing can be ended.
    const off = !model.online || !a.left;
    const title = `Left running${beforeResume(a, rows)}`;
    const words = rowWords(rows.map((c) => c.command));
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
            @click=${() => ends.show(a, rowId(c))}
          >
            <span class="task-words"
              ><bdi><code>${words.get(c.command)}</code></bdi></span
            >
          </button>
          ${
            state === "ended"
              ? nothing
              : html`<span class="task-time"
                  ><hub-age
                    precise
                    .since=${c.since}
                    .now=${model.now}
                  ></hub-age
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
                      ?disabled=${off}
                      @click=${() => void ends.end(model, a, [c])}
                    >
                      ${state === "stuck" ? "Try again" : "End"}
                    </button>`
          }
        </div>
        ${
          full
            ? html`<div class="left-full">
                <p class="left-full-command">
                  <bdi><code>${c.command}</code></bdi>
                </p>
                <p class="left-folder">
                  ${
                    c.folder
                      ? html`<span>In </span
                          ><span class="left-folder-path"
                            ><bdi dir="ltr"><code>${c.folder}</code></bdi></span
                          >`
                      : nothing
                  }
                </p>
                <p>Process ${c.pid}</p>
              </div>`
            : nothing
        }`;
    };
    const listed = a.left?.commands ?? [];
    // What End all would end: the rows on screen that still run.
    const running = rows.filter((c) => ends.state(a, c) !== "ended");
    const one = rows.length === 1;
    // With all of them ended, that the hub can't tell what runs says nothing more.
    const done = !running.length,
      unsure = model.online && !a.left && !done;
    const started = `The agent started ${one ? "this" : "these"}.`;
    return this.sheet(
      title,
      html`<div
        class=${`left-sheet tasks ${one ? "left-one" : ""}`}
        data-testid="left-sheet"
      >
        <h2 class="box-sheet-title">${title}</h2>
        <div class="left-says muted">
          <p class=${!model.online || unsure ? "left-unsaid" : ""}>
            ${started}
            <span
              class=${done || (a.left && !listed.length) ? "left-unsaid" : ""}
              >Something else may be using ${one ? "it" : "them"} by now.</span
            >
          </p>
          <p class=${unsure ? "" : "left-unsaid"}>
            ${started} Can’t tell right now what’s still running.
          </p>
          <p class=${model.online ? "left-unsaid" : ""}>
            ${started} Needs a live connection.
          </p>
        </div>
        <ul class="left-list">
          ${repeat(rows, rowId, (c) => html`<li>${row(c)}</li>`)}
        </ul>
        ${
          view.asking
            ? html`<div class="left-question">
                <p>
                  End ${counted(view.asking.length)}? What they haven’t saved is
                  lost.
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
                    ?disabled=${off}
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
                  ?disabled=${off}
                  @click=${() => void this.ask(a, running)}
                >
                  ${over || fresh || (!a.left && (view.saidOver || view.saidNew)) ? `End these ${running.length}…` : "End all…"}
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
        }
      </div>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-left-sheet": HubLeftSheet;
  }
}
