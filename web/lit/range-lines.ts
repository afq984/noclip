import type { ReactiveController, ReactiveControllerHost } from "lit";

// The line at the left that joins the lines of each comment to its card, and the one comment that
// stands out. A card says which lines it's on, `data-first` and `data-last`; rows are those of
// line-picking.ts. The lines are drawn into an empty `.range-layer` beside the rows and cards.
// Nothing here knows the file view: Changes is to use it too.

/** How far apart lines stand that run beside each other, in code and in prose. */
const step = { code: 5, prose: 4.5 };
/** Room for three beside each other; a fourth shares the outermost. */
const lanes = 3;
/** How wide a line is, and the one of the comment that stands out. */
const width = { thin: 1.5, thick: 3 };
/** How far below the top of its first line a line begins. */
const inset = 3;

type Row = HTMLElement;
const from = (row: Row) => Number(row.dataset.from);
const to = (row: Row) => Number(row.dataset.to ?? row.dataset.from);

/** The rows with a line from `first` to `last`. Rows come in the order of their lines. */
function rowsOf(rows: readonly Row[], first: number, last: number) {
  let low = 0,
    high = rows.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if (to(rows[middle]!) < first) low = middle + 1;
    else high = middle;
  }
  let end = low;
  while (end < rows.length && from(rows[end]!) <= last) end++;
  return rows.slice(low, end);
}

export class RangeLines implements ReactiveController {
  private observer = new ResizeObserver(() => this.draw());
  private watched: Element | undefined;
  private standing: Row[] = [];
  private frame = 0;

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
  }
  hostDisconnected() {
    for (const type of ["pointerover", "pointerout", "focusin", "focusout"])
      this.host.removeEventListener(type, this.moved);
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    this.observer.disconnect();
    this.watched = undefined;
  }
  hostUpdated() {
    this.draw();
  }

  /** The pointer or the focus came to a card, or left one. */
  private moved = (event: Event) => {
    if (!(event.target as Element).closest?.("[data-comment]")) return;
    // Once it's known where they are now.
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
    const layer = this.host.querySelector<HTMLElement>(".range-layer");
    const container = layer?.parentElement ?? undefined;
    if (container !== this.watched) {
      this.observer.disconnect();
      // Its size changes with anything that moves a line: a wrapped row, a field that grows.
      if (container) this.observer.observe(container);
      this.watched = container;
    }
    for (const row of this.standing) row.removeAttribute("data-stands");
    this.standing = [];
    if (!layer || !container) return;
    const cards = [...container.querySelectorAll<HTMLElement>("[data-first]")];
    const rows = cards.length
      ? [...container.querySelectorAll<Row>("[data-from]")]
      : [];
    const stands = this.standsOut(cards);
    const code = container.classList.contains("file-lines");
    const origin = layer.getBoundingClientRect();
    const drawn: { end: number; lane: number }[] = [];
    let used = 0;
    // In the order of their cards: the later a card comes, the further left its line, so that
    // lines never cross.
    for (const card of cards) {
      const first = Number(card.dataset.first),
        last = Number(card.dataset.last);
      const on = rowsOf(rows, first, last);
      if (card === stands) {
        this.standing = on;
        for (const row of on) row.setAttribute("data-stands", "");
      }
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
      line.className =
        card === stands ? "range-line range-line--stands" : "range-line";
      line.dataset.on = `${first}-${last}`;
      line.style.left = `${left}px`;
      line.style.top = `${top}px`;
      line.style.width = `${box.left - origin.left - left}px`;
      line.style.height = `${end + thick / 2 - top}px`;
    }
    while (layer.children.length > used) layer.lastElementChild!.remove();
  }
}
