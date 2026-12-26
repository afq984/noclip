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
  items: items.map((spans) => ({ spans })),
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
          { spans: [text("Bullet Lazy line Indented line")] },
          {
            spans: [text("Next bullet")],
            blocks: [{ kind: "code", lang: "txt", text: "code" }],
          },
        ],
      },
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

/** The text of a list's items, with their own blocks behind them. */
const outline = (blocks: MdBlock[]): unknown[] =>
  blocks.map((block) =>
    block.kind === "list"
      ? block.items.map((item) => [
          spansText(item.spans),
          ...(item.blocks ? outline(item.blocks) : []),
        ])
      : block.kind === "code"
        ? { code: block.text }
        : block.kind === "paragraph"
          ? { p: spansText(block.spans) }
          : block.kind,
  );

test("Lists keep their levels", () => {
  assert.deepEqual(
    outline(
      parseMarkdown(
        "- a\n  - b\n    1. c\n    2. d\n  lazy\n  - e\n- f\n1. g\n  - two spaces\n\t- a tab\n2. h",
      ),
    ),
    [
      [["a", [["b", [["c"], ["d lazy"]]], ["e"]]], ["f"]],
      [["g", [["two spaces", [["a tab"]]]]], ["h"]],
    ],
  );
});

test("What's indented under an item belongs to it, without that indentation", () => {
  assert.deepEqual(
    outline(
      parseMarkdown(
        "1. a\n\n   ```\n   x\n     y\n\n   ```\n   After the code.\n\n   More.\n2. b\n\n   | h | i |\n   |---|---|\n   | 1 | 2 |\n\nOutside.",
      ),
    ),
    [
      [
        ["a", { code: "x\n  y\n" }, { p: "After the code." }, { p: "More." }],
        ["b", "table"],
      ],
      { p: "Outside." },
    ],
  );
});

test("Code keeps its own indentation, however its fence stands", () => {
  const flush = [
    "def f():\n    return 1",
    "a:\n  b:\n    c: 1",
    "func f() {\n\treturn\n}",
    "\tx\n\t\ty",
    "",
    "\n  \n",
  ];
  for (const chat of [false, true])
    for (const code of flush) {
      const fenced = `  \`\`\`\n${code}\n  \`\`\``;
      assert.deepEqual(outline(parseMarkdown(fenced, { chat })), [{ code }]);
      assert.deepEqual(outline(parseMarkdown(`1. a\n${fenced}`, { chat })), [
        [["a", { code }]],
      ]);
      assert.deepEqual(
        outline(
          parseMarkdown(
            `- a\n  - b\n${fenced.replaceAll("  ```", "    ```")}`,
            { chat },
          ),
        ),
        [[["a", [["b", { code }]]]]],
      );
    }
  // Indented with its fence, it loses that much and no more.
  assert.deepEqual(
    outline(
      parseMarkdown("- a\n\t```\n\tx\n\t\ty\n\t```\n\n  ```\n   z\n  ```"),
    ),
    [[["a", { code: "x\n\ty" }, { code: " z" }]]],
  );
});

test("Code can start on an item's own line", () => {
  for (const chat of [false, true])
    assert.deepEqual(
      outline(
        parseMarkdown("- ```sh\n  ls\n    -l\n  ```\n- b\n\nAfter.", { chat }),
      ),
      [[["", { code: "ls\n  -l" }], ["b"]], { p: "After." }],
    );
});

test("A definition under a point gives its link the address", () => {
  for (const chat of [false, true])
    for (const indent of ["  ", "    ", "\t\t"]) {
      const [list, ...rest] = parseMarkdown(
        `- a\n  - see [docs][d]\n\n${indent}[d]: http://x.test/\n`,
        { chat },
      );
      assert.ok(list?.kind === "list" && !rest.length);
      const inner = list.items[0]!.blocks![0]!;
      assert.ok(inner.kind === "list");
      assert.deepEqual(inner.items[0]!.spans, [
        text("see "),
        { kind: "link", href: "http://x.test/", spans: [text("docs")] },
      ]);
      assert.ok(!JSON.stringify(list).includes("[d]"));
    }
  // A path can't be opened from here, so it stays readable.
  assert.deepEqual(
    outline(parseMarkdown("- see [docs][d]\n\n    [d]: ./x.md")),
    [[["see [docs][d]", { p: "[d]: ./x.md" }]]],
  );
});

