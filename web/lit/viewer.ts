import { attachmentName } from "../shared/chat.ts";
import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ref } from "lit/directives/ref.js";
import type { ChatMessage } from "../shared/chat.ts";
import { icon } from "./icons.ts";
import { time } from "./presentation.ts";
import { fileSize } from "./chat-view.ts";

export interface MediaSelection {
  message: ChatMessage;
  index: number;
  trigger: HTMLElement;
}

@customElement("hub-chat-viewer")
export class HubChatViewer extends LitElement {
  @property({ attribute: false }) accessor selection:
    MediaSelection | undefined;
  @state() private accessor index = 0;
  private trigger: HTMLElement | undefined;

  protected createRenderRoot() {
    return this;
  }
  protected updated(changed: Map<string, unknown>) {
    if (changed.has("selection") && this.selection) {
      this.index = this.selection.index;
      this.trigger = this.selection.trigger;
      this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
    }
  }
  private close() {
    this.dispatchEvent(new Event("close"));
    this.trigger?.focus();
  }
  private key(event: KeyboardEvent) {
    const count =
      this.selection?.message.attachments.filter((a) => a.kind === "image")
        .length ?? 0;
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
    const message = this.selection?.message;
    if (!message) return nothing;
    const images = message.attachments.filter((a) => a.kind === "image");
    const image = images[this.index] ?? images[0];
    if (!image) return nothing;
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
            ${message.dir === "out" ? "you" : message.peer.label} ·
            ${time(message.createdAt)}</small
          ></span
        >
        <a
          class="icon-btn"
          href=${image.url}
          download=${attachmentName(image.name)}
          aria-label="Download image"
          >${icon("download")}</a
        >
      </header>
      <div class="viewer-stage">
        <img
          src=${image.url}
          alt=${attachmentName(image.name)}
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
