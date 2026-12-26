import assert from "node:assert/strict";
import { test } from "node:test";
import { codeParts } from "./code-colours.ts";

/** The coloured parts, each with the first letter of its kind. */
const found = (text: string, lang: string) => {
  const parts = codeParts(text, lang);
  assert.equal(parts.map((part) => part.text).join(""), text);
  return parts.flatMap((part) =>
    part.kind ? [`${part.kind[0]} ${part.text}`] : [],
  );
};

test("Comments, strings and keywords are told apart", () => {
  assert.deepEqual(
    found(
      `const a = "if // no"; // it's a "comment"\nreturn x.default + "https://a.test"; /* open\nif`,
      "ts",
    ),
    [
      "k const",
      `s "if // no"`,
      `c // it's a "comment"`,
      "k return",
      `s "https://a.test"`,
      "c /* open\nif",
    ],
  );
  assert.deepEqual(
    found("for i in $(seq 3); do echo '#1' a#b; done # end", "sh"),
    ["k for", "k in", "k do", "s '#1'", "k done", "c # end"],
  );
  assert.deepEqual(found("fn f<'a>(x: &'a str) -> char { 'x' }", "rust"), [
    "k fn",
    "s 'x'",
  ]);
  assert.deepEqual(found("url: http://a.test # why\non: true", "yaml"), [
    "c # why",
    "k true",
  ]);
  assert.deepEqual(found("SELECT 'a' from t -- b", "SQL"), [
    "k SELECT",
    "s 'a'",
    "k from",
    "c -- b",
  ]);
});

test("Unknown languages and very long code stay as they are", () => {
  assert.deepEqual(codeParts("if (a) return", ""), [{ text: "if (a) return" }]);
  assert.equal(codeParts("if ".repeat(10_000), "ts").length, 1);
});

test("Code that is still being written loses nothing", () => {
  const code =
    "/* a */ const b = `c ${d}\n`; // e\n'f\\'' \"\"\" # g\n<'h> -- i\nif x then \u{1f600} 'j";
  for (const lang of ["ts", "rust", "py", "sh", "yaml", "sql", "other"])
    for (let end = 0; end <= code.length; end++)
      found(code.slice(0, end), lang);
});

test("Hostile code ends in time", () => {
  const start = process.cpuUsage();
  for (const lang of ["ts", "rust", "python", "sh", "yaml", "sql"])
    for (const text of ['"\\', "'\\", "`", "/*", '"""', "if-", "#"])
      codeParts(text.repeat(20_000 / text.length), lang);
  // The processor's time, not the clock's: a busy machine says nothing of the code.
  const { user, system } = process.cpuUsage(start);
  assert.ok(user + system < 5_000_000);
});
