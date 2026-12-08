import assert from "node:assert/strict";
import { test } from "node:test";
import { parseMarkdown, spansText } from "./markdown.ts";
import type { MdBlock, MdSpan } from "./markdown.ts";

const text = (value: string): MdSpan => ({ kind: "text", text: value });
const br: MdSpan = { kind: "break" };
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

test("Markdown with breaks preserves the lines within continued list items", () => {
  assert.deepEqual(parseMarkdown(message, { breaks: true }), [
    paragraph(text("Intro line.")),
    orderedList(1, [text("First item.")]),
    orderedList(2, [
      text("Second item, one line."),
      br,
      text("A line under the second item."),
      br,
      text("(a) a choice"),
      br,
      text("(b) another choice"),
    ]),
    orderedList(3, [text("Third item.")]),
  ]);
});

test("Breaks apply inside paragraphs and quotes when enabled", () => {
  const source = "First line\nSecond line\n\n> Quoted line\n> Another quote";
  assert.deepEqual(parseMarkdown(source), [
    paragraph(text("First line Second line")),
    { kind: "quote", spans: [text("Quoted line Another quote")] },
  ]);
  assert.deepEqual(parseMarkdown(source, { breaks: true }), [
    paragraph(text("First line"), br, text("Second line")),
    { kind: "quote", spans: [text("Quoted line"), br, text("Another quote")] },
  ]);
});

test("Bold and link labels can contain a break", () => {
  const [block] = parseMarkdown(
    "**Bold\nphrase** [linked\nphrase](https://example.test) `inline\ncode`",
    { breaks: true },
  );
  assert.ok(block?.kind === "paragraph");
  assert.deepEqual(block.spans, [
    { kind: "bold", spans: [text("Bold"), br, text("phrase")] },
    text(" "),
    {
      kind: "link",
      href: "https://example.test",
      spans: [text("linked"), br, text("phrase")],
    },
    text(" "),
    { kind: "code", text: "inline code" },
  ]);
  assert.equal(
    spansText(block.spans),
    "Bold\nphrase linked\nphrase inline code",
  );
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
  const source = `1. **Item**\n${line}`;
  assert.deepEqual(parseMarkdown(source), [
    orderedList(1, [text(`**Item** ${line}`)]),
  ]);
  assert.deepEqual(parseMarkdown(source, { breaks: true }), [
    orderedList(1, [text("**Item**"), br, text(line)]),
  ]);
  assert.ok(performance.now() - start < 1000);
});

test("file Markdown caps total table cells before padding rows", () => {
  const width = 100;
  const table = [
    Array(width).fill("x").join("|"),
    Array(width).fill("---").join("|"),
    ...Array(800).fill("x|x"),
  ].join("\n");
  const parsed = parseMarkdown(table + "\n\n" + table, {
    maxTableCells: 20_000,
  });
  const tables = parsed.filter((block) => block.kind === "table");
  assert.equal(tables.length, 2);
  assert.ok(tables.every((table) => table.clipped));
  assert.equal(
    tables.reduce(
      (sum, table) => sum + table.header.length + table.rows.flat().length,
      0,
    ),
    20_000,
  );
});
