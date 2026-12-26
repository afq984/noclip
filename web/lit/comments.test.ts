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
  assert.deepEqual(
    Object.keys(toWire({ ...comment(2, 3), open: true }, true)),
    ["path", "line", "endLine", "lines", "seenAt", "text"],
  );
});

test("a comment goes without the control characters pasted into it, but for new lines", () => {
  const pasted = {
    ...comment(2, 3),
    text: "why\u0001\u001b[2J\r\nnot\ttabbed\u007f",
  };
  assert.equal(toWire(pasted, true).text, "why[2J\nnot\ttabbed");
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

test("a file is gone through once, however often its comments are placed", () => {
  let reads = 0;
  const changed = new Proxy(["new", ...file], {
    get(lines, key) {
      if (typeof key === "string" && /^\d+$/.test(key)) reads++;
      return Reflect.get(lines, key) as unknown;
    },
  });
  const comments = [comment(2, 3), comment(4, 4)];
  const places = () => comments.map((c) => placeOf(changed, c));
  const first = places();
  assert.deepEqual(first, [{ from: 3, to: 4 }, undefined]);
  const once = reads;
  assert.ok(once > 0);
  assert.deepEqual(places(), first);
  assert.equal(reads, once);
});

test("selected text goes as it is to a hub that takes it, else at the head of the comment", () => {
  const selection = { from: 0, to: 1, text: "b {" };
  const c = { ...comment(2, 2), selection };
  assert.deepEqual(toWire(c, true).selection, selection);
  const old = toWire(c, false);
  assert.equal(old.text, 'On "b {": why');
  assert.equal("selection" in old, false);
});

test("selected text counts towards what a message takes", () => {
  const c = {
    ...comment(2, 2),
    selection: { from: 0, to: 9, text: "x".repeat(9) },
  };
  const without = "/w/f".length + "b {".length + "why".length;
  const over = (bytes: number, selection: boolean) =>
    tooManyComments(
      {
        boxSupport: { comments: { bytes, count: 30, selection } },
      } as HubStore,
      "",
      [c],
    );
  assert.equal(over(without + 9, true), false);
  assert.equal(over(without + 8, true), true);
  // Written into the comment for a hub that takes none, with what's around it.
  const prefix = `On "${c.selection.text}": `.length;
  assert.equal(over(without + prefix, false), false);
  assert.equal(over(without + prefix - 1, false), true);
});
