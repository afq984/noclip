import test from "node:test";
import assert from "node:assert/strict";
import { firstWords } from "./agent-start.ts";

test("a start's name is the message's first words, cleaned as the hub asks", () => {
  const cases: [string, string][] = [
    ["Fix the login redirect", "Fix the login redirect"],
    ["\r\n\n  Fix it\nand the rest", "Fix it"],
    ["\u200b\n\ufeffPasted\ttext\r\nmore", "Pasted text"],
    ["a\u202eb c\u200bd\u0007e", "ab cde"],
    // An emoji keeps its joiners and selectors; one with nothing before it goes.
    ["❤\ufe0f\u200d🔥 👩\u200d💻 review", "❤\ufe0f\u200d🔥 👩\u200d💻 review"],
    ["\u200d\ufe0fgo", "go"],
    ["/home/me/src/web/index.ts", "/home/me/src/web/index.ts"],
    [
      "Fix the build before the release goes out tonight",
      "Fix the build before the release goes out tonight",
    ],
    // All the hub takes is kept: cut between words, or inside one that alone is too long.
    [
      "Fix the build before the release goes out tonight, then write the notes",
      "Fix the build before the release goes out tonight, then write…",
    ],
    [
      "/home/me/d/noclip/web/lit/components/agents/rows/very/long/agent-start.ts",
      "/home/me/d/noclip/web/lit/components/agents/rows/very/long/ag…",
    ],
    // Sixteen emoji are 64 B, too many with the "…"; none is cut in two.
    ["🔥".repeat(30), `${"🔥".repeat(15)}…`],
    ["👩\u200d💻".repeat(20), `${"👩\u200d💻".repeat(5)}…`],
    // Go writes "<" as six bytes.
    ["<".repeat(40), `${"<".repeat(10)}…`],
    // Nothing to see: no name at all.
    [" \u200b\u3164 \u2800 ", ""],
    ["\u0301", ""],
  ];
  for (const [text, name] of cases)
    assert.equal(firstWords(text), name, JSON.stringify(text));
});
