// A file's lines are drawn in blocks, `.line-block`, that the browser passes over while they're
// off screen (style.css): a letter typed for a comment costs the same in a long file as in a
// short one. A block says which lines are in it, `data-start` and `data-stop`, and whether it has
// cards, `data-cards`. What looks for rows or cards goes by the blocks, and not into the others.

/** How many lines a block has. */
export const blockLines = 200;

/** How many rows the lines stand in where those longer than `fit` columns wrap. */
export function wrappedRows(
  lines: readonly string[],
  fit: number,
  tab: number,
) {
  let n = 0;
  for (const line of lines)
    n += Math.max(1, Math.ceil(columns(line, tab) / Math.max(20, fit)));
  return n;
}

/** The blocks under `element`, found without going into them. */
function blocks(element: Element, found: HTMLElement[] = []) {
  for (const child of element.children)
    if (child.classList.contains("line-block"))
      found.push(child as HTMLElement);
    else if (child.childElementCount) blocks(child, found);
  return found;
}

const rows = (element: Element) =>
  element.querySelectorAll<HTMLElement>("[data-from]");

/** The rows under `container` with a line from `from` to `to`, rows being what line-picking.ts
 * picks. Prose, which isn't in blocks, is gone through. */
export function rowsBetween(container: Element, from: number, to: number) {
  const all = blocks(container);
  const near = all.length
    ? all.filter(
        (b) => Number(b.dataset.stop) >= from && Number(b.dataset.start) <= to,
      )
    : [container];
  return near
    .flatMap((b) => [...rows(b)])
    .filter(
      (row) =>
        Number(row.dataset.from) <= to &&
        Number(row.dataset.to ?? row.dataset.from) >= from,
    );
}

/** The rows under `container` that a selection could be in. */
export function rowsInRange(container: Element, range: Range) {
  const all = blocks(container);
  return (
    all.length ? all.filter((b) => range.intersectsNode(b)) : [container]
  ).flatMap((b) => [...rows(b)]);
}

/** The comment cards under `element`, in the order they stand. A block that has none isn't
 * gone into. */
export function cardsIn(element: Element, found: HTMLElement[] = []) {
  for (const child of element.children) {
    if (child.classList.contains("comment")) found.push(child as HTMLElement);
    else if (child.classList.contains("line-block")) {
      if (child.hasAttribute("data-cards"))
        found.push(...child.querySelectorAll<HTMLElement>(".comment"));
    } else if (child.childElementCount) cardsIn(child, found);
  }
  return found;
}

/** Cuts a Markdown text's `blocks` into those that are drawn as one, never after a heading,
 * which stands close to what follows it. None for a text short enough to draw whole. */
export function proseBlocks(blocks: readonly { kind: string }[]) {
  const ends: number[] = [];
  if (blocks.length <= blockParts) return ends;
  for (let end = 0; end < blocks.length;) {
    end = Math.min(blocks.length, end + blockParts);
    while (end < blocks.length && blocks[end - 1]!.kind === "heading") end++;
    ends.push(end);
  }
  return ends;
}
/** How many paragraphs, lists and tables stand in one block. */
const blockParts = 100;

/** The columns a line takes: a tab goes on to the next `tab`th, a wide character takes two. */
export function columns(line: string, tab: number) {
  if (!/[\t\u1100-\u{10ffff}]/u.test(line)) return line.length;
  let n = 0;
  for (const c of line)
    if (c === "\t") n += tab - (n % tab);
    else n += wide.test(c) ? 2 : 1;
  return n;
}
const wide =
  /[\u1100-\u115f\u2e80-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe4f\uff00-\uff60\uffe0-\uffe6\u{1f300}-\u{1faff}\u{20000}-\u{3fffd}]/u;

/** The widest of the lines, which alone says how far the text scrolls sideways while its block
 * is passed over: of those in narrow characters and of those with wide ones, whose width is a
 * guess. */
export function widestLines(lines: readonly string[]) {
  let narrow = "",
    other = "",
    most = 0,
    mostOther = 0;
  for (const line of lines) {
    const n = columns(line, 4);
    if (wide.test(line)) {
      if (n > mostOther) [mostOther, other] = [n, line];
    } else if (n > most) [most, narrow] = [n, line];
  }
  return other ? `${narrow}\n${other}` : narrow;
}
