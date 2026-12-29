import { test } from "node:test";
import assert from "node:assert/strict";
import { changeHunks } from "./change-rows.ts";
import {
  quoteRows,
  quotesRows,
  rowsOfComment,
  sentID,
  takesLineComments,
} from "./change-comments.ts";
import { commentName, commentPlace, removedRange } from "./comments.ts";

// Old lines 36–39 and new ones 36–38: two removed, one added.
const rows = changeHunks({
  path: "orders/handler.go",
  op: "modify",
  added: 1,
  removed: 2,
  hunks: [
    {
      old: [36, 4],
      new: [36, 3],
      lines: [" a", "-b", "-c", "+d", " e"],
    },
  ],
}).flatMap((hunk) => hunk.rows);
const change = { id: "c1", revision: 2 };
const on = (from: number, to: number) => {
  const comment = {
    path: "orders/handler.go",
    text: "",
    seenAt: 0,
    ...quoteRows(rows, { from, to }, change),
  };
  assert.deepEqual(rowsOfComment(rows, comment), { from, to });
  return comment;
};

test("a comment on a diff's lines counts removed ones in the old file, and says so", () => {
  for (const [from, to, line, endLine, marks, name] of [
    [0, 0, 36, undefined, " ", undefined],
    [1, 1, 37, undefined, "-", "Removed line 37"],
    [1, 2, 37, 38, "--", "Removed lines 37–38"],
    [1, 3, 37, 37, "--+", "Removed line 37 to line 37"],
    [0, 2, 36, 38, " --", "Line 36 to removed line 38"],
    [3, 4, 37, 38, "+ ", undefined],
  ] as const) {
    const comment = on(from, to);
    assert.equal(comment.line, line);
    assert.equal(comment.endLine, endLine);
    assert.equal(comment.change.marks, marks);
    assert.equal(removedRange(comment), name);
  }
  assert.equal(commentPlace(on(1, 1)), "handler.go, removed line 37");
  assert.equal(commentPlace(on(3, 4)), "handler.go:37–38");
  assert.equal(commentName(on(0, 0)).place, "36");
});

test("only the first ten lines of a long range are quoted, with their marks", () => {
  const long = changeHunks({
    path: "a",
    op: "add",
    added: 12,
    removed: 0,
    hunks: [
      {
        old: [0, 0],
        new: [1, 12],
        lines: Array.from({ length: 12 }, (_, i) => `+${i}`),
      },
    ],
  }).flatMap((hunk) => hunk.rows);
  const comment = quoteRows(long, { from: 0, to: 11 }, change);
  assert.equal(comment.lines.length, 10);
  assert.equal(comment.change.marks, "++++++++++");
  assert.equal(comment.more, 2);
  assert.equal(comment.endLine, 12);
});

test("a range over two hunks quotes the lines of the first, and counts the rest", () => {
  const two = changeHunks({
    path: "a",
    op: "modify",
    added: 2,
    removed: 0,
    hunks: [
      { old: [1, 1], new: [1, 2], lines: [" a", "+b"] },
      { old: [40, 1], new: [41, 2], lines: [" y", "+z"] },
    ],
  }).flatMap((hunk) => hunk.rows);
  const comment = {
    path: "a",
    text: "",
    seenAt: 0,
    ...quoteRows(two, { from: 1, to: 3 }, change, 2),
  };
  assert.deepEqual(comment.lines, ["b"]);
  assert.equal(comment.more, 2);
  assert.equal(comment.change.marks, "+");
  assert.equal(comment.endLine, 42);
  assert.deepEqual(rowsOfComment(two, comment), { from: 1, to: 3 });
});

test("the same numbers with other words aren't the lines a comment quotes", () => {
  const comment = on(3, 4);
  assert.ok(quotesRows(rows, { from: 3, to: 4 }, comment));
  const other = rows.map((row) => ({ ...row, text: `${row.text}!` }));
  assert.ok(!quotesRows(other, { from: 3, to: 4 }, comment));
});

test("the same words on a removed line and on an added one of one number are two comments", () => {
  const c = (old: boolean) => ({
    path: "a.go",
    line: 32,
    lines: ["x"],
    seenAt: 0,
    text: "Why?",
    change: {
      id: "c1",
      revision: 1,
      marks: old ? "-" : "+",
      ...(old ? { old: true as const } : {}),
    },
  });
  assert.notEqual(sentID(c(true)), sentID(c(false)));
  assert.equal(sentID(c(true)), sentID(c(true)));
});

test("a name the hub would refuse takes no comments", () => {
  assert.equal(takesLineComments("orders/my page é.go"), true);
  assert.equal(takesLineComments("/tmp/after.txt"), true);
  for (const name of ["a\tb", "a\nb", "a\rb", "a\u001bb", "a\u007fb"])
    assert.equal(takesLineComments(name), false, JSON.stringify(name));
});
