// The opened list of what an agent's ended runs left running, and ending it. It stands over the
// conversation, at one height, so that nothing but a press on it moves what is under a finger.
import { html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { repeat } from "lit/directives/repeat.js";
import type { Agent, LeftCommand } from "../shared/protocol.ts";
import "./age.ts";
import { beforeResume, counted, rowId } from "./left.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** A row's command without the folder of its program, which the pressed row shows: a phone's
 * line has no room for it. */
const short = (command: string) =>
  command
    .replace(
      /^\d+ together: /.test(command)
        ? /(^\d+ together: |, )(?:\.{0,2}|~)\/(?:[^\s,]*\/)?/g
        : /^()(?:\.{0,2}|~)\/(?:\S*\/)?/,
      "$1",
    )
    // An interpreter's name says little: its script's folder goes too.
    .replace(script, "$1");
/** An interpreter, its flags, and the folder of the script after them. */
const script =
  /((?:^|^\d+ together: |, )(?:node|nodejs|bun|deno|python[\d.]*|ruby|perl|sh|bash)(?: -\S+)* )(?=[^\s,-])[^\s,'"]*\/(?=[^\s,/])/g;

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
              ><bdi><code>${short(c.command)}</code></bdi></span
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
    const one = rows.length === 1;
    return this.sheet(
      title,
      html`<div
        class=${`left-sheet tasks ${one ? "left-one" : ""}`}
        data-testid="left-sheet"
      >
        <h2 class="box-sheet-title">${title}</h2>
        <p class="muted">
          The agent started ${one ? "this" : "these"}.
          <span class=${!a.left || listed.length ? "" : "left-unsaid"}
            >Something else may be using ${one ? "it" : "them"} by now.</span
          >
        </p>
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
