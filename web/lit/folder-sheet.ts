import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { keyed } from "lit/directives/keyed.js";
import { boxLimits, encodedBytes } from "../shared/box-budget.ts";
import { attachmentName } from "../shared/chat.ts";
import type { Box } from "../shared/protocol.ts";
import {
  homeRelative,
  mountedPlaces,
  mountedFrom,
  shownFolder,
  usedPlaces,
  type Place,
} from "./agent-start.ts";
import { boxName } from "./boxes.ts";
import { crumbs } from "./folder-list.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** What was typed, as the hub takes a folder: no `~/`, no slash at the end. Spaces at the end
 * stay: they can be part of a name. */
export const typedFolder = (value: string) =>
  homeRelative(value.trimStart().replace(/(?<=.)\/+$/, ""));

/** The folder that holds `folder`, as a start takes it, for a list to open on. */
export function holding(folder: string) {
  const path = crumbs(shownFolder(folder));
  return (path[path.length - 2] ?? path[0]!).folder;
}

/** Whether a start would refuse the folder for its length. Of a mounted folder's path the hub
 * doesn't count the "/host" in front. */
const tooLongFolder = (folder: string) =>
  encodedBytes(homeRelative(folder).replace(/^\/host(?=\/)/, "")) - 2 >
  boxLimits.folder;

/** Another folder (tasks/file-browser.md, box-files-browse.md). Where the hub lists folders,
 * the host's or a box's, they're gone through, and on the host one can be made; elsewhere the
 * path is typed. */
