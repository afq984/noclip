import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { homeRelative, shownFolder, type Place } from "./agent-start.ts";
import { boxName } from "./boxes.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** What was typed, as the hub takes a folder: no `~/`, no slash at the end. */
export const typedFolder = (value: string) =>
  homeRelative(value.trim().replace(/(?<=.)\/+$/, ""));

/** Another folder (app-start-agent-ux.md section 2), typed: the hub can't list folders yet. */
@customElement("hub-folder-sheet")
export class HubFolderSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The host and boxes that take an agent now. */
  @property({ attribute: false }) accessor targets: string[] = [];
  @property() accessor box = "";
  /** The ticked folder, to correct rather than type again. */
  @property() accessor ticked = "";
  @state() private accessor typed = "";
  protected willUpdate() {
    if (!this.hasUpdated) this.typed = this.ticked && shownFolder(this.ticked);
  }
  protected firstUpdated() {
    this.querySelector("input")?.focus();
  }
  private use(event: Event) {
    event.preventDefault();
    const detail: Place = { box: this.box, folder: typedFolder(this.typed) };
    this.dispatchEvent(new CustomEvent("place", { detail }));
    this.close();
  }
  protected render() {
    const boxes = this.model.boxes.filter((b) => this.targets.includes(b.box));
    const folder = typedFolder(this.typed);
    return this.sheet(
      "Where",
      html`<h2>Where</h2>
        ${
          boxes.length > 1
            ? html`<div class="targets" role="group" aria-label="Host or box">
                ${boxes.map(
                  (b) =>
                    html`<button
                      type="button"
                      class="target"
                      aria-pressed=${b.box === this.box}
                      @click=${() => (this.box = b.box)}
                    >
                      ${icon(b.kind === "host" ? "host" : "box")}${
                        b.kind === "host" ? boxName(b) : b.label
                      }
                    </button>`,
                )}
              </div>`
            : nothing
        }
        <form class="new-box-form" @submit=${(event: Event) => this.use(event)}>
          <label class="label" for="folder">Folder</label>
          <input
            id="folder"
            autocomplete="off"
            autocapitalize="off"
            spellcheck="false"
            placeholder="~/d/project"
            .value=${this.typed}
            @input=${(event: Event) => (this.typed = (event.target as HTMLInputElement).value)}
          />
          <button class="btn box-sheet-act folder-use" type="submit">
            Use
            ${!folder ? "~" : folder.startsWith("/") ? folder : `~/${folder}`}
          </button>
        </form>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-folder-sheet": HubFolderSheet;
  }
}
