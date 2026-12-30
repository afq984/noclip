import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// At a desk, opening an agent puts the cursor in its field (tasks/first-day-ux-2.md, point 2).

const field = (page: Page) => page.getByTestId("composer-input");
const row = (page: Page, agent: string) =>
  page
    .getByTestId("agents-list")
    .locator(`[data-testid=agent-row][data-agent="${agent}"]`)
    .first();
const open = async (page: Page, path = "/?mock=1&scenario=box-host-mixed") => {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
};

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("a click on a row, and on the open one again, sends typing to its field", async ({
    page,
  }) => {
    await open(page);
    await row(page, "box:host/a-2-idle").click();
    await expect(field(page)).toBeFocused();
    await page.keyboard.type("abc");
    await expect(field(page)).toHaveValue("abc");
    await row(page, "box:host/a-2-idle").click();
    await expect(field(page)).toBeFocused();
    await page.keyboard.type("d");
    await expect(field(page)).toHaveValue("abcd");
  });

  test("Alt+arrows walk the agents, the cursor in each one's field", async ({
    page,
  }) => {
    await open(page);
    await page.keyboard.press("Alt+ArrowDown");
    await expect(field(page)).toBeFocused();
    const first = page.url();
    await page.keyboard.press("Alt+ArrowDown");
    await expect.poll(() => page.url()).not.toBe(first);
    await expect(field(page)).toBeFocused();
  });

  test("Enter pressed twice on a row sends no saved draft", async ({
    page,
  }) => {
    await page.clock.install();
    await open(page);
    await row(page, "box:host/a-2-idle").click();
    await page.keyboard.type("Not yet.");
    await row(page, "box:host/a-6-working").click();
    // Back by the keyboard: the second Enter lands in the field.
    await row(page, "box:host/a-2-idle").focus();
    await page.keyboard.press("Enter");
    await expect(field(page)).toBeFocused();
    await page.keyboard.press("Enter");
    await page.keyboard.press("Enter");
    await expect(field(page)).toHaveValue("Not yet.");
    await page.clock.runFor(1100);
    await page.keyboard.press("Enter");
    await expect(field(page)).toHaveValue("");
  });

  test("Ctrl+Enter sends at once, and so does Enter after a walk and a key", async ({
    page,
  }) => {
    await page.clock.install();
    await open(page);
    await row(page, "box:host/a-2-idle").click();
    await page.keyboard.type("Now.");
    await row(page, "box:host/a-2-idle").click();
    await page.keyboard.press("Control+Enter");
    await expect(field(page)).toHaveValue("");
    await row(page, "box:host/a-2-idle").click();
    await page.keyboard.type("Again.");
    await page.keyboard.press("Enter");
    await expect(field(page)).toHaveValue("");
  });

  test("a click focuses the box agent’s field even with a question open", async ({
    page,
  }) => {
    await open(page, "/?mock=1&scenario=box-agent-question");
    await row(page, "box:b-scenario/a-scenario").click();
    await expect(page.getByTestId("conversation")).toBeVisible();
    await expect(page.getByTestId("ask-card")).toBeVisible();
    await expect(field(page)).toBeFocused();
  });

  test("an address opened by itself takes no focus", async ({ page }) => {
    await open(page, "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(field(page)).toBeVisible();
    await expect(field(page)).not.toBeFocused();
  });
});

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("opening an agent brings up no keyboard", async ({ page }) => {
    await open(page);
    await row(page, "box:host/a-2-idle").click();
    await expect(field(page)).toBeVisible();
    await expect(field(page)).not.toBeFocused();
  });
});
