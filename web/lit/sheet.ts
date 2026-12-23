import { LitElement, html, type TemplateResult } from "lit";
import { SignalWatcher } from "@lit-labs/signals";

/** A sheet that opens under a finger: for 600 ms it takes no press, the backdrop included. It
 * closes on Escape wherever the focus is, and then gives the focus back. */
export class SheetElement extends SignalWatcher(LitElement) {
  private opened = 0;
  private since = 0;
  protected from: Element | null = null;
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
  protected close() {
    this.dispatchEvent(new Event("close"));
  }
  protected firstUpdated() {
    this.querySelector<HTMLElement>(".sheet-close")?.focus();
  }
  protected sheet(label: string, content: TemplateResult) {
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
          aria-label=${label}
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
          ${content}
        </section>
      </div>
    </div>`;
  }
}
