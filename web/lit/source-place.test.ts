import assert from "node:assert/strict";
import test from "node:test";
import {
  parseMarkdown,
  spansText,
  type MdItem,
  type MdSpan,
} from "./markdown.ts";
import { sourcePlace, type Part } from "./source-place.ts";

/** The parts of a text as one reads them: what stands for each on screen, and its lines. */
function parts(source: string) {
  const lines = source.split("\n");
  const found: (Part & { first: number })[] = [];
  const flat = (spans: readonly MdSpan[]) =>
    spansText(spans).replace(/\s+/g, " ").trim();
  parseMarkdown(source, {
    onPart: (node, from, to, kind) => {
      const n = node as MdItem & { text?: string };
      const code = kind === "Code block";
      found.push({
        first: from,
        shown: code
          ? n.text!
          : kind === "Table row"
            ? (node as MdSpan[][]).map(flat).join(" ").trim()
            : flat(n.spans),
        lines: lines.slice(from - 1, to),
        code,
        cells: kind === "Table row",
      });
    },
  });
  return found;
}

const hard = [
  "Wait [until](https://until.dev/until) until the **un**til, `the` last.",
  "",
  "A soft-wrapped paragraph whose words",
  "go on **over two",
  "lines** of the file.",
  "",
  "- see [the RFC](https://www.rfc-editor.org/rfc/rfc9110) for *the* rest",
  "  - a nested item, the second level",
  "- [x] a task that is done",
  "",
  "| a | until \\| until |",
  "|---|---|",
  "|x|until until|",
  "",
  "> quoted until",
  "> until **more",
  "> until** done",
  "",
  "x ![until](a/until.png) until 2 * 3 * 4 🙂 after the face",
  "",
  "1. ```sh",
  "   code until",
  "     deeper 🙂 still",
  "   ```",
  "",
  "see [api.md](api.md) until",
].join("\n");

// Whatever the markup is, a place that's said is the letter's own: with that letter of the
// source changed, the same one changes on screen.
test("a place in the source that's said is the right one", () => {
  const lines = hard.split("\n");
  let said = 0;
  parts(hard).forEach((part, nth) => {
    for (let at = 0; at < part.shown.length; at++) {
      if (!/[a-z]/.test(part.shown[at]!)) continue;
      const place = sourcePlace(part, at);
      if (!place) continue;
      const [line, character] = place;
      const changed = [...lines];
      const index = part.first - 1 + line;
      const letters = [...changed[index]!];
      assert.equal(letters[character], part.shown[at]);
      letters[character] = "ж";
      changed[index] = letters.join("");
      assert.equal(
        parts(changed.join("\n"))[nth]?.shown,
        `${part.shown.slice(0, at)}ж${part.shown.slice(at + 1)}`,
        `${JSON.stringify(part.shown)} at ${at}`,
      );
      said++;
    }
  });
  assert.ok(said > 200, `only ${said} places were said`);
});

test("places count code points from the line's start, and say nothing where two would do", () => {
  const [first, wrapped] = parts(hard);
  const at = (part: Part, words: string, nth = 0) => {
    let i = part.shown.indexOf(words);
    for (let n = 0; n < nth; n++) i = part.shown.indexOf(words, i + 1);
    return [
      sourcePlace(part, i),
      sourcePlace(part, i + words.length - 1, true),
    ];
  };
  // The address has the word too, so the link's own could be either; the next one couldn't.
  assert.deepEqual(at(first!, "until"), [undefined, undefined]);
  assert.deepEqual(at(first!, "until", 1), [
    [0, 38],
    [0, 43],
  ]);
  // Markup inside the words is no matter: only the ends count.
  assert.deepEqual(at(first!, "until", 2), [
    [0, 50],
    [0, 57],
  ]);
  assert.deepEqual(at(wrapped!, "words go"), [
    [0, 31],
    [1, 2],
  ]);
  const face = parts(hard).find((p) => p.shown.includes("after the face"))!;
  assert.deepEqual(at(face, "after"), [
    [0, 42],
    [0, 47],
  ]);
  const code = parts(hard).find((p) => p.code)!;
  assert.deepEqual(at(code, "still"), [
    [2, 14],
    [2, 19],
  ]);
  // Cells with nothing between them but their `|`.
  const cramped = parts(hard).find((p) => p.shown === "x until until")!;
  assert.deepEqual(at(cramped, "until", 1), [
    [0, 9],
    [0, 14],
  ]);
  const linked = parts(hard).at(-1)!;
  assert.deepEqual(at(linked, "api.md"), [undefined, undefined]);
});
