import { html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { boxLimits, encodedBytes } from "../shared/box-budget.ts";
import { boxWarnings } from "../shared/box-status.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** A name and harnesses, then Create box (app-boxes-buttons-ux.md §2). */
@customElement("hub-new-box")
export class HubNewBox extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  private appeared: number | undefined;
  protected updated() {
    // The box is in the list: nothing more to wait for here.
    this.appeared ??= this.model.boxCreate.appeared;
    if (this.model.boxCreate.appeared !== this.appeared) this.close();
  }
  protected render() {
    const m = this.model;
    const off = m.boxSupport?.off;
    const title = html`<h2>New box</h2>`;
    if (off)
      return this.sheet(
        "New box",
        html`${title}
          <p>Boxes are off: ${off}</p>`,
      );
    const create = m.boxCreate;
    // Its choices are fixed from the press until the hub answers: they go with its key.
    const waiting = !!create.waiting;
    const fixed = waiting || create.saving;
    const listed = create.offered(m);
    const picked = create.picked(m);
    // A retry can name harnesses the hub no longer offers for a new box.
    const logins = picked.map(
      (kind) =>
        m.boxSupport?.harnesses.find((h) => h.kind === kind)?.name ?? kind,
    );
    const label = create.label;
    const long = encodedBytes(label.trim()) - 2 > boxLimits.label;
    return this.sheet(
      "New box",
      html`${title}
        <form
          class="new-box-form"
          @submit=${(event: Event) => {
            event.preventDefault();
            if (!long) void create.press(m);
          }}
        >
          <label class="label" for="box-name">Name</label>
          <input
            id="box-name"
            autocomplete="off"
            .value=${live(label)}
            ?disabled=${fixed}
            @input=${(event: Event) => create.type((event.target as HTMLInputElement).value)}
          />
          ${long ? html`<p>That name is too long.</p>` : nothing}
          ${
            // With only one there's nothing to choose.
            listed.length < 2
              ? nothing
              : html`<fieldset class="box-harnesses" ?disabled=${fixed}>
                  <legend class="sr-only">Harnesses</legend>
                  ${listed.map(
                    (h) =>
                      html`<label class="setting-row"
                        ><input
                          type="checkbox"
                          .checked=${live(picked.includes(h.kind))}
                          @change=${(event: Event) => create.pick(m, h.kind, (event.target as HTMLInputElement).checked)}
                        /><span>${h.name}</span></label
                      >`,
                  )}
                </fieldset>`
          }
          ${m.boxes.some((b) => !b.kind) ? nothing : html`<p class="muted">A box is a separate place on the hub's computer where agents work.</p>`}
          ${!listed.length ? html`<p>The hub can't start any agents in a box.</p>` : nothing}
          ${
            logins.length
              ? html`<p>
                  ${boxWarnings.create(
                    logins,
                    m.boxes.some((b) => !b.kind),
                  )}
                </p>`
              : nothing
          }
          ${m.boxSupport?.delete ? nothing : html`<p>A box can't be deleted yet.</p>`}
          ${create.failure ? html`<p role="alert">${create.failure}</p>` : nothing}
          ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
          <button
            class="btn box-sheet-act"
            type="submit"
            data-once
            ?disabled=${!m.online || waiting || long || !label.trim() || !picked.length}
          >
            ${waiting && m.online ? html`<span class="spinner"></span>Creating…` : "Create box"}
          </button>
        </form>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-new-box": HubNewBox;
  }
}
