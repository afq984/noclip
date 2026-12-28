import assert from "node:assert/strict";
import { test } from "node:test";
import type { FileDiff } from "../shared/protocol.ts";
import { changeHunks, changeNotes } from "./change-rows.ts";

const file = (more: Partial<FileDiff>): FileDiff => ({
  path: "a.go",
  op: "modify",
  added: 0,
  removed: 0,
  ...more,
});

test("Lines are numbered in both files, hunk by hunk", () => {
  const hunks = changeHunks(
    file({
      hunks: [
        { old: [3, 2], new: [3, 3], lines: [" a", "-b", "+c", "+d"] },
        { old: [20, 1], new: [21, 1], lines: ["--- x", "+++ y"] },
      ],
    }),
  );
  assert.deepEqual(
    hunks.map((hunk) => hunk.head),
    ["@@ −3,2 +3,3 @@", "@@ −20,1 +21,1 @@"],
  );
  assert.deepEqual(hunks[0]!.rows, [
    { mark: " ", old: 3, new: 3, text: "a" },
    { mark: "-", old: 4, text: "b" },
    { mark: "+", new: 4, text: "c" },
    { mark: "+", new: 5, text: "d" },
  ]);
  // Lines that begin with the marks are lines like any other.
  assert.deepEqual(hunks[1]!.rows, [
    { mark: "-", old: 20, text: "-- x" },
    { mark: "+", new: 21, text: "++ y" },
  ]);
});

test("A missing final newline is said of the last line of its file", () => {
  const ends = (more: Partial<FileDiff>, lines: string[]) =>
    changeHunks(
      file({ hunks: [{ old: [1, 2], new: [1, 2], lines }], ...more }),
    )[0]!.rows.map((row) => !!row.end);
  const lines = [" a", "-b", "+c"];
  assert.deepEqual(ends({ oldNoNewline: true }, lines), [false, true, false]);
  assert.deepEqual(ends({ newNoNewline: true }, lines), [false, false, true]);
  assert.deepEqual(ends({ oldNoNewline: true, newNoNewline: true }, [" a"]), [
    true,
  ]);
  assert.deepEqual(ends({}, lines), [false, false, false]);
});

test("What a file has no lines for is said in words", () => {
  const said = (more: Partial<FileDiff>) => changeNotes(file(more));
  assert.deepEqual(said({ binary: true }), ["Binary file, not shown."]);
  assert.deepEqual(said({ oldMode: "100644", newMode: "100755" }), [
    "Mode 100644 → 100755",
  ]);
  assert.deepEqual(said({ op: "add" }), ["Empty file."]);
  assert.deepEqual(said({ op: "move", moveTo: "b.go" }), ["No lines changed."]);
  assert.deepEqual(
    said({ hunks: [{ old: [1, 1], new: [1, 1], lines: [" a"] }] }),
    [],
  );
});
