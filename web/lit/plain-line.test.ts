import test from "node:test";
import assert from "node:assert/strict";
import type { Agent } from "../shared/protocol.ts";
import { rowSays } from "./boxes.ts";
import { plainLine } from "./plain-line.ts";

test("a row's line has a reply's words, without Markdown's signs", () => {
  for (const [line, words] of [
    ["**Done.** Both tests pass.", "Done. Both tests pass."],
    ["# Add an order key", "Add an order key"],
    ["### Plan", "Plan"],
    ["- the first", "the first"],
    ["* the first", "the first"],
    ["1. Read the file", "Read the file"],
    ["> Note: it's slow", "Note: it's slow"],
    ["> - quoted item", "quoted item"],
    ["Run `bazel test` now", "Run bazel test now"],
    ["See [the plan](https://x.test/a_(b)) first", "See the plan first"],
    ["The fix is in **`orders.go`**.", "The fix is in orders.go."],
    ["I changed `__init__` and `a * b`", "I changed __init__ and a * b"],
    ["__Very important__ here", "Very important here"],
    ["這是**重要**的", "這是重要的"],
    ["看[這裡](https://x.test)", "看這裡"],
    // Cut by the hub, a sign has lost its partner.
    [
      `The first one, **renew while ${"writing ".repeat(12)}`,
      `The first one, renew while ${"writing ".repeat(12)}`,
    ],
    [`**${"續".repeat(62)}`, "續".repeat(62)],
    ["It reads `config.ya", "It reads config.ya"],
    ["See [the plan](https://x.te", "See the plan"],
  ])
    assert.equal(plainLine(line!), words, line!);
});

test("what isn't clearly Markdown stays", () => {
  for (const line of [
    "snake_case and a * b",
    "2 * 3 = 6",
    "2**8 is 256",
    "~/work/__init__.py",
    "__init__ is never called",
    "**/*.go matches them",
    "src/**/x and lib/**/y",
    "#12 is fixed",
    "1995 was the year",
    "-5 is below zero",
    "a > b",
    "args[0] (the path)",
    "handlers[name](req) fails",
    "Pass **kwargs through",
    "f(*args, **kwargs)",
    "\uE0007\uE000",
  ])
    assert.equal(plainLine(line), line);
});

test("a row says a reply's and a plan's words, and a step as it is", () => {
  const says = (more: object) =>
    rowSays({ status: "idle", box: {}, ...more } as Agent, undefined);
  const line = "**Run** `ls`";
  assert.equal(says({ line2: { src: "reply", text: line } }), "Run ls");
  assert.equal(says({ line2: { src: "step", text: line } }), line);
  const questions = (kind: string) => [
    {
      id: "q",
      kind,
      since: 0,
      parts: [{ question: "\n# Add a key\n\n- one" }],
    },
  ];
  assert.equal(
    says({ status: "blocked", questions: questions("plan") }),
    "Add a key",
  );
  assert.equal(
    says({ status: "blocked", questions: questions("ask") }),
    "\n# Add a key\n\n- one",
  );
});
