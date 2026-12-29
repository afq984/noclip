import { LitElement, html, type TemplateResult } from "lit";
import { SignalWatcher } from "@lit-labs/signals";
import { icon } from "./icons.ts";

let gone = -Infinity;
/** Says that a sheet closes now. One that opens in its place is there at once: its backdrop would
 * otherwise go and come back. */
export const sheetGone = () => void (gone = performance.now());

/** A sheet that opens under a finger: the further taps of a double or triple tap do nothing in it,
 * its backdrop included (press-guard.ts, by the backdrop's class). It closes on Escape wherever
 * the focus is, and then gives the focus back. */
export class SheetElement extends SignalWatcher(LitElement) {
  protected from: Element | null = null;
  // On the window, since a click on the sheet's text takes the focus out of it.
  private key = (event: KeyboardEvent) => {
    if (event.key === "Escape") {
      event.stopPropagation();
      this.escape();
    }
    this.keys(event);
    // Enter held on what opened the sheet would close and open it over and over.
    if (event.key === "Enter" && event.repeat) event.preventDefault();
  };
  protected escape() {
    this.close();
  }
  /** What other keys do in it. */
  protected keys(_event: KeyboardEvent) {}
  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    this.from = document.activeElement;
    if (
      performance.now() - gone < 100 ||
      document.querySelector(".sheet-backdrop")
    )
      this.dataset.next = "";
    window.addEventListener("keydown", this.key, true);
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    sheetGone();
    window.removeEventListener("keydown", this.key, true);
    if (this.from instanceof HTMLElement && this.from.isConnected)
      this.from.focus();
  }
  protected close() {
    this.dispatchEvent(new Event("close"));
  }
  protected firstUpdated() {
    this.querySelector<HTMLElement>(".sheet-close")?.focus();
  }
  /** `kind`: another class of its backdrop. */
  protected sheet(label: string, content: TemplateResult, kind = "") {
    return html`<div
      class="sheet-backdrop ${kind}"
      @click=${() => this.close()}
    >
      <section
        class="sheet"
        role="dialog"
        aria-modal="true"
        aria-label=${label}
        @click=${(event: Event) => event.stopPropagation()}
      >
        <div class="sheet-handle"></div>
        <button
          class="sheet-close icon-button"
          aria-label="Close dialog"
          @click=${() => this.close()}
        >
          ${icon("close")}
        </button>
        ${content}
      </section>
    </div>`;
  }
}
