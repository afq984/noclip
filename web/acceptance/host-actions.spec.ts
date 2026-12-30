import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// A host that's stuck has a button under its heading (tasks/app-host-actions.md).

const group = (page: Page) => page.getByTestId("box-group");
const button = (page: Page, name: string) =>
  group(page).getByRole("button", { name, exact: true });
/** Lists the host as `state` says, as the hub would. */
const host = (page: Page, state: object) =>
  page.evaluate(
    (state) =>
      window.__mockHub!.upsert(
        [],
        [
          {
            box: "host",
            label: "Host",
            kind: "host",
            harnesses: ["claude"],
            phase: "running",
            ...state,
          },
        ],
      ),
    state,
  );
async function open(page: Page) {
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(group(page).getByTestId("agent-row").first()).toBeAttached();
}

test("a healthy or stopped host offers nothing", async ({ page }) => {
  await open(page);
  for (const state of [{}, { phase: "stopped" }]) {
    await host(page, state);
    await expect(button(page, "Stop host…")).toHaveCount(0);
    await expect(button(page, "Check again")).toHaveCount(0);
    await expect(page.getByRole("button", { name: /actions/ })).toHaveCount(0);
  }
});

test("Stop host… says what it ends, and stops it", async ({ page }) => {
  await open(page);
  await host(page, { router: "restart" });
  await expect(page.getByRole("button", { name: /actions/ })).toHaveCount(0);
  await button(page, "Stop host…").click();
  const sheet = page.getByRole("dialog");
  await expect(sheet.locator("h2")).toHaveText("Host · Needs a restart");
  await expect(sheet.locator("p")).toHaveText([
    "Ends every host agent. Unfinished work may be lost; files stay.",
    "The host starts again with the next agent or message.",
  ]);
  // The sheet takes no press for its first moment.
  await page.waitForTimeout(700);
  await sheet.getByRole("button", { name: "Stop host" }).click();
  await expect(sheet).toHaveCount(0);
  await expect(group(page).locator(".note--box")).toHaveText("Stopped");
  await expect(button(page, "Stop host…")).toHaveCount(0);
});

test("Stop host… warns of an agent open in a terminal too", async ({
  page,
}) => {
  await open(page);
  await host(page, { router: "restart" });
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", {
      elsewhere: { state: "open", terminal: true, both: true },
    }),
  );
  await button(page, "Stop host…").click();
  await expect(page.getByRole("dialog")).toContainText(
    "Some agents are also open in a terminal. Close it first, or they can forget what they did meanwhile.",
  );
});

test("a closed host says it stays closed", async ({ page }) => {
  await open(page);
  await host(page, { reason: "closed" });
  await button(page, "Stop host…").click();
  await expect(page.getByRole("dialog").locator("p").last()).toHaveText(
    "It stays closed; the hub's log says why.",
  );
});

test("Check again acts at once", async ({ page }) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await host(page, { reason: "check_failed", router: "recovering" });
  await expect(group(page).locator(".box-notice").first()).toHaveText(
    "Couldn't check the host.",
  );
  await button(page, "Check again").click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(group(page).locator(".box-wait")).toHaveText("Checking…");
});
