import type { CommentSelection } from "../shared/protocol.ts";
import { written } from "./code-lines.ts";
import { rowsInRange } from "./line-blocks.ts";
import type { Range as Lines } from "./line-picking.ts";
import { sourcePlace } from "./source-place.ts";

// From what's selected on screen to the lines and characters a comment is kept with, and back. A
// row is what line-picking.ts picks: a line of a file, or in prose a part of it, whose text is
// what one reads there, without the markup. Characters are counted in Unicode code points.

/** How much of a selection is kept: of a longer one the beginning and the end. */
const most = 500,
  head = 300,
  tail = most - head - 1;

/** A row's text, and where on screen each of its characters (UTF-16 units) is. */
type Read = { text: string; at: [Text, number][] };

function read(row: Element): Read {
  const line = row.querySelector(".file-line-text");
  const code = line ?? row.querySelector("pre");
  const root = code ?? row;
  let text = "";
  const at: [Text, number][] = [];
  /** Markup's own spaces and line breaks read as one space, and as none at either end. */
  let space = false;
  // A code block's caption, with its "Copy", is outside its `pre`; numbers and comments are
  // outside the rows.
  const walk = document.createTreeWalker(
    root,
    NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT,
  );
  for (let node = walk.nextNode(); node; node = walk.nextNode()) {
    if (node instanceof Element) {
      // Cells and line breaks part the words as a space does.
      if (!code && node.matches("br, td, th")) space = !!text;
      continue;
    }
    const data = node as Text;
    const source = written(data);
    for (let i = 0; i < data.length; i++) {
      const unit = source[i]!;
      if (!code && /\s/.test(unit)) {
        space = !!text;
        continue;
      }
      if (space) {
        text += " ";
        at.push([data, i]);
        space = false;
      }
      text += unit;
      at.push([data, i]);
    }
  }
  return { text, at };
}

const points = (text: string) => [...text].length;
/** Where the `n`th code point of a text begins. */
const unit = (text: string, n: number) => [...text].slice(0, n).join("").length;

/** A row's part of a selection, in UTF-16 units of its text, without the spaces at its ends. */
function inside(range: Range, { text, at }: Read) {
  const selected = ([node, i]: [Text, number]) =>
    range.comparePoint(node, i) === 0 && range.comparePoint(node, i + 1) === 0;
  let from = 0,
    to = text.length;
  while (from < to && !selected(at[from]!)) from++;
  while (to > from && !selected(at[to - 1]!)) to--;
  while (from < to && /\s/.test(text[from]!)) from++;
  while (to > from && /\s/.test(text[to - 1]!)) to--;
  return from < to ? { from, to } : undefined;
}

/** As the wire takes it: a newline and a tab are its only control characters. */
function kept(text: string) {
  const plain = [...text.replace(/(?![\n\t])\p{Cc}/gu, "")];
  return plain.length <= most
    ? plain.join("")
    : `${plain.slice(0, head).join("")}…${plain.slice(-tail).join("")}`;
}

/** Which of the places in `all` that have `text` is the one at `start`, where there are more. */
function nthOf(all: string, text: string, start: number) {
  const places: number[] = [];
  for (
    let at = all.indexOf(text);
    at >= 0 && places.length < 1000;
    at = all.indexOf(text, at + 1)
  )
    places.push(at);
  const nth = places.indexOf(start) + 1;
  return places.length > 1 && nth ? { nth, of: places.length } : {};
}

type Found = { row: HTMLElement; read: Read; from: number; to: number };

/** Where the first and the last character of a selection in prose stand in the file, counted from
 * its first part's line. */
function inSource(
  file: readonly string[],
  first: Found,
  last: Found,
): CommentSelection["source"] {
  const start = Number(first.row.dataset.from);
  const place = ({ row, read }: Found, at: number, after: boolean) => {
    const from = Number(row.dataset.from),
      to = Number(row.dataset.to ?? from);
    const found = sourcePlace(
      {
        shown: read.text,
        // A byte order mark is no character of the first line.
        lines: file.slice(from - 1, to).map((l) => l.replace(/^\uFEFF/, "")),
        code: !!row.querySelector("pre"),
        cells: row.matches("tr"),
      },
      at,
      after,
    );
    return found && ([from - start + found[0], found[1]] as [number, number]);
  };
  const from = place(first, first.from, false);
  if (!from) return;
  const to = place(last, last.to - 1, true);
  return { from, ...(to ? { to } : {}) };
}

