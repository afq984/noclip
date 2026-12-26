import type { ReactiveController, ReactiveControllerHost } from "lit";
import type { CommentSelection } from "../shared/protocol.ts";
import { cardsIn, rowsBetween } from "./line-blocks.ts";
import { wordsIn, wordsInText } from "./selected-text.ts";

// The line at the left that joins the lines of each comment to its card, the underline of its
// selected words, and the one comment that stands out. A card says which lines it's on,
// `data-first` and `data-last`, and its selected words, `data-selection`; rows are those of line-picking.ts. The
// lines are drawn into an empty `.range-layer` beside the rows and cards, the underlines as the
// browser's highlights, which leave the text as it is (style.css). Nothing here knows the file
// view: Changes is to use it too.

/** How far apart lines stand that run beside each other, in code and in prose. */
const step = { code: 5, prose: 4.5 };
/** Room for three beside each other; a fourth shares the outermost. */
const lanes = 3;
/** How wide a line is, and the one of the comment that stands out. */
const width = { thin: 1.5, thick: 3 };
/** How far below the top of its first line a line begins. */
const inset = 3;
/** A block of lines is drawn, or passed over (line-blocks.ts). */
const shownAgain = "contentvisibilityautostatechange";

type Row = HTMLElement;

/** The two highlights of the selected words, which the file view and a change's share: a name
 * is registered once. The one that stands out is drawn over the others, where they share words. */
let highlights: Record<"waiting" | "stands", Highlight> | undefined;
function shared() {
  if (!highlights && "highlights" in CSS) {
    highlights = { waiting: new Highlight(), stands: new Highlight() };
    highlights.stands.priority = 1;
    CSS.highlights.set("comment-words", highlights.waiting);
    CSS.highlights.set("comment-words-stands", highlights.stands);
  }
  return highlights;
}

export class RangeLines implements ReactiveController {
  private observer = new ResizeObserver(() => this.draw());
  private watched: Element | undefined;
  private standing = new Map<Row, string>();
  /** Kept once found: it stands behind all the lines, which a search for it would go through. */
  private layer: HTMLElement | undefined;
  private frame = 0;
  /** What this view has put in the highlights. */
  private words: [Highlight, Range][] = [];
  constructor(
    private host: ReactiveControllerHost & HTMLElement,
    /** The ID of the comment whose field is open. */
    private writing: () => string | undefined,
  ) {
    host.addController(this);
  }
  hostConnected() {
    for (const type of ["pointerover", "pointerout", "focusin", "focusout"])
      this.host.addEventListener(type, this.moved);
    // Lines that were passed over come to be drawn, and may stand elsewhere than was guessed.
    this.host.addEventListener(shownAgain, this.later, true);
  }
  hostDisconnected() {
    for (const type of ["pointerover", "pointerout", "focusin", "focusout"])
      this.host.removeEventListener(type, this.moved);
    this.host.removeEventListener(shownAgain, this.later, true);
    this.unmarkWords();
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    this.observer.disconnect();
    this.watched = undefined;
  }
  hostUpdated() {
    this.draw();
  }

  private unmarkWords() {
    for (const [highlight, range] of this.words) highlight.delete(range);
    this.words = [];
  }

  /** The pointer or the focus came to a card, or left one. */
  private moved = (event: Event) => {
    if ((event.target as Element).closest?.("[data-comment]")) this.later();
  };

  /** Draws once it's known where the lines are now. */
  private later = () => {
    this.frame ||= requestAnimationFrame(() => {
      this.frame = 0;
      this.draw();
    });
  };

  /** The card that stands out: the one being written, else the one under the pointer or with the
   * keyboard's focus. */
  private standsOut(cards: readonly HTMLElement[]) {
    const open = this.writing();
    return (
      cards.find((card) => card.id === `comment-${open}`) ??
      (matchMedia("(hover: hover)").matches
        ? cards.find((card) => card.matches(":hover"))
        : undefined) ??
      cards.find((card) => card.querySelector(":focus-visible"))
    );
  }

