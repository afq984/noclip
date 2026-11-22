import { defineConfig } from "@playwright/test";
// PORT overrides the local test server port (default 4173).
const port = Number(process.env.PORT ?? 4173);
export default defineConfig({
  testDir: "./acceptance",
  fullyParallel: true,
  forbidOnly: true,
  retries: 0,
  workers: 2,
  reporter: [["list"], ["json", { outputFile: "results/acceptance.json" }]],
  use: {
    // Bazel keeps a port-zero server open and supplies its exact URL.
    baseURL: process.env.NOCLIP_WEB_URL ?? `http://127.0.0.1:${port}`,
    browserName: "chromium",
    headless: true,
    viewport: { width: 390, height: 844 },
    // Bazel supplies its checksummed full Chromium instead of a downloaded cache.
    launchOptions: {
      chromiumSandbox: false,
      ...(process.env.NOCLIP_CHROMIUM_BIN
        ? { executablePath: process.env.NOCLIP_CHROMIUM_BIN }
        : {}),
    },
    trace: "retain-on-failure",
  },
  ...(process.env.NOCLIP_WEB_URL
    ? {}
    : {
        webServer: {
          command: "node scripts/server.mjs",
          port,
          reuseExistingServer: false,
        },
      }),
});
