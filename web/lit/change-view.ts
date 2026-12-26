import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { guard } from "lit/directives/guard.js";
import { ref } from "lit/directives/ref.js";
import { repeat } from "lit/directives/repeat.js";
import { SignalWatcher } from "@lit-labs/signals";
import { attachmentName } from "../shared/chat.ts";
import type { ChangeContent, FileDiff } from "../shared/protocol.ts";
import { changeHunks, changeNotes, type ChangeRow } from "./change-rows.ts";
import { deskWidth } from "./file-view.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import { keepTab, PaneEscape } from "./side-pane.ts";
import type { ChangePlace } from "./state.ts";

/** A diff the hub is too busy to give is asked for again in a moment, this often. */
const busyTries = 3;
const busyWait = 2_000;

const files = (n: number) => `${n} file${n === 1 ? "" : "s"}`;
/** A file's name as the diff has it, and for a moved or copied one where to. */
const named = (file: FileDiff) =>
  attachmentName(file.path) +
  (file.moveTo ? ` → ${attachmentName(file.moveTo)}` : "");
const what = { add: "New", delete: "Deleted", copy: "Copy" } as Record<
  FileDiff["op"],
  string | undefined
>;
const counts = (added: number, removed: number) =>
  html`<span class="add">+${added}</span> <span class="del">−${removed}</span>`;

/** A line, its wrapped rest two characters further in than it begins. Set on the element: the
 * page's policy allows no style attribute. */
function row({ mark, old, new: next, text, end }: ChangeRow) {
  const space = /^[ \t]*/.exec(text)![0];
  return html`<div
      class=${mark === "+" ? "change-line change-line--add" : mark === "-" ? "change-line change-line--del" : "change-line"}
    >
      <span class="change-old">${old}</span
      ><span class="change-new">${next}</span
      ><span class="change-sign">${mark === "-" ? "−" : mark}</span
      ><span
        class="file-line-text"
        ${ref((element) => {
          if (!(element instanceof HTMLElement) || !space) return;
          const tabs = space.split("\t").length - 1;
          if (tabs) element.style.setProperty("--stop", "var(--tab)");
          element.style.setProperty("--tabs", String(tabs));
          element.style.setProperty("--indent", String(space.length - tabs));
        })}
        >${text}</span
      >
    </div>
    ${end ? html`<p class="change-note">No newline at end of file</p>` : nothing}`;
}

const body = (file: FileDiff) => {
  const hunks = changeHunks(file);
  const widest = hunks
    .flatMap((hunk) => hunk.rows)
    .reduce((n, r) => Math.max(n, r.old ?? 0, r.new ?? 0), 0);
  return html`<div
    class="change-body"
    ${ref((element) => {
      if (element instanceof HTMLElement)
        element.style.setProperty("--digits", `${String(widest).length}ch`);
    })}
  >
    ${changeNotes(file).map((note) => html`<p class="change-note">${note}</p>`)}
    ${hunks.map(
      (hunk) =>
        html`<div class="change-hunk">${hunk.head}</div>
          ${hunk.rows.map(row)}`,
    )}
  </div>`;
};

const sameChange = (a: ChangePlace, b: ChangePlace | undefined) =>
  a.box === b?.box && a.change === b.change;

