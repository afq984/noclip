import assert from "node:assert/strict";
import { test } from "node:test";
import { ownBlocks, ownParts } from "./own-words.ts";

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

test("Lines that begin with > and a space, or are >, are quoted", () => {
  assert.equal(ownBlocks("no >quote\n>file\n```\n> code\n```"), undefined);
  assert.deepEqual(ownBlocks("> a\n>\n> b"), [
    { quote: true, text: "> a\n>\n> b" },
  ]);
});

test("One blank line next to a quote isn't drawn", () => {
  const quote = (text: string) => ({ quote: true, text });
  const said = (text: string) => ({ quote: false, text });
  assert.deepEqual(ownBlocks("words\n\n> q\n\nmore"), [
    said("words"),
    "gap",
    quote("> q"),
    "gap",
    said("more"),
  ]);
  // Further ones show, and so does a blank line between words.
  assert.deepEqual(ownBlocks("a\n\nb\n\n\n> q\n\n\nc"), [
    said("a\n\nb\n\n"),
    "gap",
    quote("> q"),
    "gap",
    said("\nc"),
  ]);
  assert.deepEqual(ownBlocks("> q\n\n> r\n\n\n> s\n> t"), [
    quote("> q"),
    "gap",
    quote("> r"),
    "gap",
    said("\n"),
    quote("> s\n> t"),
  ]);
  assert.deepEqual(ownBlocks("> q\nw"), [quote("> q"), said("w")]);
});
