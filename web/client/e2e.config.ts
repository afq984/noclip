import { defineConfig } from "@playwright/test";
export default defineConfig({
  testDir: ".", testMatch: "noclip.spec.ts", workers: 1, fullyParallel: false,
  timeout: 60_000, forbidOnly: true, retries: 0,
  // Full Chromium's headless mode implements worker badges; headless-shell crashes on BadgeService.
  // Bazel supplies a checksummed full Chromium; npm keeps using its browser cache.
  use: { browserName: "chromium", channel: "chromium", headless: true, launchOptions: { chromiumSandbox: false, ...(process.env.NOCLIP_CHROMIUM_BIN ? { executablePath: process.env.NOCLIP_CHROMIUM_BIN } : {}) } },
});
