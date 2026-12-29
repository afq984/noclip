// How code's lines stand and what's put in them: a change's number columns as wide as its highest
// line number, a long line's wrapped rest two characters further in than the line (style.css,
// `.dl`, `.change-line` and `.code-line`), a line's colours, and the marks in it that turn text
// around. Set on the elements: the page's policy allows no style attribute.
import { Directive, directive, type ElementPart } from "lit/directive.js";
import { nothing } from "lit";
import { ref } from "lit/directives/ref.js";
import { guard } from "lit/directives/guard.js";
import { codeParts, type CodePart } from "./code-colours.ts";

/** For what holds the lines: `--digits`, how many the highest line number has. */
export const fitted = (digits: number) =>
  ref((element) => {
    if (element instanceof HTMLElement)
      element.style.setProperty("--digits", `${digits}ch`);
  });

/** How many digits the highest line number under these hunk heads has. */
export const digitsOf = (
  hunks: readonly { old: [number, number]; new: [number, number] }[],
) =>
  String(
    hunks.reduce(
      (highest, { old, new: next }) =>
        Math.max(highest, old[0] + old[1] - 1, next[0] + next[1] - 1),
      0,
    ),
  ).length;

/** Says how far a line is indented, in tabs and in other characters. All of it is set each time:
 * an element may have held another line. */
function hang(element: HTMLElement, text: string) {
  const space = /^[ \t]*/.exec(text)![0],
    tabs = space.split("\t").length - 1;
  // Tabs are counted from where the wrapped rest begins: it goes to a tab stop.
  if (tabs) element.style.setProperty("--stop", "var(--tab)");
  else element.style.removeProperty("--stop");
  element.style.setProperty("--tabs", String(tabs));
  element.style.setProperty("--indent", String(space.length - tabs));
}
/** For a line's text. */
export const hung = (text: string) =>
  ref((element) => {
    if (element instanceof HTMLElement) hang(element, text);
  });

/** Marks that turn the text around them. In code they're shown and not obeyed, or a line could
 * read as something other than what runs. */
const turning = /([\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069])/;

/** How many in one line are named. A line with very many would take the browser minutes to lay
 * out, each being kept apart: there a sign stands in each one's place. */
const namedMost = 500;
const crowded = (line: string) => line.split(turning).length >> 1 > namedMost;

/** Where a crowded line has signs for its marks, the text that's written there. */
const sources = new WeakMap<Text, string>();
/** A text node's words as the source has them, one character for one. What's kept of a
 * selection is read through this. */
export const written = (node: Text) => sources.get(node) ?? node.data;

/** A text with each such mark alone in an element that keeps its effect in, and names it in front.
 * The mark stays in the text, so that selections and copies count as before. In a crowded line
 * it's shown replaced, one character for one. */
function marked(text: string, full: boolean): (string | HTMLElement)[] {
  if (!turning.test(text)) return [text];
  if (full) {
    const shown = document.createTextNode(
        text.replace(new RegExp(turning, "g"), "\ufffd"),
      ),
      span = document.createElement("span");
    span.className = "code-crowded";
    span.append(shown);
    sources.set(shown, text);
    return [span];
  }
  return text.split(turning).flatMap((piece, i): (string | HTMLElement)[] => {
    if (!(i % 2)) return piece ? [piece] : [];
    const span = document.createElement("span");
    span.className = "code-mark";
    span.dataset.mark = `\\u${piece.charCodeAt(0).toString(16).padStart(4, "0")}`;
    span.textContent = piece;
    return [span];
  });
}

/** A line or a block of code where nothing colours it. */
export const shownText = (text: string) =>
  turning.test(text)
    ? guard([text], () =>
        text.split(/(\n)/).flatMap((line) => marked(line, crowded(line))),
      )
    : text;

/** A line's parts as elements and text. */
function coloured(parts: readonly CodePart[]) {
  const full = crowded(parts.map((p) => p.text).join(""));
  return parts.flatMap(({ kind, text }) => {
    if (!kind) return marked(text, full);
    const span = document.createElement("span");
    span.className = `code-${kind}`;
    appendAll(span, marked(text, full));
    return [span];
  });
}

/** `append` takes its nodes as arguments, and a long line of marks has more than a call may. */
function appendAll(element: Element, nodes: readonly (string | Node)[]) {
  for (let i = 0; i < nodes.length; i += 1000)
    element.append(...nodes.slice(i, i + 1000));
}

/** Puts a line's coloured parts into its element, without a template for each: a long file has
 * tens of thousands. Only when they change: a selection or a marked word holds on to the text
 * that's there. */
class Filled extends Directive {
  private parts: readonly CodePart[] | undefined;
  render(_parts: readonly CodePart[]) {
    return nothing;
  }
  update({ element }: ElementPart, [parts]: [readonly CodePart[]]) {
    if (parts === this.parts) return nothing;
    this.parts = parts;
    element.replaceChildren();
    appendAll(element, coloured(parts));
    return nothing;
  }
}
export const filled = directive(Filled);

/** Parts by line. Each line keeps its own line end, so that the text as a whole is unchanged. */
export function byLine(parts: readonly CodePart[]): CodePart[][] {
  const lines: CodePart[][] = [];
  let open = false;
  for (const { kind, text } of parts)
    for (const piece of text.match(/[^\n]*\n|[^\n]+$/g) ?? []) {
      if (!open) lines.push([]);
      lines.at(-1)!.push(kind ? { kind, text: piece } : { text: piece });
      open = !piece.endsWith("\n");
    }
  return lines;
}
const same = (a: readonly CodePart[] | undefined, b: readonly CodePart[]) =>
  a?.length === b.length &&
  b.every(({ kind, text }, i) => a[i]!.kind === kind && a[i]!.text === text);

/** Puts a code block into its element, a line in each child. An answer being written keeps the
 * lines it has: only the last one and the new ones are made. */
class Lined extends Directive {
  private text: string | undefined;
  private lang = "";
  private lines: CodePart[][] = [];
  render(_text: string, _lang: string) {
    return nothing;
  }
  update({ element }: ElementPart, [text, lang]: [string, string]) {
    if (text === this.text && lang === this.lang) return nothing;
    this.text = text;
    this.lang = lang;
    const lines = byLine(codeParts(text, lang));
    lines.forEach((parts, i) => {
      if (same(this.lines[i], parts)) return;
      const line = document.createElement("span");
      line.className = "code-line";
      hang(line, parts.map((p) => p.text).join(""));
      appendAll(line, coloured(parts));
      const old = element.children[i];
      if (old) old.replaceWith(line);
      else element.append(line);
    });
    while (element.children.length > lines.length)
      element.lastElementChild!.remove();
    this.lines = lines;
    return nothing;
  }
}
export const lined = directive(Lined);
