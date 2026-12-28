import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

test("Playwright configurations require Bazel's pinned browser", async () => {
  delete process.env.NOCLIP_CHROMIUM_BIN;
  await assert.rejects(
    import("../playwright.config.ts"),
    /Pinned Chromium is required.*\/\/web:acceptance_test/,
  );
  await assert.rejects(
    import("../client/e2e.config.ts"),
    /Pinned Chromium is required.*\/\/web\/client:e2e_test/,
  );
});

test("every browser spec takes its test from browser-test.ts, and is guarded", () => {
  const unguarded =
    /import\s*\{[^}]*\btest\b[^}]*\}\s*from\s*"@playwright\/test"/;
  for (const dir of ["../acceptance/", "../client/"]) {
    const at = new URL(dir, import.meta.url);
    const specs = readdirSync(at).filter((name) => name.endsWith(".spec.ts"));
    assert.ok(specs.length, `no specs in ${dir}`);
    for (const name of specs)
      assert.doesNotMatch(
        readFileSync(new URL(name, at), "utf8"),
        unguarded,
        name,
      );
  }
});
