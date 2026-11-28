import { defineConfig } from "@playwright/test";

const executablePath = process.env.NOCLIP_CHROMIUM_BIN;
if (!executablePath)
  throw Error("Pinned Chromium is required. Run bazel test //web/client:e2e_test.");

export default defineConfig({
  testDir: ".", testMatch: "noclip.spec.ts", workers: 1, fullyParallel: false,
  timeout: 60_000, forbidOnly: true, retries: 0,
  // Full Chromium's headless mode implements worker badges; headless-shell crashes on BadgeService.
  use: { browserName: "chromium", channel: "chromium", headless: true, launchOptions: { chromiumSandbox: false, executablePath } },
});
