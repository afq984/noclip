import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { asQuote, putQuote } from "./quote.ts";

/** Whether the first and the last words of a selection are the conversation's: what's read in
 * it, a waiting plan or question included. */
function inConversation(range: Range, parts: readonly Element[]) {
  const all = range.commonAncestorContainer;
  const walk = document.createTreeWalker(all, NodeFilter.SHOW_TEXT);
  let first: Node | undefined, last: Node | undefined;
  for (
    let node = all instanceof Text ? all : walk.nextNode();
    node;
    node = walk.nextNode()
  ) {
    const text = node as Text;
    if (!range.intersectsNode(text)) continue;
    const from = text === range.startContainer ? range.startOffset : 0,
      to = text === range.endContainer ? range.endOffset : text.length;
    if (!text.data.slice(from, to).trim()) continue;
    first ??= text;
    last = text;
  }
  const inside = (node: Node) => parts.some((part) => part.contains(node));
  return !!first && inside(first) && inside(last!);
}

/** Scrolls the field to its cursor, which a quote can leave out of sight: the field takes its
 * new height after the browser has looked. */
function showCursor(field: HTMLTextAreaElement, at: number) {
  if (field.scrollHeight <= field.clientHeight) return;
  // The height of what stands before the cursor, in a field as wide.
  const probe = field.cloneNode() as HTMLTextAreaElement;
  probe.removeAttribute("id");
  probe.removeAttribute("data-testid");
  probe.value = field.value.slice(0, at);
  Object.assign(probe.style, {
    position: "absolute",
    visibility: "hidden",
    width: `${field.offsetWidth}px`,
    height: "0",
    minHeight: "0",
    maxHeight: "none",
    fieldSizing: "fixed",
    overflowY: "scroll",
  });
  field.after(probe);
  const above = probe.scrollHeight;
  probe.remove();
  field.scrollTop = above - field.clientHeight;
}

/** **Quote**, under the message field while text of the conversation is selected: a press puts it
 * into the field at the cursor, as lines that begin with `> `. */
@customElement("hub-quote")
export class HubQuote extends LitElement {
  /** The draft the field holds: with another, what was selected is another's. */
  @property() accessor draft = "";
  @state() private accessor quote = "";
  /** A mouse button is down: what's selected is still being made. */
  private held = false;
  /** The quote as it was when the button was pressed. */
  private pressed: string | undefined;
  /** Looks at the selection once a press is over. */
  private settling: ReturnType<typeof setTimeout> | undefined;

  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    document.addEventListener("selectionchange", this.changed);
    window.addEventListener("pointerdown", this.down, true);
    window.addEventListener("pointerup", this.up, true);
    window.addEventListener("pointercancel", this.up, true);
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    document.removeEventListener("selectionchange", this.changed);
    window.removeEventListener("pointerdown", this.down, true);
    window.removeEventListener("pointerup", this.up, true);
    window.removeEventListener("pointercancel", this.up, true);
  }
  protected willUpdate(changed: PropertyValues<this>) {
    if (changed.has("draft")) {
      this.pressed = undefined;
      this.quote = this.selected();
    }
  }

  private selected() {
    const selection = getSelection();
    const section = this.closest("[data-testid=conversation]");
    if (!selection || selection.isCollapsed || !section) return "";
    const parts = [...section.querySelectorAll("hub-transcript, hub-ask")];
    const range = selection.getRangeAt(0);
    // A crowded line of code shows signs for its marks, and a quote would have those in place
    // of what's written (code-lines.ts).
    const crowded = [...section.querySelectorAll(".code-crowded")].some(
      (line) => range.intersectsNode(line),
    );
    return !crowded && inConversation(range, parts)
      ? asQuote(selection.toString())
      : "";
  }
  private changed = () => {
    // A press elsewhere takes the button with the selection; a new one has it once it's made.
    if (this.held) {
      if (getSelection()?.isCollapsed) this.quote = "";
      return;
    }
    const quote = this.selected();
    // The tap on **Quote** may clear the selection before it arrives.
    if (quote || !this.pressed) this.quote = quote;
  };
  private down = (event: PointerEvent) => {
    // Nothing left over from the press before may undo this one.
    clearTimeout(this.settling);
    if (
      event.pointerType === "mouse" &&
      !event.button &&
      !this.contains(event.target as Node)
    )
      this.held = true;
  };
  private up = () => {
    this.held = false;
    // Once the selection is what this press leaves, and a press on Quote has had its click.
    clearTimeout(this.settling);
    this.settling = setTimeout(
      () => {
        this.pressed = undefined;
        this.changed();
      },
      this.pressed ? 100 : 0,
    );
  };

  private put() {
    const quote = this.pressed ?? this.quote,
      field = this.closest("form")?.querySelector("textarea");
    this.pressed = undefined;
    this.quote = "";
    if (!field || !quote) return;
    const { from, to, insert, caret } = putQuote(
      field.value,
      field.selectionEnd,
      quote,
    );
    getSelection()?.removeAllRanges();
    // Within the tap, or a phone wouldn't bring up its keyboard.
    field.focus({ preventScroll: true });
    field.setSelectionRange(from, to);
    // As typed text, so that one Undo takes it all out.
    document.execCommand("insertText", false, insert);
    field.setSelectionRange(caret, caret);
    showCursor(field, caret);
  }

  protected render() {
    return this.quote
      ? html`<button
          type="button"
          class="btn quote"
          @pointerdown=${() => (this.pressed = this.quote)}
          @mousedown=${(event: Event) => event.preventDefault()}
          @click=${this.put}
        >
          Quote
        </button>`
      : nothing;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-quote": HubQuote;
  }
}
