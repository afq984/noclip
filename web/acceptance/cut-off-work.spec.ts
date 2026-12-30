import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Agent } from "../shared/protocol.ts";

// Work that was cut off: the hub says so on the agent (`interrupted`) until a turn ends, and the
// list says it on the agent's row and on the closed fold of stopped ones.

test.use({ viewport: { width: 1280, height: 800 } });

async function open(page: Page) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(page.locator("hub-transcript article").first()).toBeAttached();
}
/** What the hub lists of the agent from now on. `undefined` takes a field away. */
const lists = (
  page: Page,
  change: { [K in keyof Agent]?: Agent[K] | undefined },
) =>
  page.evaluate(
    (change) =>
      window.__mockHub!.boxScene("a-2-idle", change as Partial<Agent>),
    change,
  );
/** Its row under Host; one that wants the user stands in Needs you too. */
const row = (page: Page) =>
  page
    .getByTestId("box-group")
    .getByTestId("agent-row")
    .filter({ hasText: "a-2-idle" });
const line = (page: Page) => row(page).locator(".row-line2");
/** A run that ended, as the hub lists it. */
const stopped = {
  status: "unknown",
  driver: { state: "stopped", run: "j-scenario", resume: true },
} as const;

for (const by of ["user", "itself", "noclip"] as const)
  test(`work cut off by ${by} is said in the list until a turn ends`, async ({
    page,
  }) => {
    await open(page);
    // A hub without the field says nothing, and nothing stands in its place.
    await expect(line(page)).not.toContainText("Last task interrupted");

    await lists(page, { interrupted: by });
    await expect(line(page)).toContainText("Last task interrupted");

    // While the next turn is open the line says what the agent does.
    await lists(page, { turn: "t-next", status: "working" });
    await expect(line(page)).not.toContainText("Last task interrupted");

    // That turn has ended, so the hub has taken the field away.
    await lists(page, {
      turn: undefined,
      status: "idle",
      interrupted: undefined,
    });
    await expect(line(page)).not.toContainText("Last task interrupted");
  });

test("one the user stopped in the middle of work says it on its row too", async ({
  page,
}) => {
  await open(page);
  await lists(page, {
    ...stopped,
    driver: { ...stopped.driver, userStopped: true },
    outcome: "unknown",
    interrupted: "user",
  });
  await expect(row(page).locator(".row-state")).toContainText("Stopped");
  await expect(line(page)).toContainText("Last task interrupted");
  // The conversation says it as before, once.
  await expect(page.getByText("Stopped while it was working.")).toHaveCount(1);
});

test("a row that reads Cut off keeps its line", async ({ page }) => {
  await open(page);
  await lists(page, {
    ...stopped,
    driver: { ...stopped.driver, cutOff: "protocol" },
    outcome: "unknown",
    interrupted: "noclip",
  });
  await expect(row(page).locator(".row-state")).toContainText("Cut off");
  await expect(row(page)).not.toContainText("Last task interrupted");
  await expect(
    page.getByTestId("needs-you").locator('[data-agent$="a-2-idle"]'),
  ).toContainText("noclip couldn't read its output");
});

test("the closed fold says how many of its rows were cut off", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const fold = page.locator(".stopped-fold");
  await expect(fold).toHaveText("Stopped · 2");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-4-stopped", { interrupted: "user" }),
  );
  await expect(fold).toHaveText("Stopped · 2 · 1 interrupted");
  // Open, the rows say it themselves.
  await fold.click();
  await expect(fold).toHaveText("Stopped · 2");
  await expect(
    page
      .getByTestId("agent-row")
      .filter({ hasText: "a-4-stopped" })
      .locator(".row-line2"),
  ).toContainText("Last task interrupted");
});
