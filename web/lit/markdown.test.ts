import assert from "node:assert/strict";
import { test } from "node:test";
import { parseMarkdown } from "./markdown.ts";
import type { MdBlock, MdSpan } from "./markdown.ts";

const text = (value: string): MdSpan => ({ kind: "text", text: value });
const paragraph = (...spans: MdSpan[]): MdBlock => ({
  kind: "paragraph",
  spans,
});
const orderedList = (start: number, ...items: MdSpan[][]): MdBlock => ({
  kind: "list",
  ordered: true,
  start,
  items,
});

const message = `Intro line.

1. First item.

2. Second item, one line.
A line under the second item.
(a) a choice
(b) another choice

3. Third item.`;

test("Markdown reflows continued list items and keeps numbering across blank lines", () => {
  assert.deepEqual(parseMarkdown(message), [
    paragraph(text("Intro line.")),
    orderedList(1, [text("First item.")]),
    orderedList(2, [
      text(
        "Second item, one line. A line under the second item. (a) a choice (b) another choice",
      ),
    ]),
    orderedList(3, [text("Third item.")]),
  ]);
});

test("Ordered lists start at their first marker and accept up to nine digits", () => {
  assert.deepEqual(
    parseMarkdown(
      "004) First\n8. Next\n\nParagraph\n\n0. Zero\n\n999999999. Large\n\n1234567890. Prose",
    ),
    [
      orderedList(4, [text("First")], [text("Next")]),
      paragraph(text("Paragraph")),
      orderedList(0, [text("Zero")]),
      orderedList(999999999, [text("Large")]),
      paragraph(text("1234567890. Prose")),
    ],
  );
});

test("List items take lazy and indented continuations until the next block", () => {
  assert.deepEqual(
    parseMarkdown(
      "- Bullet\nLazy line\n  Indented line\n- Next bullet\n  ```txt\ncode\n  ```\n5. Item\n# Heading",
    ),
    [
      {
        kind: "list",
        ordered: false,
        items: [
          [text("Bullet Lazy line Indented line")],
          [text("Next bullet")],
        ],
      },
      { kind: "code", lang: "txt", text: "code" },
      orderedList(5, [text("Item")]),
      { kind: "heading", level: 1, spans: [text("Heading")] },
    ],
  );
});

test("A reference definition immediately after an item ends the list", () => {
  assert.deepEqual(
    parseMarkdown(
      "4. [Read][ref]\n[ref]: https://example.test\nAfter the definition",
    ),
    [
      orderedList(4, [
        { kind: "link", href: "https://example.test", spans: [text("Read")] },
      ]),
      paragraph(text("After the definition")),
    ],
  );
});

test("A long hostile continuation bypasses inline parsing", () => {
  const line = "**[![[".repeat(30_000);
  const start = performance.now();
  assert.deepEqual(parseMarkdown(`1. **Item**\n${line}`), [
    orderedList(1, [text(`**Item** ${line}`)]),
  ]);
  assert.ok(performance.now() - start < 1000);
});
