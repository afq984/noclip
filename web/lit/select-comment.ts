import { html, nothing, type ReactiveController } from "lit";
import type { ReactiveControllerHost } from "lit";
import { icon } from "./icons.ts";
import { byTap } from "./line-picking.ts";
import type { selectionIn } from "./selected-text.ts";

/** What's selected of a view's text, as a comment keeps it. */
export type Selected = NonNullable<ReturnType<typeof selectionIn>>;
/** Where **Comment** for selected words goes at a desk: by where the button was let go, and on
 * the side of the words the selection went to. */
type Release = { x: number; y: number; upwards: boolean };

/** Offers a comment on words that are selected in a view of a file or a change: at a desk with a
 * button by them, on a phone in the view's bar. The view is a `.viewer--file` with its text in a
 * `.viewer-stage`. */
export class SelectingForComment implements ReactiveController {
  selected: Selected | undefined;
  /** At a desk, where its button goes. */
  private release: Release | undefined;
  /** What was selected as a press on the phone's **Comment** began. */
  private pressed: Selected | undefined;

  constructor(
    private host: ReactiveControllerHost & HTMLElement,
    private view: {
      /** What's selected of the view's text, where a comment can go on it. */
      read(): Selected | undefined;
      /** Words are selected: marked lines come off. */
      selecting(): void;
      pick(selected: Selected): void;
    },
  ) {
    host.addController(this);
  }
  hostConnected() {
    document.addEventListener("selectionchange", this.changed);
    window.addEventListener("pointerdown", this.pressedElsewhere, true);
    window.addEventListener("pointerup", this.released, true);
    window.addEventListener("pointercancel", this.pressEnded, true);
    this.host.addEventListener("scroll", this.place, true);
  }
  /** The text wraps anew where the view changes its width, and the button goes with its words. */
  private resized = new ResizeObserver(() => this.place());
  private stage: Element | undefined;
  hostDisconnected() {
    this.resized.disconnect();
    this.stage = undefined;
    document.removeEventListener("selectionchange", this.changed);
    window.removeEventListener("pointerdown", this.pressedElsewhere, true);
    window.removeEventListener("pointerup", this.released, true);
    window.removeEventListener("pointercancel", this.pressEnded, true);
    this.host.removeEventListener("scroll", this.place, true);
  }
  hostUpdated() {
    const stage = this.host.querySelector(".viewer-stage") ?? undefined;
    if (stage !== this.stage) {
      this.resized.disconnect();
      if (stage) this.resized.observe(stage);
      this.stage = stage;
    }
    this.place();
  }

  private set(selected: Selected | undefined) {
    if (selected === this.selected) return;
    this.selected = selected;
    this.host.requestUpdate();
  }

  /** The view goes on to other text. */
  forget() {
    this.pressed = undefined;
    this.set(undefined);
  }

  /** Takes the selection off. */
  unselect() {
    getSelection()?.removeAllRanges();
    this.forget();
  }

  /** A press on the phone's **Comment** begins, before the tap can clear the words. */
  press = () => {
    this.pressed = this.selected;
  };

  /** A comment on the selected words, or on the lines where all of theirs is selected. */
  comment = () => {
    const selected = this.pressed ?? this.selected;
    if (!selected) return;
    this.unselect();
    this.view.selecting();
    this.view.pick(selected);
  };

  /** On a phone the system selects, and the app only learns of it. At a desk it learns so of
   * what changes a selection while its button is up, as Shift and the arrows do. */
  private changed = () => {
    if (!byTap()) {
      if (this.selected) this.set(this.view.read());
      return;
    }
    const selected = this.view.read();
    // The tap on **Comment** may clear the selection before it arrives.
    if (!selected && this.pressed) return;
    if (selected) this.view.selecting();
    this.set(selected);
  };

  /** The press now held began on the divider, which changes the view's width and nothing of
   * what's selected. A selection that only ends over it is like any other. */
  private dividing = false;

  private pressedElsewhere = (event: PointerEvent) => {
    const target = event.target as Element;
    this.dividing = !!target.closest?.(".pane-divider");
    if (byTap() || this.dividing || target.closest?.(".select-comment")) return;
    this.set(undefined);
  };

  /** At a desk the button comes when the mouse's is let go. */
  private released = (event: PointerEvent) => {
    if (byTap()) return this.pressEnded();
    const target = event.target as Element,
      dividing = this.dividing;
    this.dividing = false;
    if (dividing || event.button || target.closest?.(".select-comment")) return;
    const { clientX: x, clientY: y } = event;
    // Once the selection is what this press leaves.
    setTimeout(() => {
      const selected = this.view.read();
      if (selected) {
        const selection = getSelection()!,
          range = selection.getRangeAt(0);
        this.release = {
          x,
          y,
          upwards:
            selection.focusNode === range.startContainer &&
            selection.focusOffset === range.startOffset,
        };
        this.view.selecting();
      }
      this.set(selected);
    });
  };

  private pressEnded = () => {
    if (!this.pressed) return;
    // Once its click has had its turn.
    setTimeout(() => {
      this.pressed = undefined;
      this.changed();
    }, 100);
  };

  /** Below the end of the selection, or above its start where it was made upwards, and on the
   * other side where there's no room. */
  place = () => {
    // Looking for a button that isn't there would go through every line, at each letter typed.
    if (!this.selected || !this.release) return;
    const button = this.host.querySelector<HTMLElement>(".select-comment");
    const selection = getSelection();
    if (!button || !selection?.rangeCount) return;
    const range = selection.getRangeAt(0);
    const rects = range.getClientRects();
    const first = rects[0],
      last = rects[rects.length - 1];
    if (!first || !last) return;
    // The words' boxes are lower than their lines, which the selection's ground fills.
    const leading = (at: Node, box: DOMRect) => {
      const line = parseFloat(getComputedStyle(at.parentElement!).lineHeight);
      return Math.max(0, (line - box.height) / 2) || 0;
    };
    const stage = this.host
        .querySelector(".viewer-stage")!
        .getBoundingClientRect(),
      own = this.host.querySelector(".viewer--file")!.getBoundingClientRect(),
      { width, height } = button.getBoundingClientRect(),
      gap = 6;
    const below = last.bottom + leading(range.endContainer, last) + gap,
      above = first.top - leading(range.startContainer, first) - gap - height;
    const top = this.release.upwards
      ? above >= stage.top
        ? above
        : below
      : below + height <= stage.bottom
        ? below
        : above;
    const left = Math.max(
      stage.left + gap,
      Math.min(this.release.x, stage.right - width - gap),
    );
    button.style.left = `${left - own.left}px`;
    button.style.top = `${top - own.top}px`;
    // Scrolled away, it goes with its words.
    button.style.visibility =
      last.bottom < stage.top || first.top > stage.bottom ? "hidden" : "";
  };

  /** The desk's button; a phone's is in the view's bar. */
  button() {
    return this.selected && !byTap()
      ? html`<button
          type="button"
          class="select-comment"
          @mousedown=${(e: Event) => e.preventDefault()}
          @click=${this.comment}
        >
          ${icon("chat")}Comment
        </button>`
      : nothing;
  }
}
