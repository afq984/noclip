import type { ReactiveController, ReactiveControllerHost } from "lit";
import { rowsBetween } from "./line-blocks.ts";

// Picking lines of a file or of a change, by pointer, finger and keyboard. A row says which
// lines it is, `data-from` and `data-to`; what starts a comment on it says `data-gutter`, a line's
// number. Rows that are picked get `data-marked`, which is "writing" while a field is open.

/** Lines `from` to `to`, the first of a file being 1. */
export type Range = { from: number; to: number };

export const union = (a: Range, b: Range): Range => ({
  from: Math.min(a.from, b.from),
  to: Math.max(a.to, b.to),
});

const rowOf = (at: EventTarget | null) =>
  at instanceof Element
    ? at.closest<HTMLElement>("[data-from]")
    : (null as HTMLElement | null);
const rangeOf = (row: HTMLElement): Range => ({
  from: Number(row.dataset.from),
  to: Number(row.dataset.to ?? row.dataset.from),
});
/** A finger is too big for a number: it marks first, and the comment is asked for apart. */
export const byTap = () => matchMedia("(pointer: coarse)").matches;

type Picks = {
  /** These lines are wanted for a comment. */
  pick(range: Range): void;
  /** Moves the open field's lines to take these in. False where no field is open. */
  extend(range: Range): boolean;
  /** The lines of the open field, which stay marked. */
  writing(): Range | undefined;
  /** Whether lines of both can be in one range: not where they're of two files. */
  together?(a: Range, b: Range): boolean;
};

export class LinePicking implements ReactiveController {
  /** Marked by a tap or the keyboard, and not yet commented on. */
  marked: Range | undefined;
  /** Where a range began. */
  private anchor: Range | undefined;
  private painted = new Set<Element>();
  /** Text was selected as the finger came down: that tap ends it, and marks nothing. */
  private selecting = false;
  /** Ends a drag that's under way. */
  private drop: (() => void) | undefined;

  constructor(
    private host: ReactiveControllerHost & HTMLElement,
    private picks: Picks,
  ) {
    host.addController(this);
  }
  hostConnected() {
    this.host.addEventListener("pointerdown", this.down);
    this.host.addEventListener("click", this.click);
    this.host.addEventListener("keydown", this.key);
  }
  hostDisconnected() {
    this.host.removeEventListener("pointerdown", this.down);
    this.host.removeEventListener("click", this.click);
    this.host.removeEventListener("keydown", this.key);
    this.drop?.();
    this.marked = this.anchor = undefined;
  }
  hostUpdated() {
    this.paint();
  }

  private together(a: Range, b: Range) {
    return this.picks.together?.(a, b) ?? true;
  }

  private mark(range: Range | undefined) {
    this.marked = range;
    this.host.requestUpdate();
  }
  /** Takes the marks off. False if there were none. */
  unmark() {
    this.anchor = undefined;
    if (!this.marked) return false;
    this.mark(undefined);
    return true;
  }
  /** A comment on the marked lines, or on one row. */
  comment(range = this.marked) {
    if (!range) return;
    // The next pick starts afresh: nothing on screen says where this one began.
    this.marked = this.anchor = undefined;
    this.picks.pick(range);
    this.host.requestUpdate();
  }
  /** Only what has changed is written: every letter of a comment draws the view again. */
  private paint() {
    const writing = this.picks.writing();
    const range = writing ?? this.marked;
    const marked = new Set<Element>(
      range ? rowsBetween(this.host, range.from, range.to) : [],
    );
    for (const row of this.painted)
      if (!marked.has(row)) row.removeAttribute("data-marked");
    // The line that joins an open field's lines to it takes the place of the bar beside them.
    const as = writing ? "writing" : "";
    for (const row of marked)
      if (row.getAttribute("data-marked") !== as)
        row.setAttribute("data-marked", as);
    this.painted = marked;
  }

  /** At a desk: a press on a number, and a drag along them. */
  private down = (event: PointerEvent) => {
    this.selecting = !!getSelection()?.toString();
    if (byTap() || event.button) return;
    const gutter = (event.target as Element).closest("[data-gutter]");
    const row = gutter && rowOf(gutter);
    if (!row) return;
    // No text gets selected by the drag, and an open field keeps the cursor.
    event.preventDefault();
    const at = rangeOf(row);
    if (event.shiftKey && this.picks.extend(at)) return;
    const start =
      event.shiftKey && this.anchor && this.together(this.anchor, at)
        ? this.anchor
        : at;
    this.anchor = start;
    this.mark(union(start, at));
    const move = (move: PointerEvent) => {
      const over = rowOf(document.elementFromPoint(move.clientX, move.clientY));
      if (
        over &&
        this.host.contains(over) &&
        this.together(start, rangeOf(over))
      )
        this.mark(union(start, rangeOf(over)));
    };
    const up = () => {
      this.drop?.();
      this.comment();
    };
    this.drop?.();
    this.drop = () => {
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", up);
      window.removeEventListener("pointercancel", cancel);
      this.drop = undefined;
    };
    const cancel = () => {
      this.drop?.();
      this.unmark();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up);
    window.addEventListener("pointercancel", cancel);
  };

  /** On a phone: a tap marks a line, a second one the last of several. A scroll or a long press
   * is no click. */
  private click = (event: MouseEvent) => {
    if (!byTap()) return;
    const target = event.target as Element;
    if (target.closest("a, button, input, textarea, [data-comment]")) return;
    const row = rowOf(target);
    if (!row || this.selecting || getSelection()?.toString()) return;
    const at = rangeOf(row);
    if (this.marked && at.from >= this.marked.from && at.to <= this.marked.to)
      return void this.unmark();
    if (this.anchor && !this.together(this.anchor, at)) this.anchor = undefined;
    this.anchor ??= at;
    this.mark(union(this.anchor, at));
  };

  /** The numbers are one stop for Tab: arrows move along them. */
  private key = (event: KeyboardEvent) => {
    const gutter = event.target as HTMLElement;
    if (!gutter.matches?.("[data-gutter]")) return;
    const row = rowOf(gutter)!;
    const at = rangeOf(row);
    if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      this.comment(this.marked ?? at);
      return;
    }
    if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
    event.preventDefault();
    // A row may have more places to press: the stops are what the keyboard goes along.
    const gutters = [
      ...this.host.querySelectorAll<HTMLElement>("[data-gutter][tabindex]"),
    ];
    const next =
      gutters[gutters.indexOf(gutter) + (event.key === "ArrowUp" ? -1 : 1)];
    if (!next) return;
    gutter.tabIndex = -1;
    next.tabIndex = 0;
    next.focus();
    if (event.shiftKey) {
      this.anchor ??= at;
      const to = rangeOf(rowOf(next)!);
      if (this.together(this.anchor, to)) this.mark(union(this.anchor, to));
    } else this.unmark();
  };
}
