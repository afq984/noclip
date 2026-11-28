import assert from "node:assert/strict";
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
