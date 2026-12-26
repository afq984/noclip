// Where text selected in rendered Markdown stands in its source (tasks/line-comments.md, "The
// column"). The parser keeps no places of characters, but what one reads is the source with some
// left out, in the same order. So a part's shown text is fitted into its source lines with every
// character as early as it can be, and as late: where both put a character at one place, there's
// no other it can be at. Elsewhere nothing is said.

/** A line, counted from 0, and a character in it, in code points. */
export type Place = [line: number, character: number];

/** A part of a Markdown file as it's read, and the source lines it is of. */
export type Part = {
  shown: string;
  lines: readonly string[];
  /** A fenced code block, whose fence is its first line. */
  code: boolean;
  /** A table's row, where a space between cells stands for a `|`. */
  cells: boolean;
};

const points = (text: string) => [...text].length;

/** Where the UTF-16 unit `at` of `shown` is in `source`, if that's certain. */
function fit(shown: string, source: string, cells: boolean, at: number) {
  const fits = (read: string, written: string) =>
    read === written ||
    (read === " " && (/\s/.test(written) || (cells && written === "|")));
  let early = -1;
  for (let i = 0; i <= at; i++)
    do early++;
    while (early < source.length && !fits(shown[i]!, source[early]!));
  let late = source.length;
  for (let i = shown.length - 1; i >= at; i--)
    do late--;
    while (late >= 0 && !fits(shown[i]!, source[late]!));
  return early === late && early < source.length ? early : undefined;
}

/** The line and the unit in it of the UTF-16 unit `at` of a part's shown text, if certain. */
function locate({ shown, lines, code, cells }: Part, at: number) {
  if (code) {
    // Line n of the block is line n after the fence, but for the fence's indentation.
    const n = shown.slice(0, at).split("\n").length - 1;
    const read = shown.split("\n")[n]!,
      written = lines[n + 1];
    if (!written?.endsWith(read)) return;
    const column = at - (shown.lastIndexOf("\n", at - 1) + 1);
    return { line: n + 1, unit: written.length - read.length + column };
  }
  const source = lines.join("\n");
  const found = fit(shown, source, cells, at);
  if (found === undefined) return;
  const before = source.slice(0, found).split("\n");
  return { line: before.length - 1, unit: before.at(-1)!.length };
}

/** The place of the character that begins at unit `at`, or with `after` the place after the one
 * that ends there. */
export function sourcePlace(
  part: Part,
  at: number,
  after = false,
): Place | undefined {
  const found = locate(part, at);
  if (!found) return;
  const line = part.lines[found.line]!;
  return [found.line, points(line.slice(0, found.unit + (after ? 1 : 0)))];
}
