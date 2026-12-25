import assert from "node:assert/strict";
import { test } from "node:test";
import {
  placeOf,
  quote,
  tooManyComments,
  toWire,
  type Comment,
} from "./comments.ts";
import type { HubStore } from "./model.ts";

const file = ["a", "b {", "  c", "}", "d {", "  e", "}"];
const comment = (from: number, to: number, of = file): Comment => ({
  id: "1",
  path: "/w/f",
  ...quote(of, from, to),
  seenAt: 1,
  text: "why",
});

test("in the same file a comment stands at its numbers, also on lines that stand twice", () => {
  assert.deepEqual(placeOf(file, comment(4, 4)), { from: 4, to: 4 });
  assert.deepEqual(placeOf(file, comment(7, 7)), { from: 7, to: 7 });
});

test("in a changed file it goes to the one place that has its lines, or nowhere", () => {
  const above = ["new", "new", ...file];
  assert.deepEqual(placeOf(above, comment(2, 3)), { from: 4, to: 5 });
  // There twice: nothing is guessed.
  assert.equal(placeOf(above, comment(4, 4)), undefined);
  // Gone.
  assert.equal(placeOf(["a", "b {", "  x", "}"], comment(2, 3)), undefined);
});

test("a long range is quoted by its first lines, and all of it has to stand", () => {
  const long = Array.from({ length: 30 }, (_, i) => `line ${i + 1}`);
  const c = comment(3, 20, long);
  assert.equal(c.lines.length, 10);
  assert.equal(c.more, 8);
  assert.equal(c.endLine, 20);
  assert.deepEqual(placeOf(["x", ...long], c), { from: 4, to: 21 });
  // A line past the quoted ones has changed.
  const later = long.map((line, i) => (i === 17 ? "other" : line));
  assert.equal(placeOf(later, c), undefined);
});

test("a long line is cut between characters, and keeps no control character but tab", () => {
  const long = [`\ta\u0007b${"x".repeat(495)}😀😀`];
  const [line] = comment(1, 1, long).lines;
  assert.ok(line!.length <= 500);
  assert.ok(line!.startsWith("\tab"));
  assert.ok(line!.endsWith("…"));
  assert.doesNotMatch(line!, /[\ud800-\udbff]…$/);
  assert.deepEqual(placeOf(["", ...long], comment(1, 1, long)), {
    from: 2,
    to: 2,
  });
});

test("what goes on the wire has nothing of the app's own", () => {
  assert.deepEqual(Object.keys(toWire({ ...comment(2, 3), open: true })), [
    "path",
    "line",
    "endLine",
    "lines",
    "seenAt",
    "text",
  ]);
});

test("the limit counts the message's text and each comment's path, lines and words, in bytes", () => {
  const c = comment(1, 1);
  // "é" is two bytes; "/w/f", "a" and "why" are eight.
  const model = (bytes: number, count = 5) =>
    ({ boxSupport: { comments: { bytes, count } } }) as unknown as HubStore;
  assert.equal(tooManyComments(model(10), "é", [c]), false);
  assert.equal(tooManyComments(model(9), "é", [c]), true);
  assert.equal(tooManyComments(model(1000, 1), "", [c, c]), true);
});
