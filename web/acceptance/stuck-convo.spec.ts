import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// A host or box that's stuck is stopped from the conversation too, in the field's line
// (tasks/first-day-ux-2.md, choice 2).

/** Lists a box as `state` says, as the hub would. */
const listed = (page: Page, box: string, state: object) =>
  page.evaluate(
    ([box, state]) =>
      window.__mockHub!.upsert(
        [],
        [
          {
            box: box as string,
            label: "Host",
            harnesses: ["claude"],
            phase: "running",
            ...(state as object),
          },
        ],
      ),
    [box, state] as const,
  );
const button = (page: Page, name: string) =>
  page.getByTestId("conversation").getByRole("button", { name });
const hint = (page: Page) => page.locator("#composer-hint");

test.use({
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  isMobile: true,
});

test("Stop host… in the conversation opens the sheet and stops it", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(button(page, "Stop host…")).toHaveCount(0);
  await listed(page, "host", { kind: "host", router: "restart" });
  await expect(hint(page)).toContainText("Can't send yet: Host");
  await button(page, "Stop host…").click();
  const sheet = page.getByRole("dialog");
  await expect(sheet).toContainText(
    "The host starts again with the next agent or message.",
  );
  // The sheet takes no press for its first moment.
  await page.waitForTimeout(700);
  await sheet.getByRole("button", { name: "Stop host" }).click();
  await expect(sheet).toHaveCount(0);
  await expect(button(page, "Stop host…")).toHaveCount(0);
});

test("a stuck box has Stop box… in the ended agent's line", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-ended",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
  await expect(button(page, "Stop box…")).toHaveCount(0);
  await listed(page, "b-scenario", { label: "stuck", router: "restart" });
  await expect(page.locator("#composer-hint")).not.toHaveText(
    "Send resumes the agent",
  );
  await button(page, "Stop box…").click();
  await expect(
    page.getByRole("dialog").getByRole("button", { name: "Stop box" }),
  ).toBeVisible();
});

test("a box that still takes messages has no Stop box… there", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-background",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await listed(page, "b-scenario", {
    label: "changed",
    reason: "settings_changed",
  });
  await expect(
    page.getByTestId("conversation").locator("header"),
  ).toContainText("changed");
  await expect(button(page, "Stop box…")).toHaveCount(0);
  await page.getByTestId("composer-input").fill("Go on.");
  await expect(page.getByTestId("composer-send")).toBeEnabled();
});
