import type { FileDiff } from "../shared/protocol.ts";

// A presented change's diff as the lines it's drawn from (api.md, "Presented changes").

/** A line of a diff. `old` and `new` are its numbers in the two files: a removed line has no new
 * one. `end`: the file it's the last line of doesn't end in a newline. */
export type ChangeRow = {
  mark: " " | "+" | "-";
  old?: number;
  new?: number;
  text: string;
  end?: true;
};
export type ChangeHunk = { head: string; rows: ChangeRow[] };

export function changeHunks(file: FileDiff): ChangeHunk[] {
  const hunks = (file.hunks ?? []).map((hunk) => {
    let [old] = hunk.old,
      [next] = hunk.new;
    const rows = hunk.lines.map((line): ChangeRow => {
      const mark = line[0] === "+" ? "+" : line[0] === "-" ? "-" : " ";
      return {
        mark,
        ...(mark === "+" ? {} : { old: old++ }),
        ...(mark === "-" ? {} : { new: next++ }),
        text: line.slice(1),
      };
    });
    return {
      head: `@@ −${hunk.old.join(",")} +${hunk.new.join(",")} @@`,
      rows,
    };
  });
  const rows = hunks.flatMap((hunk) => hunk.rows);
  for (const [open, side] of [
    [file.oldNoNewline, "old"],
    [file.newNoNewline, "new"],
  ] as const) {
    const last = open && rows.findLast((row) => row[side] !== undefined);
    if (last) last.end = true;
  }
  return hunks;
}

/** What there is to say of a file besides its lines. */
export function changeNotes(file: FileDiff): string[] {
  const mode =
    file.oldMode && file.newMode
      ? [`Mode ${file.oldMode} → ${file.newMode}`]
      : [];
  if (file.binary) return [...mode, "Binary file, not shown."];
  if (file.hunks?.length || mode.length) return mode;
  return [
    file.op === "add" || file.op === "delete"
      ? "Empty file."
      : "No lines changed.",
  ];
}
