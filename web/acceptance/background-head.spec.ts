import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What runs in the background, in the conversation's header (tasks/first-day-ux-2.md, choice 3).

const head = (page: Page) =>
  page.getByTestId("conversation").locator("header .meta");
const scene = (page: Page, change: object) =>
  page.evaluate((c) => window.__mockHub!.boxScene("a-scenario", c), change);
const open = async (page: Page) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-background",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
};

test.use({
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  isMobile: true,
});

test("subagents keep it working, with Send; a command doesn't", async ({
  page,
}) => {
  await open(page);
  await expect(head(page)).toContainText("Working· 1 subagent· 1 command");
  await expect(head(page)).not.toContainText("running");
  await expect(page.getByTestId("composer-send")).toBeVisible();
  await expect(page.getByTestId("composer-stop")).toHaveCount(0);
  await scene(page, { background: { commands: 2 } });
  await expect(head(page)).toContainText("Idle· 2 commands running");
  // With a turn open, the subagents stand after its state.
  await scene(page, {
    status: "working",
    turn: "t-2",
    background: { agents: 2 },
  });
  await expect(head(page)).toContainText(/Working[^]*· 2 subagents/);
});

test("the instant with nothing before the next turn shows nothing", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  await scene(page, { background: { agents: 2 } });
  await expect(head(page)).toContainText("Working· 2 subagents");
  await scene(page, { background: undefined });
  await page.clock.runFor(500);
  await expect(head(page)).toContainText("Working· 2 subagents");
  await scene(page, { status: "working", turn: "t-2" });
  await page.clock.runFor(2000);
  await expect(head(page)).toContainText("Working");
  await expect(head(page)).not.toContainText("subagent");
});

test("and where no turn follows, it goes", async ({ page }) => {
  await page.clock.install();
  await open(page);
  await scene(page, { background: undefined });
  await page.clock.runFor(1100);
  await expect(head(page)).toContainText("Idle");
  await expect(head(page)).not.toContainText("subagent");
});

test("on the narrowest phone a count that doesn't fit is cut with …", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await open(page);
  await scene(page, { background: { agents: 1, commands: 2 } });
  await expect(head(page)).toContainText("· 2 commands");
  // Everything that reaches past the line's end is in something that says so.
  await expect
    .poll(() =>
      head(page).evaluate((line) => {
        const end = line.getBoundingClientRect().right;
        return [...line.querySelectorAll(":scope > *")].filter(
          (part) =>
            part.getBoundingClientRect().right > end + 0.5 &&
            getComputedStyle(part).textOverflow !== "ellipsis",
        ).length;
      }),
    )
    .toBe(0);
  expect(
    await head(page)
      .locator(".beside > .counts")
      .evaluate((part) => part.scrollWidth > part.clientWidth),
  ).toBe(true);
  // What fits with the location cut is whole: not a fraction of a pixel of it goes to the location.
  await scene(page, { status: "idle", background: { commands: 2 } });
  await expect(head(page)).toContainText("2 commands running");
  await expect
    .poll(() =>
      head(page)
        .locator(".beside > .counts")
        .evaluate(
          (part) =>
            part.lastElementChild!.getBoundingClientRect().right -
            part.getBoundingClientRect().right,
        ),
    )
    .toBeLessThanOrEqual(0);
});
