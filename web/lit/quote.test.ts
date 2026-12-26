import assert from "node:assert/strict";
import { test } from "node:test";
import { asQuote, putQuote } from "./quote.ts";

test("A selection's lines are quoted, without spare spaces and blank lines", () => {
  assert.equal(asQuote("one line"), "> one line");
  assert.equal(
    asQuote("\n\n\tfunc a() {  \n\t\treturn\n\n\n\n\t}\n\n"),
    "> \tfunc a() {\n> \t\treturn\n>\n> \t}",
  );
  assert.equal(asQuote("  \n \n"), "");
});

/** The field after a quote goes in, with `|` for the cursor before and after. */
function quote(field: string) {
  const cursor = field.indexOf("|"),
    value = field.replace("|", "");
  const { from, to, insert, caret } = putQuote(value, cursor, "> q");
  const after = value.slice(0, from) + insert + value.slice(to);
  return `${after.slice(0, caret)}|${after.slice(caret)}`;
}

test("A quote goes in at the cursor, on lines of its own", () => {
  for (const [field, want] of [
    // An empty field, and after words.
    ["|", "> q\n|"],
    ["  \n|", "> q\n|"],
    ["words|", "words\n\n> q\n|"],
    ["words |\n\n", "words\n\n> q\n|"],
    // Within words, they're parted there.
    ["some| words", "some\n\n> q\n|\n\nwords"],
    ["|words", "> q\n|\n\nwords"],
    ["one\n|  two", "one\n\n> q\n|\n\n  two"],
    // On an empty line.
    ["one\n|\ntwo", "one\n\n> q\n|\n\ntwo"],
    ["one\n\n|", "one\n\n> q\n|"],
    ["|\ntwo", "> q\n|\n\ntwo"],
    // Within a quote: after it, which stays whole.
    ["> a|\n> b", "> a\n> b\n\n> q\n|"],
    ["> a\n|> b\nw", "> a\n> b\n\n> q\n|\n\nw"],
    ["> |a", "> a\n\n> q\n|"],
    ["> a|\n\nw", "> a\n\n> q\n|\n\nw"],
    // Before its first character is before it.
    ["|> a", "> q\n|\n\n> a"],
    ["w\n|> a", "w\n\n> q\n|\n\n> a"],
    // Under a quote, after the words written there.
    ["> a\nw\n|", "> a\nw\n\n> q\n|"],
    ["> a\n|", "> a\n\n> q\n|"],
    // What's no quote is words.
    ["```\n> a|\n```", "```\n> a\n\n> q\n|\n\n```"],
    ["/compact|", "/compact\n\n> q\n|"],
    ["|/compact", "> q\n|\n\n/compact"],
  ])
    assert.equal(quote(field!), want, JSON.stringify(field));
});
