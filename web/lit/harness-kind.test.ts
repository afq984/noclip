import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";

test("the Lit client uses capabilities for known harnesses", () => {
  const sources = readdirSync(new URL(".", import.meta.url), {
    recursive: true,
    withFileTypes: true,
  });
  for (const source of sources) {
    if (
      !source.isFile() ||
      !source.name.endsWith(".ts") ||
      source.name.endsWith(".test.ts")
    )
      continue;
    const path = join(source.parentPath, source.name);
    assert.doesNotMatch(
      readFileSync(path, "utf8"),
      /["'`](claude|codex|agy|antigravity)["'`]/i,
      `${source.name} should use a hub-supplied capability or label`,
    );
  }
});
