import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What runs in the background, in the list (tasks/first-day-ux-2.md, choice 3), and no empty
// second line on a phone (point 5).

const row = (page: Page, name: string) =>
  page
    .getByTestId("box-group")
    .getByTestId("agent-row")
    .filter({ hasText: name });
async function open(page: Page, width: number) {
  await page.setViewportSize({ width, height: 800 });
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const scene = (page: Page, background: object, completionSeq = 0) =>
  page.evaluate(
    ([background, completionSeq]) =>
      window.__mockHub!.boxScene("a-2-idle", {
        status: "idle",
        background: background as object,
        completionSeq: completionSeq as number,
      }),
    [background, completionSeq] as const,
  );

test("subagents keep it working; a command doesn't", async ({ page }) => {
  await open(page, 390);
  const idle = row(page, "a-2-idle");
  await scene(page, { agents: 2, commands: 1 }, 1);
  await expect(idle.locator(".row-state")).toContainText("Working");
  await expect(idle.locator(".mark")).toHaveClass(/mark--working/);
  await expect(idle.locator(".row-line2")).toContainText("2 subagents");
  await scene(page, { commands: 1 }, 1);
  await expect(idle.locator(".row-state")).toContainText("Done");
  await expect(idle.locator(".row-line2")).toContainText("1 command running");
});

test("a row with nothing to say is one line on a phone", async ({ page }) => {
  await open(page, 390);
  const idle = row(page, "a-2-idle");
  await expect(idle.locator(".row-line2")).toBeHidden();
  await expect(idle).toHaveAccessibleName(/^a-2-idle Idle · \S+$/);
  await scene(page, { commands: 2 });
  await expect(idle.locator(".row-line2")).toHaveText(/2 commands running/);
  await expect(idle.locator(".row-line2")).toBeVisible();
});

test("the narrow list at a desk says the state on line two", async ({
  page,
}) => {
  await open(page, 1280);
  await expect(row(page, "a-2-idle").locator(".row-line2")).toBeVisible();
  await expect(row(page, "a-2-idle").locator(".row-line2")).toHaveText("Idle");
});