@customElement("hub-folder-sheet")
export class HubFolderSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The host and boxes that take an agent now. */
  @property({ attribute: false }) accessor targets: string[] = [];
  @property() accessor box = "";
  /** The ticked folder: typed, it's there to correct, and a list opens where it lies. */
  @property() accessor ticked = "";
  /** The places that New agent lists. */
  @property({ attribute: false }) accessor places: Place[] = [];
  @state() private accessor typed = "";
  /** The user has gone somewhere in the list: from then on the folder is all there is. */
  @state() private accessor past = false;
  /** Boxes that turned out not to list their folders. */
  @state() private accessor typedOnly: ReadonlySet<string> = new Set();
  @state() private accessor at: {
    folder?: string;
    asked: string;
    boxHome: boolean;
    shut?: boolean;
    stale?: boolean;
  } = {
    asked: "~",
    boxHome: false,
  };
  /** The box that `ticked` is of. */
  private tickedBox = "";
  protected willUpdate() {
    if (this.hasUpdated) return;
    this.typed = this.ticked && shownFolder(this.ticked);
    this.tickedBox = this.box;
  }
  protected firstUpdated() {
    // Where folders are listed nothing is focused that would bring up a keyboard.
    if (this.lists) super.firstUpdated();
    else this.querySelector("input")?.focus();
  }
  private get offered() {
    const offers = this.model.boxSupport;
    return !!(offers?.folders || offers?.boxFolders);
  }
  private get current() {
    return this.model.boxes.find((b) => b.box === this.box);
  }
  private get lists() {
    const offers = this.model.boxSupport;
    return this.current?.kind === "host"
      ? !!offers?.folders
      : !!offers?.boxFolders && !this.typedOnly.has(this.box);
  }
  /** Whether the choice of host and boxes shows which of them this is. */
  private chosen(boxes: Box[]) {
    return boxes.length > 1 && boxes.some((b) => b.box === this.box);
  }
  /** Names the host or box, where the choice doesn't. */
  private placeLine() {
    const box = this.current;
    return box
      ? html`<p class="folder-place"><bdi>${boxName(box)}</bdi></p>`
      : nothing;
  }
  /** Escape closes a field of the list first. */
  protected escape() {
    if (!this.querySelector("hub-folder-list")?.closeField()) this.close();
  }
  private choose(folder: string) {
    const detail: Place = { box: this.box, folder };
    this.dispatchEvent(new CustomEvent("place", { detail }));
    this.close();
  }
  private targetRow(boxes: Box[]) {
    return boxes.length > 1
      ? html`<div class="targets" role="group" aria-label="Host or box">
          ${boxes.map(
            (b) =>
              html`<button
                type="button"
                class="target"
                aria-pressed=${b.box === this.box}
                @click=${() => {
                  if (b.box === this.box) return;
                  this.box = b.box;
                  this.past = false;
                  this.at = { asked: "~", boxHome: false };
                }}
              >
                ${icon(b.kind === "host" ? "host" : "box")}${
                  b.kind === "host" ? boxName(b) : b.label
                }
              </button>`,
          )}
        </div>`
      : nothing;
  }
  private typedForm(boxes: Box[]) {
    const folder = typedFolder(this.typed);
    return html`${
        this.model.boxSupport?.boxFolders && !this.chosen(boxes)
          ? this.placeLine()
          : nothing
      }
      ${this.targetRow(boxes)} ${this.mounts()}
      <form
        class="new-box-form"
        @submit=${(event: Event) => {
          event.preventDefault();
          this.choose(folder);
        }}
      >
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
          <span>Use <bdi>${attachmentName(shownFolder(folder))}</bdi></span>
        </button>
      </form>`;
  }
  private folderRow(folder: string, shown: string) {
    return html`<li>
      <button
        type="button"
        class="folder-row"
        ?disabled=${this.lists && this.at.shut}
        @click=${() => this.choose(folder)}
      >
        ${icon("folder")}<span class="folder-name"
          ><bdi
            >${attachmentName(shown === "~" ? "Home" : (shown.split("/").filter(Boolean).at(-1) ?? "Home"))}</bdi
          ></span
        ><span class="folder-to"><bdi>${attachmentName(shown)}</bdi></span>
      </button>
    </li>`;
  }
  /** A box's mounted folders, above its own, or above the field where a path would have to be
   * known. */
  private mounts() {
    const box = this.current;
    const places = box ? mountedPlaces(box) : [];
    if (!places.length) return nothing;
    return html`<h3 class="folder-h" id="mounted">Bind-mounted folders</h3>
      <ul class="folder-rows folder-used" aria-labelledby="mounted">
        ${places.map(({ folder }) => this.folderRow(folder, mountedFrom(box, folder)!))}
      </ul>`;
  }
  /** At most five other folders an agent ran in there, last first: not those that New agent
   * lists, nor the mounted ones. */
  private usedBefore() {
    const box = this.current;
    const seen = new Set(
      [...this.places, ...(box ? mountedPlaces(box) : [])]
        .filter((p) => p.box === this.box)
        .map((p) => p.folder),
    );
    const used: string[] = [];
    for (const place of usedPlaces(this.model))
      if (
        place.box === this.box &&
        !seen.has(place.folder) &&
        used.length < 5
      ) {
        seen.add(place.folder);
        used.push(place.folder);
      }
    if (!used.length) return nothing;
    return html`<h3 class="folder-h" id="used-before">Used before</h3>
      <ul class="folder-rows folder-used" aria-labelledby="used-before">
        ${used.map((folder) => this.folderRow(folder, shownFolder(folder)))}
      </ul>`;
  }
  /** Whether the choice of host and boxes stands above the list: until the user has gone
   * anywhere, and again for "Choose that box above". */
  private get row() {
    return !this.past || this.at.boxHome;
  }
  private browse(boxes: Box[]) {
    const { folder, asked } = this.at;
    const long = folder !== undefined && tooLongFolder(folder);
    const start =
      this.ticked && this.tickedBox === this.box ? holding(this.ticked) : "~";
    return html`<div class="folder-scroll">
        ${this.row ? this.targetRow(boxes) : nothing}
        ${this.past ? nothing : this.mounts()}
        ${this.past ? nothing : this.usedBefore()}
        ${keyed(
          this.box,
          html`<hub-folder-list
            .model=${this.model}
            .box=${this.box}
            .start=${start}
            .choosable=${this.targets}
            @moved=${() => (this.past = true)}
            @at=${(event: CustomEvent) => {
              this.at = event.detail;
              // A box from before noclip could list them: its path is typed.
              if (event.detail.older)
                this.typedOnly = new Set(this.typedOnly).add(this.box);
            }}
          ></hub-folder-list>`,
        )}
      </div>
      <div class="folder-foot">
        ${long ? html`<p class="folder-wrong" role="alert">This path is too long to start an agent in.</p>` : nothing}
        <button
          type="button"
          class="btn box-sheet-act folder-use"
          ?disabled=${
            folder === undefined || long || this.at.stale || !this.model.online
          }
          @click=${() => this.choose(homeRelative(folder!))}
        >
          Use
          <span class="folder-use-path"
            ><bdi dir="ltr">${attachmentName(folder ?? asked)}</bdi></span
          >
        </button>
      </div>`;
  }
  protected render() {
    const boxes = this.model.boxes.filter((b) => this.targets.includes(b.box));
    const title = this.offered ? "Another folder" : "Where";
    return this.sheet(
      title,
      html`<h2>${title}</h2>
        ${
          this.lists
            ? html`${this.row && this.chosen(boxes) ? nothing : this.placeLine()}
                <div class="folder-sheet">${this.browse(boxes)}</div>`
            : this.typedForm(boxes)
        }`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-folder-sheet": HubFolderSheet;
  }
}
