import { attachmentName } from "../shared/files.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import type { SentFile } from "../shared/protocol.ts";
import { isPicture } from "./box-files.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import type { MediaSelection, Picture } from "./viewer.ts";

export function fileSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  const kb = Math.ceil(bytes / 1024);
  return kb < 1024 ? `${kb} KB` : `${Math.ceil((kb / 1024) * 10) / 10} MB`;
}
const extension = (name: string) =>
  name.split(".").at(-1)?.slice(0, 4).toUpperCase();

/** A message's pictures: one up to its own shape, more in two columns, "+N" on the fourth. */
export function mediaGrid<T extends Picture>(
  images: T[],
  open: (index: number, event: Event) => void,
  broken?: (image: T) => void,
) {
  return html`<div
    class=${`attachment-media ${images.length === 1 ? "attachment-media--one" : ""}`}
  >
    ${images.slice(0, 4).map(
      (image, i) =>
        html`<button
          type="button"
          class="thumb"
          aria-label=${`Open image: ${attachmentName(image.name)}`}
          @click=${(event: Event) => open(i, event)}
        >
          <img
            src=${image.url}
            alt=${attachmentName(image.name)}
            loading="lazy"
            width=${image.width ?? 1}
            height=${image.height ?? 1}
            @error=${() => broken?.(image)}
          />
          ${i === 3 && images.length > 4 ? html`<span class="thumb-more">+${images.length - 4}</span>` : nothing}
        </button>`,
    )}
  </div>`;
}

/** A text file of a message: a tap downloads it. */
export function fileCard(
  a: { name: string; bytes: number; url: string },
  tapped?: (event: Event) => void,
) {
  return html`<a
    class="file"
    href=${a.url}
    download=${attachmentName(a.name)}
    @click=${(event: Event) => tapped?.(event)}
  >
    <span class="file-ext">${extension(a.name)}</span>
    <span class="file-detail"
      ><b>${attachmentName(a.name)}</b
      ><small>${fileSize(a.bytes)} · text</small></span
    >
    <span class="file-download" aria-label="Download">${icon("download")}</span>
  </a>`;
}

/** A card of something that can't be had now. */
const plainCard = (name: string, said: string) =>
  html`<div class="file">
    <span class="file-ext">${extension(name)}</span>
    <span class="file-detail"
      ><b>${attachmentName(name)}</b><small>${said}</small></span
    >
  </div>`;

/** The pictures and files of a message of the user's to a host agent: pictures first. */
@customElement("hub-sent-files")
export class HubSentFiles extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor files: SentFile[] = [];
  /** When it was sent, for the viewer. */
  @property({ attribute: false }) accessor at: number | undefined;
  /** It's on its way: a file with no address yet is one that hasn't been asked about. */
  @property({ type: Boolean }) accessor waiting = false;
  /** There's a connection: what failed without one is tried again. */
  @property({ attribute: false }) accessor online = true;
  /** The addresses that gave no picture. */
  @state() private accessor broken: ReadonlySet<string> = new Set();
  /** The files a new address was asked for, each once. */
  private asked = new Set<string>();

  protected createRenderRoot() {
    return this;
  }
  protected willUpdate(changed: Map<string, unknown>) {
    if (changed.get("online") === false && this.online) {
      this.asked.clear();
      this.broken = new Set();
    }
  }
  private address(f: SentFile) {
    return this.model.boxFiles.address(f.blob, f.url);
  }
  private async failed(f: SentFile, url: string) {
    this.broken = new Set(this.broken).add(url);
    if (this.asked.has(f.blob)) return;
    this.asked.add(f.blob);
    if (!(await this.model.boxFiles.renew(this.model, f.blob))) return;
    // The same address again is worth one more try: it may have been the connection.
    const next = this.address(f);
    this.broken = new Set([...this.broken].filter((old) => old !== next));
  }
  /** A download that fails says nothing to the page, so the address is renewed first. */
  private async download(event: Event, f: SentFile) {
    event.preventDefault();
    await this.model.boxFiles.renew(this.model, f.blob);
    const url = this.address(f);
    if (!url) return;
    const link = document.createElement("a");
    link.href = url;
    link.download = attachmentName(f.name);
    link.click();
  }
  private open(images: Picture[], index: number, event: Event) {
    this.dispatchEvent(
      new CustomEvent<MediaSelection>("attachment-media", {
        bubbles: true,
        detail: {
          images,
          from: "you",
          at: this.at,
          index,
          trigger: event.currentTarget as HTMLElement,
        },
      }),
    );
  }
  protected render() {
    const images: (SentFile & { url: string })[] = [],
      missing: SentFile[] = [],
      others: SentFile[] = [];
    for (const f of this.files) {
      const url = this.address(f);
      if (!isPicture(f.media)) others.push(f);
      else if (url && !this.broken.has(url)) images.push({ ...f, url });
      else missing.push(f);
    }
    return html`${
      images.length
        ? mediaGrid(
            images,
            (i, event) => this.open(images, i, event),
            (image) => void this.failed(image, image.url),
          )
        : nothing
    }${missing.map((f) =>
      plainCard(
        f.name,
        this.waiting && !this.address(f)
          ? fileSize(f.bytes)
          : `Picture · ${fileSize(f.bytes)} · not available`,
      ),
    )}${others.map((f) => {
      const url = this.address(f);
      return url
        ? fileCard({ ...f, url }, (event) => void this.download(event, f))
        : plainCard(
            f.name,
            this.waiting
              ? fileSize(f.bytes)
              : `${fileSize(f.bytes)} · not available`,
          );
    })}`;
  }
}