  private draw() {
    if (!this.layer || !this.host.contains(this.layer))
      this.layer =
        this.host.querySelector<HTMLElement>(".range-layer") ?? undefined;
    const layer = this.layer;
    const container = layer?.parentElement ?? undefined;
    if (container !== this.watched) {
      this.observer.disconnect();
      // Its size changes with anything that moves a line: a wrapped row, a field that grows.
      if (container) this.observer.observe(container);
      this.watched = container;
    }
    this.unmarkWords();
    const standing = new Map<Row, string>();
    if (!layer || !container) return this.stand(standing);
    // A comment whose lines are gone stands above the rows and cards, not among them.
    const cards = cardsIn(container.closest(".viewer-stage") ?? container);
    const stands = this.standsOut(cards);
    const code = container.matches(".file-lines, .change-files");
    const origin = layer.getBoundingClientRect();
    const drawn: { end: number; lane: number }[] = [];
    let used = 0;
    // In the order of their cards: the later a card comes, the further left its line, so that
    // lines never cross.
    for (const card of cards) {
      const selection = card.dataset.selection
        ? (JSON.parse(card.dataset.selection) as CommentSelection)
        : undefined;
      const first = Number(card.dataset.first),
        last = Number(card.dataset.last);
      // One whose lines are gone has its words in the old ones above it, and no line.
      const old = card.closest(".comment-lost")?.querySelector("pre");
      const on = card.dataset.first ? rowsBetween(container, first, last) : [];
      const words = !selection
        ? []
        : old
          ? wordsInText(old, selection.text)
          : wordsIn(on, selection);
      for (const range of words) {
        // Not both: the dashes would show at the edges of the solid line.
        const highlight = shared()?.[card === stands ? "stands" : "waiting"];
        if (!highlight) continue;
        highlight.add(range);
        this.words.push([highlight, range]);
      }
      // With words of their own marked, the lines get no ground.
      if (card === stands)
        for (const row of on) standing.set(row, words.length ? "words" : "");
      if (!on.length) continue;
      const box = card.getBoundingClientRect();
      const label = (
        card.querySelector("small") ?? card
      ).getBoundingClientRect();
      const top = on[0]!.getBoundingClientRect().top + inset - origin.top;
      const end = label.top + label.height / 2 - origin.top;
      if (end <= top) continue;
      const lane = Math.min(
        lanes - 1,
        1 +
          Math.max(-1, ...drawn.filter((d) => d.end > top).map((d) => d.lane)),
      );
      drawn.push({ end, lane });
      let line = layer.children[used] as HTMLElement | undefined;
      if (!line) layer.append((line = document.createElement("div")));
      used++;
      const thick = card === stands ? width.thick : width.thin;
      // Code starts where the card does; prose may have its card further in, under a list.
      const left =
        (code
          ? box.left - origin.left - step.code * (lane + 1)
          : -step.prose * (lane + 1)) -
        thick / 2;
      const name =
        card === stands ? "range-line range-line--stands" : "range-line";
      if (line.className !== name) line.className = name;
      line.dataset.on = `${first}-${last}`;
      line.style.left = `${left}px`;
      line.style.top = `${top}px`;
      line.style.width = `${box.left - origin.left - left}px`;
      line.style.height = `${end + thick / 2 - top}px`;
    }
    while (layer.children.length > used) layer.lastElementChild!.remove();
    this.stand(standing);
  }

  /** Marks the lines of the comment that stands out, writing only what has changed. */
  private stand(standing: Map<Row, string>) {
    for (const row of this.standing.keys())
      if (!standing.has(row)) row.removeAttribute("data-stands");
    for (const [row, as] of standing)
      if (row.getAttribute("data-stands") !== as)
        row.setAttribute("data-stands", as);
    this.standing = standing;
  }
}
