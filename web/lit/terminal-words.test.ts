import assert from "node:assert/strict";
import { test } from "node:test";
import { withWords } from "./terminal-words.ts";

const size = (s: string) => new TextEncoder().encode(s).length;
const words = [
  { by: "user", text: "first question" },
  { by: "agent", text: "first answer" },
  { by: "user", text: "second question" },
] as const;

test("the words go after what's in the field, in the order they were said", () => {
  assert.equal(
    withWords("draft \n", { words: [...words] }),
    "draft\n\nSaid in a terminal meanwhile:\n\nMe: first question\n\nAnswer: first answer\n\nMe: second question",
  );
});

test("what the hub left out is marked", () => {
  assert.ok(
    withWords("", { words: [...words], cut: true }).endsWith("question…"),
  );
});

test("too long for a message: the user's words first, the end left out", () => {
  const long = [
    { by: "user" as const, text: "ask" },
    { by: "agent" as const, text: "é".repeat(20000) },
    { by: "user" as const, text: "and this" },
  ];
  const text = withWords("x".repeat(100), { words: long });
  assert.ok(size(text) <= 16384, String(size(text)));
  assert.ok(size(text) > 16300);
  assert.match(text, /Me: ask\n\nMe: and this\n\nAnswer: é+…$/);
});
