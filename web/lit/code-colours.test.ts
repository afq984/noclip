import assert from "node:assert/strict";
import { test } from "node:test";
import { codeLines, codeParts, hunkLines } from "./code-colours.ts";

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

test("A string left open ends in time, however it ends", () => {
  const start = process.cpuUsage();
  // A template full of escaped backticks, over several lines, and a lone "\\" at its end; the
  // same of a double quote where a string may run over lines.
  for (const [quote, name] of [
    ["`", "a.ts"],
    ['"', "a.rs"],
    ['"', "a.sh"],
  ] as const) {
    const line = `\\${quote}`.repeat(400);
    const lines = [quote, ...Array.from({ length: 300 }, () => line), "\\"];
    codeLines(lines, name);
  }
  const { user, system } = process.cpuUsage(start);
  assert.ok(user + system < 2_000_000, `${(user + system) / 1e6} s`);
});

/** Each coloured line of a file: its number, then what's coloured of it. */
const filed = (text: string, name: string) =>
  codeLines(text.split("\n"), name).flatMap((parts, i) => {
    if (!parts) return [];
    assert.equal(parts.map((part) => part.text).join(""), text.split("\n")[i]);
    const kinds = parts.flatMap((part) =>
      part.kind ? [`${part.kind[0]} ${part.text}`] : [],
    );
    return [[i + 1, ...kinds]];
  });

test("A file's comments and strings keep their colour from line to line", () => {
  assert.deepEqual(
    filed("/* one\n\n  two */\nx = `a\nb` // c\nplain", "a/b.test.ts"),
    [
      [1, "c /* one"],
      [3, "c   two */"],
      [4, "s `a"],
      [5, "s b`", "c // c"],
    ],
  );
  assert.deepEqual(filed('echo "a\nif b"\nexit', "run.sh"), [
    [1, 's "a'],
    [2, 's if b"'],
  ]);
  assert.deepEqual(filed('"""\nif\n"""', "a.py"), [
    [1, 's """'],
    [2, "s if"],
    [3, 's """'],
  ]);
  assert.deepEqual(filed("FROM a\n# b", "Dockerfile"), [[2, "c # b"]]);
  // Neither a pattern's "/*" nor an escaped quote opens anything.
  assert.deepEqual(filed("s.replace(/\\/*$/, p)\nif", "a.js"), [[2, "k if"]]);
  assert.deepEqual(filed("echo don\\'t\nexit 'a'", "a.sh"), [[2, "s 'a'"]]);
});

test("A file of an unknown kind stays plain, as does a very long line", () => {
  assert.deepEqual(filed("if a return", "notes.txt"), []);
  assert.deepEqual(filed("if a return", "README"), []);
  assert.deepEqual(filed(`if ${"x".repeat(2_000)}\nif`, "a.ts"), [[2, "k if"]]);
  // What it opens and closes counts for the lines after it.
  const long = "x".repeat(2_100);
  assert.deepEqual(filed(`/* one\n${long} */\nreturn true`, "a.ts"), [
    [1, "c /* one"],
    [3, "k return", "k true"],
  ]);
  assert.deepEqual(filed(`${long} /*\nif\n*/ if`, "a.ts"), [
    [2, "c if"],
    [3, "c */", "k if"],
  ]);
});

test("A hostile file ends in time", () => {
  const start = process.cpuUsage();
  for (const name of ["a.ts", "a.rs", "a.py", "a.sh", "a.yaml", "a.sql"])
    for (const text of [
      '"\\',
      "'\\",
      '\\"',
      "`",
      "/*",
      '"""',
      "if-",
      "if ",
      "#",
    ])
      for (const line of [1_000, Infinity]) {
        const long = text.repeat(1_000_000 / text.length);
        const lines =
          line === Infinity
            ? [long]
            : Array.from({ length: 1_000 }, () =>
                text.repeat(line / text.length),
              );
        codeLines(lines, name);
      }
  const { user, system } = process.cpuUsage(start);
  assert.ok(user + system < 30_000_000, `${(user + system) / 1e6} s`);
});

test("A hunk's two sides are each followed by themselves, and nothing open at its end", () => {
  const rows = (text: string) =>
    text.split("\n").map((line) => ({ mark: line[0]!, text: line.slice(1) }));
  const coloured = (text: string, name: string) =>
    hunkLines(rows(text), name).map((parts) =>
      (parts ?? []).flatMap((part) => (part.kind ? [part.text] : [])),
    );
  // The comment that the old lines open isn't open in the new ones.
  assert.deepEqual(
    coloured("-/* if\n- if */\n+x := 1 // for\n if y {", "a.go"),
    [["/* if"], [" if */"], ["// for"], ["if"]],
  );
  // A hunk that begins inside a docstring: its end opens nothing, and the code after it isn't
  // coloured as a string.
  assert.deepEqual(coloured(' """\n x = "a"\n if x:', "a.py"), [[], [], []]);
  assert.deepEqual(coloured('+a = "b"\n+/* half', "a.ts"), [['"b"'], []]);
  // Nor is the end of a comment that began above coloured as code: its lines begin with "*", or
  // nothing before its "*/" opens one.
  assert.deepEqual(coloured("  * if so, return\n+ */\n+return", "a.ts"), [
    [],
    [],
    ["return"],
  ]);
  assert.deepEqual(coloured(" or if not. */\n x /* for */ y", "a.go"), [
    [],
    ["/* for */"],
  ]);
  // A quote after a "\" closes nothing, and after two it does.
  assert.deepEqual(coloured('+s = "first\n+end \\"', "a.rs"), [[], []]);
  assert.deepEqual(coloured('+s = "first\n+end \\\\"', "a.rs"), [
    ['"first'],
    ['end \\\\"'],
  ]);
  assert.deepEqual(coloured("+s = `a \\`", "a.ts"), [[]]);
  // An entry that holds a line break would put every later line's colours on the wrong one: the
  // whole hunk stays plain.
  assert.deepEqual(
    hunkLines(
      [
        { mark: "+", text: "one\nreturn true" },
        { mark: " ", text: "if x" },
      ],
      "a.ts",
    ),
    [undefined, undefined],
  );
  // A line that says a file ends with no newline is none of its lines.
  assert.deepEqual(
    coloured("-if\n\\ No newline at end of file\n+for", "a.ts"),
    [["if"], [], ["for"]],
  );
});