/** A presented change, where a file would be: all its files on one page. */
@customElement("hub-change-view")
export class HubChangeView extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor place: ChangePlace | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  @state() private accessor content: ChangeContent | undefined;
  /** Why there's nothing to show, and whether asking again may help. */
  @state() private accessor refused:
    { words: string; again: boolean } | undefined;
  /** The list of files is open, to jump from, or that of the revisions. */
  @state() private accessor listing: "" | "files" | "revisions" = "";
  /** The newest revision there was as this change was opened: a later one is news. */
  private opened = 0;
  @state() private accessor folded: ReadonlySet<FileDiff> = new Set();
  /** There was no hub to ask; it's asked when there is. */
  private waiting = false;
  /** What had the focus as it opened. */
  private from: HTMLElement | undefined;
  private width = deskWidth();
  private widthChanged = () => this.requestUpdate();

  constructor() {
    super();
    new PaneEscape(
      this,
      () => !!this.place,
      () => (this.listing ? (this.listing = "") : this.close()),
    );
  }
  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    this.width.addEventListener("change", this.widthChanged);
  }
  disconnectedCallback() {
    this.width.removeEventListener("change", this.widthChanged);
    super.disconnectedCallback();
  }

  protected willUpdate(changed: PropertyValues<this>) {
    if (!changed.has("place")) return;
    this.content = this.refused = undefined;
    this.waiting = false;
    this.listing = "";
    this.folded = new Set();
    if (this.place && !sameChange(this.place, changed.get("place")))
      this.opened = this.latest();
    if (this.place) void this.load(this.place);
  }

  protected updated(changed: PropertyValues<this>) {
    if (changed.has("place")) {
      const before = changed.get("place");
      const at = document.activeElement;
      if (this.place) {
        if (!before && at instanceof HTMLElement) this.from = at;
        // What was being typed in the message field beside it goes on there.
        if (!(this.width.matches && at instanceof HTMLTextAreaElement)) {
          // Another revision of the same change: the focus stays by what chose it.
          const chosen = sameChange(this.place, before)
            ? this.querySelector<HTMLButtonElement>(".change-revision")
            : null;
          (
            chosen ?? this.querySelector<HTMLButtonElement>(".viewer-close")
          )?.focus();
        }
      } else if (
        before &&
        (!at || at === document.body) &&
        this.from?.isConnected
      )
        this.from.focus();
    }
    if (this.waiting && this.place && this.model.online) {
      this.waiting = false;
      void this.load(this.place);
    }
  }

  private async load(place: ChangePlace, tries = 0): Promise<void> {
    this.refused = undefined;
    const reply = await this.model.chat.request(
      {
        t: "change.open",
        id: this.model.id(),
        box: place.box,
        change: place.change,
        revision: place.revision,
      },
      true,
    );
    if (this.place !== place) return;
    // No reply at all: the connection is gone.
    if (!reply) {
      this.waiting = true;
      this.requestUpdate();
      return;
    }
    if (reply.t !== "change.content") {
      const code = reply.t === "err" ? reply.code : "";
      this.refused =
        code === "not_found"
          ? { words: "This change isn't here anymore.", again: false }
          : code === "not_supported"
            ? { words: "noclip can't show changes here.", again: false }
            : { words: "The change couldn't be loaded.", again: true };
      return;
    }
    let status = 0;
    let content: ChangeContent | undefined;
    try {
      const response = await fetch(reply.content);
      status = response.status;
      if (response.ok) content = (await response.json()) as ChangeContent;
    } catch {
      // The connection failed.
    }
    if (this.place !== place) return;
    if (content) this.content = content;
    // The address has run out, or the hub is busy: asked again, it says how things are.
    else if (
      (status === 403 && !tries) ||
      (status === 503 && tries < busyTries)
    ) {
      if (status === 503)
        await new Promise((next) => setTimeout(next, busyWait));
      if (this.place === place) return this.load(place, tries + 1);
    } else
      this.refused = { words: "The change couldn't be loaded.", again: true };
  }

  private close() {
    this.dispatchEvent(new Event("close"));
  }

  /** The newest revision of this change that the app knows of: also one whose call has just
   * come into the conversation. */
  private latest() {
    const place = this.place!;
    return (this.model.page?.events ?? []).reduce(
      (n, e) =>
        e.kind === "result" && e.presented?.change === place.change
          ? Math.max(n, e.presented.revision)
          : n,
      Math.max(place.revision, place.latest ?? 0),
    );
  }

  private choose(revision: number) {
    this.listing = "";
    const place = this.place!;
    if (revision === place.revision) return;
    // Who chooses among them knows of them all.
    this.opened = this.latest();
    this.model.openChange({ ...place, revision, latest: this.opened });
  }

  private head(file: FileDiff) {
    return [...this.querySelectorAll<HTMLElement>(".change-file")][
      this.content!.files.indexOf(file)
    ];
  }

  private async fold(file: FileDiff) {
    const folded = new Set(this.folded);
    if (!folded.delete(file)) folded.add(file);
    this.folded = folded;
    await this.updateComplete;
    // Folded from the middle of the file, its head stays where it was pressed.
    const section = this.head(file),
      stage = this.querySelector(".viewer-stage");
    if (
      section &&
      stage &&
      section.getBoundingClientRect().top < stage.getBoundingClientRect().top
    )
      section.scrollIntoView({ block: "start" });
  }

  private async jump(file: FileDiff) {
    this.listing = "";
    if (this.folded.has(file)) await this.fold(file);
    else await this.updateComplete;
    const section = this.head(file);
    section?.scrollIntoView({ block: "start" });
    section?.querySelector("button")?.focus({ preventScroll: true });
  }

  private summary({ files: all }: ChangeContent) {
    const total = (n: (file: FileDiff) => number) =>
      all.reduce((sum, file) => sum + n(file), 0);
    return html`${
      all.length > 1
        ? html`<button
            type="button"
            class="change-count"
            aria-expanded=${this.listing === "files"}
            @click=${() => (this.listing = this.listing === "files" ? "" : "files")}
          >
            ${files(all.length)}<span class="chev" aria-hidden="true"></span>
          </button>`
        : files(all.length)
    }
    ·
    ${counts(
      total((f) => f.added),
      total((f) => f.removed),
    )}`;
  }

  private stage() {
    if (this.refused)
      return html`<div class="file-center">
        <p role="status">${this.refused.words}</p>
        ${
          this.refused.again
            ? html`<button
                class="btn"
                @click=${() => void this.load(this.place!)}
              >
                Try again
              </button>`
            : nothing
        }
      </div>`;
    if (this.waiting && !this.model.online)
      return html`<div class="file-center">
        <p role="status">
          noclip isn't connected. The change opens when it's back.
        </p>
      </div>`;
    if (!this.content)
      return html`<div class="file-center">
        <span class="spinner" role="status" aria-label="Loading change"></span>
      </div>`;
    return repeat(
      this.content.files,
      (file) => file,
      (file) => {
        const open = !this.folded.has(file);
        return html`<section class="change-file" aria-label=${named(file)}>
          <h2 class="change-head">
            <button
              type="button"
              aria-expanded=${open}
              @click=${() => void this.fold(file)}
            >
              <span class="chev" aria-hidden="true"></span>
              <span class="path">${named(file)}</span>
              ${what[file.op] ? html`<span class="change-op">${what[file.op]}</span>` : nothing}
              <span class="change-counts"
                >${counts(file.added, file.removed)}</span
              >
            </button>
          </h2>
          ${open ? guard([file], () => body(file)) : nothing}
        </section>`;
      },
    );
  }

  protected render() {
    const place = this.place;
    if (!place) return nothing;
    const content = this.content;
    // Drawn again when the connection comes back.
    void this.model.online;
    const title = attachmentName(content?.title ?? place.title);
    const latest = this.latest();
    return html`<section
      class="viewer viewer--file viewer--change side-pane"
      role="dialog"
      aria-modal=${this.width.matches ? "false" : "true"}
      aria-label="Change viewer"
      @keydown=${(event: KeyboardEvent) => {
        if (!this.width.matches) keepTab(event, this);
      }}
    >
      <header class="viewer-bar">
        <button
          class="icon-btn viewer-close"
          aria-label="Close change"
          @click=${this.close}
        >
          ${icon("close")}
        </button>
        <span class="viewer-details" title=${title}>
          <b>${title}</b>
          <small
            >${
              latest > 1
                ? html`<button
                    type="button"
                    class="change-count change-revision"
                    aria-expanded=${this.listing === "revisions"}
                    @click=${() => (this.listing = this.listing === "revisions" ? "" : "revisions")}
                  >
                    Revision ${place.revision}<span
                      class="chev"
                      aria-hidden="true"
                    ></span>
                  </button>`
                : `Revision ${place.revision}`
            }${content ? html` · ${this.summary(content)}` : nothing}</small
          >
        </span>
        ${
          latest > this.opened && latest > place.revision
            ? html`<p class="change-newer" role="status">
                Revision ${latest} is here
                <button
                  type="button"
                  class="btn btn-quiet"
                  @click=${() => this.choose(latest)}
                >
                  Show
                </button>
              </p>`
            : nothing
        }
      </header>
      <div class="viewer-stage">${this.stage()}</div>
      ${
        this.listing === "files" && content
          ? html`<ul class="change-list" aria-label="Files">
              ${content.files.map(
                (file) =>
                  html`<li>
                    <button type="button" @click=${() => void this.jump(file)}>
                      <span class="path">${named(file)}</span>
                      <span class="change-counts"
                        >${counts(file.added, file.removed)}</span
                      >
                    </button>
                  </li>`,
              )}
            </ul>`
          : nothing
      }
      ${
        this.listing === "revisions"
          ? html`<ul class="change-list" aria-label="Revisions">
              ${Array.from({ length: latest }, (_, i) => latest - i).map(
                (n) =>
                  html`<li>
                    <button
                      type="button"
                      aria-current=${n === place.revision ? "true" : "false"}
                      @click=${() => this.choose(n)}
                    >
                      Revision ${n}
                    </button>
                  </li>`,
              )}
            </ul>`
          : nothing
      }
    </section>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-change-view": HubChangeView;
  }
}
