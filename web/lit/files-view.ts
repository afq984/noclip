/** The folders and files of the host or of a box, to browse (tasks/file-browser.md,
 * box-files-browse.md): over the whole screen on a phone, beside the conversation at a desk. A
 * file opened from here lies over it. */
import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { keyed } from "lit/directives/keyed.js";
import { SignalWatcher } from "@lit-labs/signals";
import { boxMachine } from "../shared/box-address.ts";
import { boxName } from "./boxes.ts";
import { deskWidth } from "./file-view.ts";
import "./folder-list.ts";
import type { HubFolderList } from "./folder-list.ts";
import { openAgentFile } from "./host-file.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import { keepTab, PaneEscape } from "./side-pane.ts";
import type { FilesPlace } from "./state.ts";

@customElement("hub-files-view")
export class HubFilesView extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor place: FilesPlace | undefined;
  /** A file or a change lies over it. */
  @property({ type: Boolean }) accessor covered = false;
  /** The folder whose rows are shown, if any are. */
  @state() private accessor read: string | undefined;
  /** The box can't be read as it is. */
  @state() private accessor shut = false;
  /** Where each folder was left: how far down, and with how many rows. */
  private left = new Map<string, { top: number; rows: number }>();
  /** How far down to be, once the folder that's gone to is read. */
  private restore: number | undefined;
  /** This update brought another folder, which is being read. */
  private brought = false;
  private opener: Element | null = null;
  private over = "";

  constructor() {
    super();
    new PaneEscape(
      this,
      () => !!this.place && !this.covered,
      () => {
        if (!this.list?.closeField()) this.close();
      },
    );
  }
  protected createRenderRoot() {
    return this;
  }
  private get list() {
    return this.querySelector<HubFolderList>("hub-folder-list");
  }
  private get stage() {
    return this.querySelector<HTMLElement>(".viewer-stage");
  }
  private close() {
    this.dispatchEvent(new Event("close"));
  }
  protected willUpdate(changed: PropertyValues<this>) {
    this.brought = false;
    if (!changed.has("place")) return;
    const before = changed.get("place"),
      place = this.place;
    if (before && place && sameAgent(before, place)) {
      // History has brought another folder: not the list, which has gone there itself.
      if (this.list && this.list.folder !== place.folder) {
        const left = this.left.get(place.folder);
        this.restore = left?.top ?? 0;
        this.brought = true;
        this.list.show(place.folder, left?.rows);
      }
      return;
    }
    this.left.clear();
    this.read = this.restore = undefined;
    this.shut = false;
    if (place && !before) {
      this.opener = document.activeElement;
      this.over = this.model.route;
    }
  }
  /** The host or box whose folders these are. */
  private get box() {
    const id = this.place?.box;
    return this.model.boxes.find((b) =>
      id ? b.box === id : b.kind === "host",
    );
  }
  /** A hub without the list of files would show a folder without any. And a box that's gone has
   * none. */
  private get offered() {
    const { authenticated, boxSupport, ready } = this.model;
    if (!authenticated) return true;
    if (!this.place?.box) return !!boxSupport?.browse;
    return !!boxSupport?.boxFolders && (!ready || !!this.box);
  }
  protected updated(changed: PropertyValues<this>) {
    if (this.place && !this.covered && !this.offered) this.close();
    // What's opened over the folder is where the user is now: a new folder that was asked for
    // doesn't take them away from it.
    if (changed.has("covered") && this.covered) this.list?.closeField();
    // Coming back to a folder reads it again. Another that history brought is being read
    // already, with the rows it had.
    if (changed.get("covered") && !this.covered && !this.brought)
      this.list?.reload();
    if (!changed.has("place")) return;
    const before = changed.get("place");
    if (this.place && !before) {
      // What was being typed in the message field beside it goes on there.
      const at = document.activeElement;
      if (!(deskWidth().matches && at instanceof HTMLTextAreaElement))
        this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
    } else if (!this.place && before && this.over === this.model.route) {
      const at = document.activeElement;
      if (!at || at === document.body || !at.checkVisibility())
        (this.opener as HTMLElement | null)?.focus();
    }
  }
  private arrived(folder: string | undefined, rows: number) {
    // Its rows were away: they come back where they were left.
    if (folder !== undefined && this.read === undefined)
      this.restore ??= this.left.get(folder)?.top;
    this.read = folder;
    if (folder === undefined) return;
    const stage = this.stage;
    if (this.restore !== undefined && stage) stage.scrollTop = this.restore;
    this.restore = undefined;
    this.left.set(folder, { top: stage?.scrollTop ?? 0, rows });
    // A link led elsewhere than it says: the place in history is where one is.
    this.model.foundFolder(folder);
  }
  private scrolled() {
    const left = this.read === undefined ? undefined : this.left.get(this.read);
    if (left) left.top = this.stage!.scrollTop;
  }
  protected render() {
    const place = this.place;
    if (!place || !this.offered) return nothing;
    const { online } = this.model;
    const box = this.box;
    return html`<section
      class="viewer viewer--file viewer--files side-pane"
      role="dialog"
      aria-modal=${deskWidth().matches ? "false" : "true"}
      aria-label="Files"
      .inert=${this.covered}
      @keydown=${(event: KeyboardEvent) => {
        if (!deskWidth().matches) keepTab(event, this);
      }}
    >
      <div class="viewer-head">
        <header class="viewer-bar">
          <button
            type="button"
            class="icon-btn viewer-close"
            aria-label="Close files"
            @click=${this.close}
          >
            ${icon("close")}
          </button>
          <span class="viewer-details"
            ><b>Files</b>${
              box ? html`<small><bdi>${boxName(box)}</bdi></small>` : nothing
            }</span
          >
          ${
            // There's no making a folder in a box.
            this.read === undefined || place.box
              ? nothing
              : html`<button
                  type="button"
                  class="icon-btn"
                  aria-label="New folder"
                  title="New folder"
                  ?disabled=${!online}
                  @click=${() => this.list?.newFolder()}
                >
                  ${icon("folder-plus")}
                </button>`
          }
          <button
            type="button"
            class="icon-btn"
            aria-label="Read the folder again"
            title="Read the folder again"
            ?disabled=${!online || this.shut}
            @click=${() => this.list?.reload()}
          >
            ${icon("refresh")}
          </button>
        </header>
      </div>
      <div class="viewer-stage" @scroll=${this.scrolled}>
        ${
          box
            ? keyed(
                `${place.m}\n${place.term}\n${box.box}`,
                html`<hub-folder-list
                  browse
                  .model=${this.model}
                  .box=${box.box}
                  .start=${place.folder}
                  @went=${(event: CustomEvent<string>) => {
                    this.restore = 0;
                    this.model.openFiles(
                      { ...place, folder: event.detail },
                      true,
                    );
                  }}
                  @at=${(
                    event: CustomEvent<{
                      folder?: string;
                      rows: number;
                      shut: boolean;
                    }>,
                  ) => {
                    this.shut = event.detail.shut;
                    this.arrived(event.detail.folder, event.detail.rows);
                  }}
                  @file=${(
                    event: CustomEvent<{ path: string; trigger: HTMLElement }>,
                  ) =>
                    openAgentFile(
                      this,
                      boxMachine(box.box),
                      { path: event.detail.path },
                      event.detail.trigger,
                    )}
                ></hub-folder-list>`,
              )
            : nothing
        }
      </div>
    </section>`;
  }
}
const sameAgent = (a: FilesPlace, b: FilesPlace) =>
  a.m === b.m && a.term === b.term && a.box === b.box;
declare global {
  interface HTMLElementTagNameMap {
    "hub-files-view": HubFilesView;
  }
}