test("A definition no link uses reads as text, but not in a file", () => {
  const lines = "Failed:\n[FAIL]: TestFoo\n[FAIL]: TestBar";
  for (const chat of [false, true])
    assert.deepEqual(parseMarkdown(lines, { chat, breaks: true }), [
      paragraph(
        text("Failed:"),
        br,
        text("[FAIL]: TestFoo"),
        br,
        text("[FAIL]: TestBar"),
      ),
    ]);
  assert.deepEqual(parseMarkdown(lines, { file: true }), [
    paragraph(text("Failed:")),
  ]);

  // Only the definition in use is hidden, and code or brackets in prose don't use one.
  const web = "[a]: http://a.test";
  const link: MdSpan = {
    kind: "link",
    href: "http://a.test",
    spans: [text("a")],
  };
  assert.deepEqual(parseMarkdown(`[a]\n\n${web}\n${web}\n[b]: http://b.test`), [
    paragraph(link),
    paragraph(text("[b]: "), {
      kind: "link",
      href: "http://b.test",
      spans: [text("http://b.test")],
    }),
  ]);
  assert.deepEqual(outline(parseMarkdown("`[a]`\n\n[a]: http")), [
    { p: "[a]" },
    { p: "[a]: http" },
  ]);
  assert.deepEqual(outline(parseMarkdown("2 [FAIL]\n\n[FAIL]: TestFoo")), [
    { p: "2 [FAIL]" },
    { p: "[FAIL]: TestFoo" },
  ]);
  assert.deepEqual(outline(parseMarkdown("[docs][d]\n\n[d]: x.md")), [
    { p: "docs" },
  ]);
});

test("Tasks say whether they're done", () => {
  const [list] = parseMarkdown("- [x] a\n- [ ] b\n- [y] c\n- [ ]");
  assert.ok(list?.kind === "list");
  assert.deepEqual(
    list.items.map((item) => [spansText(item.spans), item.done]),
    [
      ["a", true],
      ["b", false],
      ["[y] c", undefined],
      ["[ ]", undefined],
    ],
  );
});

test("Hostile nesting ends in time", () => {
  const start = process.cpuUsage();
  parseMarkdown(
    Array.from({ length: 5000 }, (_, i) => " ".repeat(i) + "- x").join("\n"),
  );
  parseMarkdown("- ```\n".repeat(20_000));
  parseMarkdown("- a\n\n".repeat(20_000));
  parseMarkdown("- ```\n  ```\n".repeat(20_000));
  parseMarkdown("```\n" + " ".repeat(200_000) + "x\n```");
  parseMarkdown(`- a\n  \`\`\`\n${" ".repeat(1000)}x\n`.repeat(500));
  // The processor's time, not the clock's: a busy machine says nothing of the code.
  const { user, system } = process.cpuUsage(start);
  assert.ok(user + system < 5_000_000);
});

test("each part a comment can go on is told with its source lines", () => {
  const source = [
    "# Title", // 1
    "",
    "One paragraph", // 3
    "over two lines.", // 4
    "",
    "> quoted", // 6
    "",
    "- first", // 8
    "  goes on", // 9
    "- second", // 10
    "",
    "  ```sh", // 12
    "  make", // 13
    "  ```",
    "  - nested", // 15
    "",
    "| a | b |", // 17
    "| - | - |",
    "| 1 | 2 |", // 19
    "| 3 | 4 |", // 20
    "",
    "---",
    "~~~",
    "open to the end", // 24
  ].join("\n");
  const parts: [string, number, number][] = [];
  const blocks = parseMarkdown(source, {
    onPart: (_, from, to, part) => parts.push([part, from, to]),
  });
  assert.deepEqual(parts, [
    ["Heading", 1, 1],
    ["Paragraph", 3, 4],
    ["Paragraph", 6, 6],
    ["List item", 8, 9],
    ["List item", 10, 10],
    ["Code block", 12, 14],
    ["List item", 15, 15],
    ["Table row", 17, 17],
    ["Table row", 19, 19],
    ["Table row", 20, 20],
    ["Code block", 23, 24],
  ]);
  assert.deepEqual(blocks, parseMarkdown(source));
});