/** What's selected of the rows in `container`: the lines it's on, and the words, where they aren't
 * the whole of those lines. Nothing where no text of theirs is selected. `prose` is the file's
 * lines, where the rows show it as Markdown. */
export function selectionIn(
  container: Element,
  range: Range,
  prose: readonly string[] | undefined,
): (Lines & { selection?: CommentSelection; words: string }) | undefined {
  const shown = !!prose;
  const found: Found[] = [];
  const rows = rowsInRange(container, range);
  for (const row of rows) {
    if (!range.intersectsNode(row)) continue;
    const text = read(row);
    const part = inside(range, text);
    if (part) found.push({ row, read: text, ...part });
  }
  if (!found.length) return;
  const first = found[0]!,
    last = found.at(-1)!;
  const between = rows.slice(
    rows.indexOf(first.row),
    rows.indexOf(last.row) + 1,
  );
  const texts = between.map((row) =>
    row === first.row
      ? first.read.text
      : row === last.row
        ? last.read.text
        : read(row).text,
  );
  const all = texts.join("\n");
  const end = all.length - last.read.text.length + last.to;
  const words = all.slice(first.from, end);
  const lines = {
    from: Number(first.row.dataset.from),
    to: Number(last.row.dataset.to ?? last.row.dataset.from),
  };
  // All of the lines' text is a comment on the lines.
  if (
    !first.read.text.slice(0, first.from).trim() &&
    !last.read.text.slice(last.to).trim()
  )
    return { ...lines, words };
  // What the comment quotes of the lines: it's in that that the places are counted.
  const quoted = shown ? all : texts.slice(0, 10).join("\n");
  const source = prose && inSource(prose, first, last);
  return {
    ...lines,
    words,
    selection: {
      from: points(first.read.text.slice(0, first.from)),
      to: points(last.read.text.slice(0, last.to)),
      text: kept(words),
      ...nthOf(quoted, words, first.from),
      ...(shown ? { shown: true } : {}),
      ...(source ? { source } : {}),
    },
  };
}

/** Whether `text` is still what a comment's selection has. */
function same(text: string, selected: string) {
  const plain = text.replace(/(?![\n\t])\p{Cc}/gu, "");
  if (points(plain) <= most) return plain === selected;
  const all = [...plain];
  return (
    selected === `${all.slice(0, head).join("")}…${all.slice(-tail).join("")}`
  );
}

/** Where on screen the selected words of a comment are, in the rows of its lines: one range in
 * each. Nothing where the text at its places isn't its words any more. */
export function wordsIn(
  rows: readonly Element[],
  selection: CommentSelection,
): Range[] {
  const texts = rows.map(read);
  const first = texts[0],
    last = texts.at(-1);
  if (!first || !last) return [];
  const from = unit(first.text, selection.from),
    to = unit(last.text, selection.to);
  const all = texts.map((r) => r.text).join("\n");
  if (
    !same(all.slice(from, all.length - last.text.length + to), selection.text)
  )
    return [];
  return texts.flatMap((row, i) => {
    const start = i ? 0 : from,
      end = i === texts.length - 1 ? to : row.text.length;
    if (start >= end) return [];
    const range = document.createRange();
    range.setStart(...row.at[start]!);
    const [node, at] = row.at[end - 1]!;
    range.setEnd(node, at + 1);
    return [range];
  });
}

/** The words in a block of old lines, where they are there just once. They may run over several
 * of its elements, as over a mark that turns text (code-lines.ts). */
export function wordsInText(block: Element, selected: string): Range[] {
  const nodes: { node: Text; from: number }[] = [];
  let text = "";
  const walk = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  for (let node = walk.nextNode(); node; node = walk.nextNode()) {
    nodes.push({ node: node as Text, from: text.length });
    text += written(node as Text);
  }
  const at = text.indexOf(selected);
  if (!selected || at < 0 || text.indexOf(selected, at + 1) >= 0) return [];
  /** Where the character at `index` of the whole text is. */
  const place = (index: number): [Text, number] => {
    const { node, from } = nodes.findLast((n) => n.from <= index)!;
    return [node, index - from];
  };
  const range = document.createRange();
  range.setStart(...place(at));
  const [node, last] = place(at + selected.length - 1);
  range.setEnd(node, last + 1);
  return [range];
}
