import { defineConfig } from "@playwright/test";
const executablePath = process.env.NOCLIP_CHROMIUM_BIN;
if (!executablePath)
  throw Error("Pinned Chromium is required. Run bazel test //web:acceptance_test.");
const baseURL = process.env.NOCLIP_WEB_URL;
if (!baseURL)
  throw Error("The Bazel acceptance server URL is missing.");
export default defineConfig({
  testDir: "./acceptance",
  fullyParallel: true,
  forbidOnly: true,
  retries: 0,
  workers: 2,
  reporter: [["list"], ["json", { outputFile: "results/acceptance.json" }]],
  use: {
    // Bazel keeps a port-zero server open and supplies its exact URL.
    baseURL,
    browserName: "chromium",
    headless: true,
    viewport: { width: 390, height: 844 },
    // Bazel supplies its checksummed full Chromium instead of a downloaded cache.
    launchOptions: {
      chromiumSandbox: false,
      executablePath,
    },
    trace: "retain-on-failure",
  },
});
