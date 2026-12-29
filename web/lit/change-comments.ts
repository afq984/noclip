import type { FileDiff, LineComment } from "../shared/protocol.ts";
import type { ChangeRow } from "./change-rows.ts";
import { cutLine, hashLines, quoted } from "./comments.ts";
import type { Range } from "./line-picking.ts";

// Where a comment on a presented change's lines stands among the rows of a file's diff, the
// first being 0 (api.md, "Presented changes"). A revision never changes, so it stays there.

/** What a sent comment is known by on screen: it has no ID on the wire. */
export const sentID = (c: LineComment) => {
  // A removed line 32 and an added line 32 are two places.
  const at = `${c.line} ${c.change?.old} ${c.endLine} ${c.change?.endOld}`;
  return `sent-${hashLines([c.path, `${c.change?.revision} ${at}`, c.text])}`;
};

/** The path a comment on `file` names: a moved file's new one. */
export const changePath = (file: FileDiff) => file.moveTo ?? file.path;

/** Whether a file of a diff takes comments. One named from the root, as a diff from standard
 * input may have it, is only read: an older hub takes such a name as a file on the computer. */
export const takesLineComments = (path: string) =>
  // The hub refuses a name with a control character, a line break among them.
  !/^\/|[\u0000-\u001f\u007f]/.test(path);

/** A row's line number: a removed line's is in the old file. */
export const lineOf = (row: ChangeRow) =>
  row.mark === "-" ? row.old! : row.new!;

/** What a comment holds of the rows of `range`, and where `change.revision` has them. The rows
 * before `end` follow each other in the file: past a hunk's last, lines are counted, not quoted. */
export function quoteRows(
  rows: readonly ChangeRow[],
  { from, to }: Range,
  change: { id: string; revision: number },
  end = rows.length,
) {
  const range = rows.slice(from, to + 1);
  const first = range[0]!,
    last = range[range.length - 1]!;
  const lines = range.slice(0, Math.min(quoted.lines, end - from));
  const more = range.length - lines.length;
  return {
    line: lineOf(first),
    ...(range.length > 1 ? { endLine: lineOf(last) } : {}),
    lines: lines.map((row) => cutLine(row.text)),
    ...(more > 0 ? { more } : {}),
    change: {
      ...change,
      marks: lines.map((row) => row.mark).join(""),
      ...(first.mark === "-" ? { old: true as const } : {}),
      ...(range.length > 1 && last.mark === "-"
        ? { endOld: true as const }
        : {}),
    },
  };
}

/** Whether `rows` from `from` on are the lines a comment quotes: a diff may have one path twice,
 * with the same numbers. */
export const quotesRows = (
  rows: readonly ChangeRow[],
  { from }: Range,
  c: LineComment,
) =>
  c.lines.every((text, i) => {
    const row = rows[from + i];
    return (
      !!row && row.mark === c.change?.marks[i] && cutLine(row.text) === text
    );
  });

/** The rows that a comment is on, if `rows` are of the revision it was made on. */
export function rowsOfComment(
  rows: readonly ChangeRow[],
  c: LineComment,
): Range | undefined {
  const at = (line: number, old: true | undefined) =>
    rows.findIndex((row) =>
      old
        ? row.mark === "-" && row.old === line
        : row.mark !== "-" && row.new === line,
    );
  const from = at(c.line, c.change?.old);
  const to = c.endLine === undefined ? from : at(c.endLine, c.change?.endOld);
  return from < 0 || to < 0 ? undefined : { from, to };
}
