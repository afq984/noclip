// How code's lines stand and what's put in them: a change's number columns as wide as its highest
// line number, a long line's wrapped rest two characters further in than the line (style.css,
// `.dl` and `.change-line`), and a line's colours. Set on the elements: the page's policy allows
// no style attribute.
import { Directive, directive, type ElementPart } from "lit/directive.js";
import { nothing } from "lit";
import { ref } from "lit/directives/ref.js";
import type { CodePart } from "./code-colours.ts";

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

/** For a line's text: how far the line is indented, in tabs and in other characters. All of it
 * is set each time: an element may have held another line. */
export function hung(text: string) {
  const space = /^[ \t]*/.exec(text)![0],
    tabs = space.split("\t").length - 1;
  return ref((element) => {
    if (!(element instanceof HTMLElement)) return;
    // Tabs are counted from where the wrapped rest begins: it goes to a tab stop.
    if (tabs) element.style.setProperty("--stop", "var(--tab)");
    else element.style.removeProperty("--stop");
    element.style.setProperty("--tabs", String(tabs));
    element.style.setProperty("--indent", String(space.length - tabs));
  });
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
    element.replaceChildren(
      ...parts.map(({ kind, text }) => {
        if (!kind) return text;
        const span = document.createElement("span");
        span.className = `code-${kind}`;
        span.textContent = text;
        return span;
      }),
    );
    return nothing;
  }
}
export const filled = directive(Filled);
