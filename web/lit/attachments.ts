import { attachmentName } from "../shared/chat.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import type { SentFile } from "../shared/protocol.ts";
import { isPicture } from "./box-files.ts";
import { icon } from "./icons.ts";
import type { MediaSelection, Picture } from "./viewer.ts";

export function fileSize(bytes: number) {
  return bytes < 1024 ? `${bytes} B` : `${Math.ceil(bytes / 1024)} KB`;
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
    class=${`chat-media ${images.length === 1 ? "chat-media--one" : ""}`}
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

/** A new address for a file whose old one failed: as BoxFiles.renew answers. */
export type Renew = (blob: string) => Promise<string | undefined>;

/** The pictures and files of a message of the user's to a host agent: pictures first. */
@customElement("hub-sent-files")
export class HubSentFiles extends LitElement {
  @property({ attribute: false }) accessor files: SentFile[] = [];
  /** When it was sent, for the viewer. */
  @property({ attribute: false }) accessor at: number | undefined;
  /** It's on its way: a file with no address yet is one that hasn't been asked about. */
  @property({ type: Boolean }) accessor waiting = false;
  @property({ attribute: false }) accessor renew!: Renew;
  /** There's a connection: what failed without one is tried again. */
  @property({ attribute: false }) accessor online = true;
  /** New addresses, by the file's ID. Empty: the hub has none. */
  @state() private accessor fresh: ReadonlyMap<string, string> = new Map();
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
    return this.fresh.get(f.blob) ?? f.url;
  }
  private async ask(blob: string) {
    const url = await this.renew(blob);
    if (url !== undefined) this.fresh = new Map(this.fresh).set(blob, url);
    return url;
  }
  private async failed(blob: string, url: string) {
    this.broken = new Set(this.broken).add(url);
    if (this.asked.has(blob)) return;
    this.asked.add(blob);
    const next = await this.ask(blob);
    // The same address again is worth one more try: it may have been the connection.
    if (next)
      this.broken = new Set([...this.broken].filter((old) => old !== next));
  }
  /** A download that fails says nothing to the page, so the address is renewed first. */
  private async download(event: Event, f: SentFile) {
    event.preventDefault();
    const url = (await this.ask(f.blob)) ?? this.address(f);
    if (!url) return;
    const link = document.createElement("a");
    link.href = url;
    link.download = attachmentName(f.name);
    link.click();
  }
  private open(images: Picture[], index: number, event: Event) {
    this.dispatchEvent(
      new CustomEvent<MediaSelection>("chat-media", {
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
    const images: (Picture & { blob: string })[] = [],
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
            (image) => void this.failed(image.blob, image.url),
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
