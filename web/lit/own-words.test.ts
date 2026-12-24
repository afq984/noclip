import assert from "node:assert/strict";
import { test } from "node:test";
import { ownParts } from "./own-words.ts";

/** The code found, after checking that nothing typed is lost. */
const code = (text: string) => {
  const parts = ownParts(text);
  assert.equal(
    parts.map((part) => (part.code ? `\`${part.text}\`` : part.text)).join(""),
    text,
  );
  return parts.filter((part) => part.code).map((part) => part.text);
};

test("Only a pair of single backticks on one line is code", () => {
  assert.deepEqual(code("Logs are in `logs/`, `a b` and\n`c`"), [
    "logs/",
    "a b",
    "c",
  ]);
  for (const text of [
    "",
    "it`s one",
    "a `b\nc` d",
    "`` ` ` ``",
    "``a``",
    "**bold** # not\n- a list",
  ])
    assert.deepEqual(code(text), [], text);
});

test("A block between ``` lines stays as typed", () => {
  assert.deepEqual(code("`a`\n```sh\necho `b`\n```\n`c`\n```\n`d`"), [
    "a",
    "c",
  ]);
});

test("Long hostile messages end in time", () => {
  const start = performance.now();
  code("`".repeat(50_000));
  code("` ".repeat(25_000));
  code("`" + " ".repeat(50_000));
  code("`" + "x".repeat(200_000));
  assert.ok(performance.now() - start < 1000);
});
