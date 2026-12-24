import { html, LitElement } from "lit";
import { customElement, property, state } from "lit/decorators.js";

const words = { idle: "Copy", done: "Copied", refused: "Couldn’t copy" };

/** Copies a piece of code and says so for two seconds. Where the browser refuses, the code is
 * selected, so it can be copied by hand. */
@customElement("hub-copy")
export class HubCopy extends LitElement {
  @property({ attribute: false }) accessor text = "";
  /** The box that holds both this button and its `code`. */
  @property() accessor within = "";
  @property() accessor look = "";
  @state() private accessor now: keyof typeof words = "idle";
  private timer: ReturnType<typeof setTimeout> | undefined;
  protected createRenderRoot() {
    return this;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    clearTimeout(this.timer);
    this.now = "idle";
  }
  private async copy() {
    try {
      await navigator.clipboard.writeText(this.text);
      this.now = "done";
    } catch {
      this.now = "refused";
      const code = this.closest(this.within)?.querySelector("code");
      if (code) getSelection()!.selectAllChildren(code);
    }
    clearTimeout(this.timer);
    if (this.isConnected)
      this.timer = setTimeout(() => (this.now = "idle"), 2000);
  }
  protected render() {
    // All the words lie on each other, so the button is as wide as the longest from the start.
    return html`<button
        class=${this.look}
        aria-label="Copy"
        @click=${() => void this.copy()}
      >
        ${Object.entries(words).map(
          ([key, word]) =>
            html`<span aria-hidden="true" ?data-shown=${key === this.now}
              >${word}</span
            >`,
        )}
      </button>
      <span class="sr-only" role="status"
        >${this.now === "idle" ? "" : words[this.now]}</span
      >`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-copy": HubCopy;
  }
}
