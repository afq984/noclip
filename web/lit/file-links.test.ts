import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import type { FilePosition } from "../shared/chat.ts";
import { parseFileTarget, scanFileMarkdown } from "./file-links.ts";

test("shared file link grammar", () => {
  const cases = JSON.parse(
    readFileSync(
      new URL("./testdata/file-links.json", import.meta.url),
      "utf8",
    ),
  ) as {
    body: string;
    links: {
      label: string;
      target: string;
      path?: string;
      position?: FilePosition;
      error?: string;
    }[];
  }[];
  for (const { body, links } of cases) {
    const results = scanFileMarkdown(body).links;
    assert.deepEqual(
      results.map(({ label, target }) => ({ label, target })),
      links.map(({ label, target }) => ({ label, target })),
      body,
    );
    results.forEach(({ target }, i) => {
      const expected = links[i]!;
      assert.deepEqual(
        parseFileTarget(target),
        expected.error
          ? undefined
          : { path: expected.path, position: expected.position ?? {} },
        target,
      );
    });
  }
});

test("hostile Markdown lines stay bounded", () => {
  const start = performance.now();
  const hostile = "[![](".repeat(100_000) + "[ignored](file:/ignored)";
  const bounded = "[![](".repeat(390);
  const result = scanFileMarkdown(
    hostile + "\n" + bounded + "\n[shown](a.txt)",
  );
  assert.deepEqual(
    result.links.map(({ target }) => target),
    ["a.txt"],
  );
  assert.ok(performance.now() - start < 1000);
});

test("only a definition that a link uses is taken out", () => {
  const source =
    "[docs][d] `[c]`\n[d]: a.md\n[d]: b.md\n[c]: c.md\n[FAIL]: TestFoo";
  assert.deepEqual(
    scanFileMarkdown(source).definitions.map(({ start, end }) =>
      source.slice(start, end),
    ),
    ["[d]: a.md"],
  );
});
