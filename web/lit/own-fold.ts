import { html, LitElement, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ownWords } from "./own-words.ts";
import type { HubStore } from "./model.ts";

/** Lines a long message is folded to (style.css), and how many more it takes to be worth a
 * press. */
const shown = 12;
const spare = 2;

/** The user's own words, inside their bubble. A long message stands folded until "Show all", and
 * stays open from then on. `rest` asks for what the hub cut off it, if it did. */
export const saidByUser = (
  model: HubStore,
  text: string,
  head = text,
  rest?: () => void,
) =>
  // Too little to fill the lines anywhere.
  text.length < 300 && text.split("\n").length <= shown + spare
    ? ownWords(text)
    : html`<hub-own-words
        .model=${model}
        .text=${text}
        .head=${head}
        .rest=${rest}
      ></hub-own-words>`;

@customElement("hub-own-words")
export class HubOwnWords extends LitElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor text = "";
  /** How the message begins: the same before it's in the conversation and after, and before and
   * after the rest of it has come. */
  @property({ attribute: false }) accessor head = "";
  @property({ attribute: false }) accessor rest: (() => void) | undefined;
  @state() private accessor long = false;
  private size = new ResizeObserver(([words]) => {
    const line = parseFloat(getComputedStyle(this).lineHeight);
    const height = words!.borderBoxSize[0]!.blockSize;
    // Not while nothing of it is laid out.
    if (height) this.long = height > (shown + spare) * line + 1;
  });
  protected createRenderRoot() {
    return this;
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    this.size.disconnect();
  }
  protected updated() {
    this.size.observe(this.querySelector(".own-fold-words")!);
  }
  private get key() {
    return this.head.slice(0, 1000);
  }
  private open() {
    // What's being read stays where it is, also at the end of the conversation.
    this.dispatchEvent(new Event("hub-hold", { bubbles: true }));
    this.model.unfold("message", this.key, true);
    this.rest?.();
    this.requestUpdate();
    void this.updateComplete.then(() =>
      this.querySelector<HTMLElement>(".own-fold")!.focus({
        preventScroll: true,
      }),
    );
  }
  protected render() {
    const shut = this.long && !this.model.unfolded.has(`message:${this.key}`);
    return html`<div
        class=${`own-fold ${shut ? "own-fold--shut" : ""}`}
        tabindex="-1"
      >
        <div class="own-fold-words">${ownWords(this.text)}</div>
      </div>
      ${
        shut
          ? html`<button
              type="button"
              class="btn btn-quiet more"
              @click=${this.open}
            >
              Show all
            </button>`
          : nothing
      }`;
  }
}
