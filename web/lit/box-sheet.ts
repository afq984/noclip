import { LitElement, html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { boxNote, boxOffer, boxSheetWhy, stopWarning } from "./boxes.ts";

const stateOf = (box: Box) =>
  JSON.stringify([box.phase, box.router, box.reason]);

/** A box's one action (app-boxes-buttons-ux.md §1). Stop is only here, so this is its
 * confirmation. */
@customElement("hub-box-sheet")
export class HubBoxSheet extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor box = "";
  private opened = 0;
  private since = 0;
  private was = "";
  private from: Element | null = null;
  // It opens under the finger: for 600 ms it takes no press, the backdrop included.
  private early = {
    handleEvent: (event: MouseEvent) => {
      if (!event.detail || Date.now() - this.opened >= 600) return;
      event.preventDefault();
      event.stopPropagation();
    },
    capture: true,
  };
  // On the window, since a click on the sheet's text takes the focus out of it.
  private key = (event: KeyboardEvent) => {
    if (event.key === "Escape") {
      event.stopPropagation();
      this.close();
    }
    // Enter held on what opened the sheet would close and open it over and over.
    if (event.key === "Enter" && event.repeat) event.preventDefault();
  };
  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    this.opened = this.since = Date.now();
    this.from = document.activeElement;
    window.addEventListener("keydown", this.key, true);
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    window.removeEventListener("keydown", this.key, true);
    if (this.from instanceof HTMLElement && this.from.isConnected)
      this.from.focus();
  }
  private close() {
    this.dispatchEvent(new Event("close"));
  }
  /** The box while it is as it was when the sheet opened: Start and Stop never swap in place. */
  private shown() {
    const box = this.model.boxes.find((b) => b.box === this.box);
    if (!box) return;
    this.was ||= stateOf(box);
    const offer = boxOffer(box, !!this.model.boxSupport?.off);
    return offer && stateOf(box) === this.was ? { box, offer } : undefined;
  }
  protected firstUpdated() {
    this.querySelector<HTMLElement>(".sheet-close")?.focus();
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  protected render() {
    const shown = this.shown();
    if (!shown) return nothing;
    const { box, offer } = shown;
    const m = this.model;
    const pending = m.online ? m.boxAsks.pending(box) : undefined;
    const why = boxSheetWhy(box);
    // Refused in the first 600 ms, a press restarts the wait: a triple tap stops nothing.
    return html`<div
      @click=${this.early}
      @pointerdown=${() => {
        if (Date.now() - this.since < 600) this.opened = Date.now();
      }}
    >
      <div class="sheet-backdrop" @click=${() => this.close()}>
        <section
          class="sheet"
          role="dialog"
          aria-modal="true"
          aria-label=${`Box ${box.label}`}
          @click=${(event: Event) => event.stopPropagation()}
        >
          <div class="sheet-handle"></div>
          <button
            class="sheet-close icon-button"
            aria-label="Close dialog"
            @click=${() => this.close()}
          >
            ×
          </button>
          <h2 class="box-sheet-title">
            ${box.label} · ${boxNote(box) || "Running"}
          </h2>
          ${
            offer.press === "stop"
              ? html`<p>
                  ${stopWarning(
                    box,
                    m.agents.filter((a) => a.box?.box === box.box),
                  )}
                </p>`
              : nothing
          }
          ${why ? html`<p>${why}</p>` : nothing}
          ${m.online ? nothing : html`<p>Needs a live connection</p>`}
          <button
            class="btn box-sheet-act"
            data-once
            ?disabled=${!m.online || pending === "stop" || pending === offer.press}
            @click=${async () => {
              const sent = m.boxAsks.send(m, box, offer.press);
              if (offer.press === "stop") {
                // What opened the sheet goes while the box is stopping: focus the heading.
                this.from = document.querySelector(
                  `[data-box="${CSS.escape(box.box)}"] .box-head .group-h`,
                );
                this.close();
              }
              await sent;
              // Said under the box's heading, which the sheet would cover.
              if (
                m.boxAsks.failure(
                  m.boxes.find((b) => b.box === this.box) ?? box,
                )
              )
                this.close();
            }}
          >
            ${offer.press === "stop" ? "Stop box" : pending ? html`<span class="spinner"></span>Starting…` : "Start"}
          </button>
        </section>
      </div>
    </div>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-box-sheet": HubBoxSheet;
  }
}
