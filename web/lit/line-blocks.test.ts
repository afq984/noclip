import { test } from "node:test";
import assert from "node:assert/strict";
import { columns, proseBlocks, widestLines } from "./line-blocks.ts";

test("a line's columns count tabs to the next stop, and wide characters twice", () => {
  assert.equal(columns("abc", 4), 3);
  assert.equal(columns("\tab", 4), 6);
  assert.equal(columns("ab\tc", 4), 5);
  assert.equal(columns("漢字ab", 4), 6);
});

test("the widest lines are one of narrow characters and one with wide ones", () => {
  assert.equal(widestLines(["a", "abcdef", "ab"]), "abcdef");
  assert.equal(widestLines(["abcdef", "漢字", "a漢字"]), "abcdef\na漢字");
});

test("a long text is cut into blocks, never after a heading", () => {
  const of = (...headings: number[]) =>
    proseBlocks(
      Array.from({ length: 250 }, (_, i) => ({
        kind: headings.includes(i) ? "heading" : "paragraph",
      })),
    );
  assert.deepEqual(of(), [100, 200, 250]);
  assert.deepEqual(of(99, 100), [102, 202, 250]);
  assert.deepEqual(proseBlocks([{ kind: "paragraph" }]), []);
});
