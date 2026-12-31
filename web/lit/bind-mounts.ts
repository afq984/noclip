/** A box's bind-mounted folders (tasks/box-folders-app.md): the warning, the rows and the picker
 * that adds one. The sheets that show them hold the requests. */
import { html, LitElement, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { keyed } from "lit/directives/keyed.js";
import { live } from "lit/directives/live.js";
import { SignalWatcher } from "@lit-labs/signals";
import { boxLimits, encodedBytes } from "../shared/box-budget.ts";
import { attachmentName } from "../shared/files.ts";
import type { BindMount, Box, HubMessage } from "../shared/protocol.ts";
import { homeRelative, shownFolder, usedPlaces } from "./agent-start.ts";
import { crumbs, folderTrouble } from "./folder-list.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";

/** Whether the box's folders can be seen and chosen: the hub offers it, and this box can have
 * them. */
export const mountable = (model: HubStore, box: Box) =>
  !!model.boxSupport?.bindMounts &&
  !!box.bindMounts &&
  box.phase !== "creating" &&
  box.phase !== "deleting";

/** What New agent says of them, after the box's own line. */
export function mountLine(model: HubStore, box: Box) {
  if (!mountable(model, box)) return "";
  const mounts = box.bindMounts!.filter((m) => m.state !== "out");
  // The list then holds what was chosen, not what the running box has.
  if (mounts.some(restarts)) return "Bind-mounted folders: restart required.";
  const [first] = mounts;
  if (!first) return "";
  const writable = mounts.filter((m) => m.write).length;
  const access = !writable
    ? "read-only"
    : writable === mounts.length
      ? "read-write"
      : `${writable} read-write`;
  return mounts.length === 1
    ? `Bind-mounted folders: ${attachmentName(first.path)}, ${access}.`
    : `${mounts.length} bind-mounted folders, ${access}.`;
}

/** For now neither of two bind-mounted folders may lie in the other. */
export const nestedWords = (folder: string, other: string) =>
  `Can't mount ${attachmentName(folder)}: it and ${attachmentName(other)} can't both be bind-mounted.`;

/** Whether one of the two lies in the other. Both have the home as `~`. */
export const nested = (a: string, b: string) => {
  const within = (x: string, y: string) =>
    x.startsWith(y === "/" ? y : `${y}/`);
  return a !== b && (within(a, b) || within(b, a));
};

/** The words for a refused folder. Those it shares with the folder picker are the picker's. */
export function mountTrouble(
  model: HubStore,
  reply: HubMessage | undefined,
  doing = "add",
) {
  const failed = `Couldn't ${doing} this folder.`;
  if (!reply) return `${failed} No answer from the hub.`;
  const detail = reply.t === "err" ? reply.detail : undefined;
  const why = detail?.reason === "folder" ? detail.why : undefined;
  switch (why) {
    case "missing":
    case "not_folder":
    case "no_access":
    case "noclip_home":
    case "box_home":
    case "busy":
    case "slow":
      return folderTrouble(model, reply, "", false, []).words;
    case "too_long":
      return "This path is too long.";
    case "nested":
      if (detail?.what) return nestedWords(detail.folder ?? "", detail.what);
      break;
    case "too_many":
      return "A box can have 32 bind-mounted folders at most.";
    case "holds": {
      const held = new Map([
        ["noclip", "noclip's own files are in it"],
        ["box", "another box's files are in it"],
        ["system", "this computer's running programs are in it"],
        ["keys", "the program that holds your keys listens there"],
      ]).get(detail?.what ?? "");
      const folder = attachmentName(detail!.folder ?? "");
      if (held) return `Can't mount ${folder}: ${held}.`;
    }
  }
  return `${failed} The hub's log says why.`;
}

const outWords = {
  gone: "no such folder now",
  link: "it leads somewhere else now. Remove it and add it again.",
  no_access: "no access",
  protected: "it holds files that a box can't have",
  failed: "the hub's log says why",
};

/** What a row says of the login keys that are in it. */
function keyWords({ path, keys }: BindMount) {
  if (!keys?.length) return "";
  const talks = keys.some((k) => /(^|\/)\.(claude|gemini)$/.test(k));
  // Named where they're further inside than the row says itself.
  const inside = keys.filter((k) => k.startsWith(`${path}/`));
  return `Has login keys${talks ? " and conversations" : ""}${
    inside.length ? `: ${inside.join(", ")}` : ""
  }`;
}

/** Whether a restart of the box would change what it has of the row. */
export const restarts = (m: BindMount) =>
  m.state === "next" || m.state === "removed" || m.state === "unknown";

function stateWords(m: BindMount) {
  switch (m.state) {
    case "next":
      return `${m.write ? "Read-write" : "Read-only"} from the next start`;
    case "removed":
      return "Mounted until the box stops";
    case "unknown":
      return "noclip can't tell whether it's mounted";
    case "out": {
      const why = m.why && outWords[m.why] ? m.why : "failed";
      // A link that leads elsewhere now stays refused until it's added again.
      return `Can't be mounted: ${outWords[why]}${why === "link" ? "" : ". The next start tries again."}`;
    }
    default:
      return "";
  }
}

/** New box's short words for its list; the picker has said the whole of each folder. */
const readsAll =
  "Agents in this box can read everything in these folders, keys too";
const briefly = (write: boolean) =>
  write
    ? `${readsAll}, and change or delete files in the read-write ones, also scripts that you run on Host later.`
    : `${readsAll}.`;
/** What the picker says of the folder that's about to be added. */
const oneReads =
  "Agents in this box can read everything in this folder, keys and hidden files too, and talk to programs on Host through sockets and pipes in it.";
const oneStays = "They can't change files there.";
const oneWrites =
  "They can change and delete files, also programs, scripts and git hooks that you run on Host later.";
const onHost =
  "Agents in this box can read everything in these folders, keys and hidden files too, and talk to programs on Host through sockets and pipes in them.";
const canWrite =
  "In read-write ones they can change and delete files, also programs, scripts and git hooks that you run on Host later.";

/** The warning, the rows and "Add folder…"; `brief`, a short warning below the rows. Says `mount-write` with a path and the choice,
 * `mount-remove` with a path, `mount-keep` with a row and `mount-add`. */
@customElement("hub-mount-list")
export class HubMountList extends LitElement {
  @property({ attribute: false }) accessor mounts: BindMount[] = [];
  /** What went wrong with a row. */
  @property({ attribute: false }) accessor words = new Map<string, string>();
  /** The paths that are being asked about. */
  @property({ attribute: false }) accessor asked = new Set<string>();
  /** A choice is being asked for: the box may have other access than the rows say. */
  @property({ type: Boolean }) accessor unsure = false;
  @property({ type: Boolean }) accessor disabled = false;
  @property({ type: Boolean }) accessor brief = false;
  protected createRenderRoot() {
    return this;
  }
  private row(m: BindMount) {
    const off = this.disabled || this.asked.has(m.path);
    const path = attachmentName(m.path);
    const removed = m.state === "removed";
    const keys = keyWords(m);
    const state = stateWords(m);
    const wrong = this.words.get(m.path);
    return html`<li class="mount ${removed ? "mount--removed" : ""}">
      <span class="mount-path" title=${path}><bdi dir="ltr">${path}</bdi></span>
      ${
        removed
          ? html`<button
              type="button"
              class="btn btn-quiet mount-keep"
              aria-label=${`Keep ${path}`}
              ?disabled=${off}
              @click=${() =>
                this.dispatchEvent(
                  new CustomEvent("mount-keep", { detail: m }),
                )}
            >
              Keep
            </button>`
          : html`<select
                class="mount-write"
                aria-label=${`Access to ${path}`}
                ?disabled=${off}
                @change=${(event: Event) =>
                  this.dispatchEvent(
                    new CustomEvent("mount-write", {
                      detail: {
                        path: m.path,
                        write:
                          (event.target as HTMLSelectElement).value === "rw",
                      },
                    }),
                  )}
              >
                <option value="ro" .selected=${live(!m.write)}>
                  Read-only
                </option>
                <option value="rw" .selected=${live(!!m.write)}>
                  Read-write
                </option>
              </select>
              <button
                type="button"
                class="icon-btn mount-remove"
                aria-label=${`Remove ${path}`}
                ?disabled=${off}
                @click=${() =>
                  this.dispatchEvent(
                    new CustomEvent("mount-remove", { detail: m.path }),
                  )}
              >
                ${icon("close")}
              </button>`
      }
      ${keys ? html`<span class="mount-note mount-keys">${attachmentName(keys)}</span>` : nothing}
      ${state ? html`<span class="mount-note">${state}</span>` : nothing}
      ${wrong ? html`<span class="mount-note mount-wrong" role="alert">${wrong}</span>` : nothing}
    </li>`;
  }
  protected render() {
    const { mounts } = this;
    return html`${
        mounts.length && !this.brief
          ? html`<p class="mount-warning">
              ${onHost}
              ${
                mounts.some((m) => m.write)
                  ? canWrite
                  : // A box that waits for a restart may still have a folder read-write.
                    this.unsure || mounts.some(restarts)
                    ? nothing
                    : "They can't change files there."
              }
            </p>`
          : nothing
      }
      ${
        mounts.length
          ? html`<ul class="mounts">
              ${mounts.map((m) => this.row(m))}
            </ul>`
          : nothing
      }
      ${
        mounts.length && this.brief
          ? html`<p class="mount-warning">
              ${briefly(mounts.some((m) => m.write))}
            </p>`
          : nothing
      }
      <button
        type="button"
        class="btn btn-quiet mount-add"
        ?disabled=${this.disabled}
        @click=${() => this.dispatchEvent(new CustomEvent("mount-add"))}
      >
        ${icon("plus")}Add folder…
      </button>`;
  }
}

/** The host's folder picker, as New agent's, for one folder to mount. Says `pick` with the folder
 * and whether it's read-write. */
@customElement("hub-mount-picker")
export class HubMountPicker extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The folders that are mounted already, as they're shown. */
  @property({ attribute: false }) accessor have: string[] = [];
  /** The last one added, which the picker opens beside. */
  @property() accessor last = "";
  /** Why the folder wasn't taken. */
  @property() accessor wrong = "";
  @property({ type: Boolean }) accessor busy = false;
  /** Read-only each time it opens. */
  @state() private accessor write = false;
  @state() private accessor at: {
    use?: string;
    asked: string;
  } = {
    asked: "~",
  };
  @state() private accessor past = false;
  /** The folder that the last "Add" was for. */
  private tried: string | undefined;
  protected createRenderRoot() {
    return this;
  }
  /** It takes the place of what was in its sheet, which may have been scrolled down. */
  protected firstUpdated() {
    const sheet = this.closest(".sheet");
    if (sheet) sheet.scrollTop = 0;
  }
  /** Closes a field of the list, and reports whether there was one. */
  closeField() {
    return !!this.querySelector("hub-folder-list")?.closeField();
  }
  private pick(path: string) {
    this.dispatchEvent(
      new CustomEvent("pick", { detail: { path, write: this.write } }),
    );
  }
  private usedBefore(host: string) {
    const seen = new Set(this.have);
    const used: string[] = [];
    for (const place of usedPlaces(this.model)) {
      const folder = shownFolder(place.folder);
      if (place.box === host && !seen.has(folder) && used.length < 5) {
        seen.add(folder);
        used.push(folder);
      }
    }
    if (!used.length) return nothing;
    return html`<h3 class="folder-h" id="used-before">Used before</h3>
      <ul class="folder-rows folder-used" aria-labelledby="used-before">
        ${used.map(
          (folder) =>
            html`<li>
              <button
                type="button"
                class="folder-row"
                ?disabled=${this.busy || !this.model.online}
                @click=${() => this.querySelector("hub-folder-list")!.open(folder)}
              >
                ${icon("folder")}<span class="folder-name"
                  ><bdi
                    >${attachmentName(crumbs(folder).at(-1)!.name)}</bdi
                  ></span
                ><span class="folder-to"
                  ><bdi>${attachmentName(folder)}</bdi></span
                >
              </button>
            </li>`,
        )}
      </ul>`;
  }
  protected render() {
    const host = this.model.boxes.find((b) => b.kind === "host");
    if (!host) return nothing;
    const { use: folder, asked } = this.at;
    const long =
      folder !== undefined &&
      encodedBytes(homeRelative(folder)) - 2 > boxLimits.folder;
    const path = this.last ? crumbs(this.last) : [];
    const start = path.length ? (path.at(-2) ?? path[0]!).folder : "~";
    // A refusal that comes late isn't said of the folder that has been gone to meanwhile.
    const words = long
      ? "This path is too long."
      : folder === this.tried
        ? this.wrong
        : "";
    return html`<div class="folder-sheet">
      <div class="folder-scroll">
        ${this.past ? nothing : this.usedBefore(host.box)}
        ${keyed(
          host.box,
          html`<hub-folder-list
            .model=${this.model}
            .box=${host.box}
            .start=${start}
            @moved=${() => {
              this.past = true;
              this.wrong = "";
            }}
            @at=${(event: CustomEvent) => (this.at = event.detail)}
          ></hub-folder-list>`,
        )}
      </div>
      <div class="folder-foot">
        ${words ? html`<p class="folder-wrong" role="alert">${words}</p>` : nothing}
        <!-- Above the choice, which rests on the button: it doesn't move from under the finger. -->
        <p class="mount-warning">
          ${oneReads} ${this.write ? oneWrites : oneStays}
        </p>
        <fieldset class="mount-choice">
          <legend class="sr-only">Access</legend>
          ${[false, true].map(
            (write) =>
              html`<label
                ><input
                  type="radio"
                  name="mount-write"
                  .checked=${live(this.write === write)}
                  @change=${() => (this.write = write)}
                />${write ? "Read-write" : "Read-only"}</label
              >`,
          )}
        </fieldset>
        <button
          type="button"
          class="btn btn-primary box-sheet-act folder-use"
          data-once
          ?disabled=${folder === undefined || long || this.busy}
          @click=${() => {
            this.tried = folder;
            this.pick(folder!);
          }}
        >
          Add
          <span class="folder-use-path"
            ><bdi dir="ltr">${attachmentName(folder ?? asked)}</bdi></span
          >
        </button>
      </div>
    </div>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-mount-list": HubMountList;
    "hub-mount-picker": HubMountPicker;
  }
}
