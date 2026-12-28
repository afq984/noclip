import { html, LitElement } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { icon } from "./icons.ts";

const words = {
  idle: "Copy",
  busy: "Copying…",
  done: "Copied",
  refused: "Couldn’t copy",
};
/** What stands for a word on a button with an icon. */
const mark = (now: keyof typeof words) =>
  now === "busy"
    ? html`<span class="spinner"></span>`
    : icon(now === "idle" ? "copy" : now === "done" ? "check" : "close");

/** Writes a text that has yet to be read. The write starts at the press, before the text is
 * there, as a browser refuses one that comes after a wait. If it refuses all the same and the
 * text has come, another press has it at once: that is no failure. Nothing is written if the
 * text can't be had. */
async function write(text: Promise<string>): Promise<keyof typeof words> {
  const blob = text.then((t) => new Blob([t], { type: "text/plain" }));
  blob.catch(() => {});
  try {
    await navigator.clipboard.write([
      new ClipboardItem({ "text/plain": blob }),
    ]);
    return "done";
  } catch {
    return text.then(
      () => "idle",
      () => "refused",
    );
  }
}

/** Copies a piece of code or a message and says so for two seconds. Where the browser refuses,
 * the code is selected, so it can be copied by hand. */
@customElement("hub-copy")
export class HubCopy extends LitElement {
  @property({ attribute: false }) accessor text = "";
  /** In place of `text`, where that may first have to be read. */
  @property({ attribute: false }) accessor source:
    (() => string | Promise<string>) | undefined;
  @property() accessor label = "Copy";
  /** An icon before the words, or in their place but for a failure's. */
  @property() accessor drawn: "words" | "both" | "icon" = "words";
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
    const text = this.source?.() ?? this.text;
    clearTimeout(this.timer);
    try {
      if (typeof text === "string") {
        await navigator.clipboard.writeText(text);
        this.now = "done";
      } else {
        this.now = "busy";
        this.now = await write(text);
      }
    } catch {
      this.now = "refused";
      const code = this.within
        ? this.closest(this.within)?.querySelector("code")
        : undefined;
      if (code) getSelection()!.selectAllChildren(code);
    }
    clearTimeout(this.timer);
    if (this.isConnected)
      this.timer = setTimeout(() => (this.now = "idle"), 2000);
  }
  protected render() {
    // Over a piece of code all the words lie on each other, so the button is as wide as the
    // longest from the start. Among a conversation's words only the one said is there, as the
    // others would be read with it; the button ends its line, so nothing moves.
    const states = Object.keys(words) as (keyof typeof words)[];
    const stack = (this.drawn === "words" ? states : [this.now]).map(
      (state) =>
        html`<span
          aria-hidden="true"
          data-word=${state}
          ?data-shown=${state === this.now}
          >${this.drawn === "icon" && state !== "refused" ? mark(state) : words[state]}</span
        >`,
    );
    return html`<button
        class=${this.look}
        aria-label=${this.label}
        ?disabled=${this.now === "busy"}
        @click=${() => void this.copy()}
      >
        ${
          this.drawn === "both"
            ? html`<span class="copy-mark" aria-hidden="true"
                  >${mark(this.now)}</span
                ><span class="copy-words">${stack}</span>`
            : stack
        }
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
