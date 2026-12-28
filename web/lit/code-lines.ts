// How a change's lines stand: number columns as wide as its highest line number, and a long
// line's wrapped rest two characters further in than the line (style.css, `.dl` and
// `.change-line`). Set on the elements: the page's policy allows no style attribute.
import { ref } from "lit/directives/ref.js";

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
