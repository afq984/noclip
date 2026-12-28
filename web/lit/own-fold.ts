import { html, LitElement, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ownWords } from "./own-words.ts";
import { conversationID, type HubStore } from "./model.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

/** Lines a long message is folded to (style.css), and how many more it takes to be worth a
 * press. */
const shown = 12;
const spare = 2;

/** What the hub cut off a message: its button to ask for more, and before any of it has come,
 * how much that is and how to ask. */
export type Cut = {
  button: unknown;
  size?: string | undefined;
  ask?: (() => void) | undefined;
};

/** Whether the words may stand in more lines than are shown whole, at any width: reckoned at
 * eight characters a line, fewer than the narrowest bubble holds of wide ones. */
const mayFill = (text: string) => {
  let lines = 0;
  for (const line of text.split("\n")) {
    lines += Math.ceil(line.length / 8) || 1;
    if (lines > shown + spare) return true;
  }
  return false;
};

/** Which message of the conversation on screen this is, to say whether it was opened. */
export const filedMessage = (
  model: HubStore,
  e: Pick<TranscriptEvent, "id" | "uid">,
) => {
  // A row of a conversation that's just left the screen may be drawn once more, with no page.
  const page = model.page;
  return `${page ? conversationID(page.m, page.key) : ""}|${e.uid || e.id}`;
};

/** A message opened while it waited stays open once the conversation shows it: `is` tells which
 * event that is. */
export const carryOpen = (
  model: HubStore,
  waiting: string,
  is: (e: TranscriptEvent) => boolean,
) => {
  if (!model.unfolded.has(`message:${waiting}`)) return;
  const filed = model.page?.events.find(is);
  if (filed) model.unfold("message", filedMessage(model, filed), true);
};

/** The user's own words, inside their bubble. A long message stands folded until "Show all", and
 * stays open from then on: `message` says which one it is. Of one the hub cut, "Show all" asks for
 * the rest too, and is the one button while folded. */
export const saidByUser = (
  model: HubStore,
  text: string,
  message: string,
  cut?: Cut,
) =>
  mayFill(text)
    ? html`<hub-own-words
        .model=${model}
        .text=${text}
        .message=${message}
        .cut=${cut}
      ></hub-own-words>`
    : html`${ownWords(text)}${cut?.button}`;

@customElement("hub-own-words")
export class HubOwnWords extends LitElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ attribute: false }) accessor text = "";
  @property({ attribute: false }) accessor message = "";
  @property({ attribute: false }) accessor cut: Cut | undefined;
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
  private open() {
    // What's being read stays where it is, also at the end of the conversation.
    this.dispatchEvent(new Event("hub-hold", { bubbles: true }));
    this.model.unfold("message", this.message, true);
    this.cut?.ask?.();
    this.requestUpdate();
    void this.updateComplete.then(() =>
      this.querySelector<HTMLElement>(".own-fold")!.focus({
        preventScroll: true,
      }),
    );
  }
  protected render() {
    const shut =
      this.long && !this.model.unfolded.has(`message:${this.message}`);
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
              Show all${this.cut?.size ? ` · ${this.cut.size}` : ""}
            </button>`
          : this.cut?.button
      }`;
  }
}
