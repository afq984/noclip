import { attachmentName } from "../shared/files.ts";
import { SignalWatcher } from "@lit-labs/signals";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ref } from "lit/directives/ref.js";
import { icon } from "./icons.ts";
import { time } from "./presentation.ts";
import { fileSize } from "./attachments.ts";
import type { HubStore } from "./model.ts";

export type Picture = {
  name: string;
  bytes: number;
  url: string;
  width?: number | undefined;
  height?: number | undefined;
  /** The hub's ID of a file whose address can be renewed. */
  blob?: string | undefined;
};
export interface MediaSelection {
  images: Picture[];
  /** Who sent them, and when, if known. */
  from: string;
  at?: number | undefined;
  index: number;
  trigger: HTMLElement;
}

@customElement("hub-media-viewer")
export class HubMediaViewer extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor selection:
    MediaSelection | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  @state() private accessor index = 0;
  private asked = new Set<string>();
  private trigger: HTMLElement | undefined;

  protected createRenderRoot() {
    return this;
  }
  protected updated(changed: Map<string, unknown>) {
    if (changed.has("selection") && this.selection) {
      this.asked.clear();
      this.index = this.selection.index;
      this.trigger = this.selection.trigger;
      this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
    }
  }
  private failed({ blob }: Picture) {
    if (!blob || this.asked.has(blob)) return;
    this.asked.add(blob);
    void this.model.boxFiles.renew(this.model, blob);
  }
  private close() {
    this.dispatchEvent(new Event("close"));
    this.trigger?.focus();
  }
  private key(event: KeyboardEvent) {
    const count = this.selection?.images.length ?? 0;
    if (event.key === "Escape") {
      event.stopPropagation();
      this.close();
    }
    if (event.key === "ArrowLeft") this.index = Math.max(0, this.index - 1);
    if (event.key === "ArrowRight")
      this.index = Math.min(count - 1, this.index + 1);
    if (event.key === "Tab") {
      const focusable = [
        ...this.querySelectorAll<HTMLElement>("button:not(:disabled), a[href]"),
      ];
      if (event.shiftKey && document.activeElement === focusable[0]) {
        event.preventDefault();
        focusable.at(-1)?.focus();
      } else if (
        !event.shiftKey &&
        document.activeElement === focusable.at(-1)
      ) {
        event.preventDefault();
        focusable[0]?.focus();
      }
    }
  }
  protected render() {
    const selection = this.selection;
    if (!selection) return nothing;
    const { images, from, at } = selection;
    const image = images[this.index] ?? images[0];
    if (!image) return nothing;
    const url =
      (image.blob && this.model.boxFiles.address(image.blob, image.url)) ||
      image.url;
    return html`<section
      class="viewer"
      role="dialog"
      aria-modal="true"
      aria-label="Image viewer"
      data-testid="viewer"
      @keydown=${this.key}
    >
      <header class="viewer-bar">
        <button
          class="icon-btn viewer-close"
          aria-label="Close viewer"
          @click=${this.close}
        >
          ${icon("close")}
        </button>
        <span class="viewer-details"
          ><b>${attachmentName(image.name)}</b
          ><small
            >${fileSize(image.bytes)} · from
            ${from}${at === undefined ? "" : ` · ${time(at)}`}</small
          ></span
        >
        <a
          class="icon-btn"
          href=${url}
          download=${attachmentName(image.name)}
          aria-label="Download image"
          >${icon("download")}</a
        >
      </header>
      <div class="viewer-stage">
        <img
          src=${url}
          alt=${attachmentName(image.name)}
          @error=${() => this.failed(image)}
          ${ref((e) => {
            if (e instanceof HTMLImageElement) e.draggable = false;
          })}
        />
      </div>
      ${
        images.length > 1
          ? html`<footer class="viewer-foot">
              <button
                class="icon-btn"
                aria-label="Previous image"
                ?disabled=${this.index === 0}
                @click=${() => this.index--}
              >
                ${icon("back")}
              </button>
              <span>${this.index + 1} of ${images.length}</span>
              <button
                class="icon-btn next-image"
                aria-label="Next image"
                ?disabled=${this.index === images.length - 1}
                @click=${() => this.index++}
              >
                ${icon("back")}
              </button>
            </footer>`
          : nothing
      }
    </section>`;
  }
}
