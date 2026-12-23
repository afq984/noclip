import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// At a desk, opening an agent puts the cursor in its field (tasks/first-day-ux-2.md, point 2).

const field = (page: Page) => page.getByTestId("composer-input");
const row = (page: Page, agent: string) =>
  page
    .getByTestId("agents-list")
    .locator(`[data-testid=agent-row][data-agent="${agent}"]`)
    .first();
const open = async (page: Page, path = "/?mock=1&scenario=chat") => {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
};

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("a click on a row, and on the open one again, sends typing to its field", async ({
    page,
  }) => {
    await open(page);
    await row(page, "local/builder").click();
    await expect(field(page)).toBeFocused();
    await page.keyboard.type("abc");
    await expect(field(page)).toHaveValue("abc");
    await row(page, "local/builder").click();
    await expect(field(page)).toBeFocused();
    await page.keyboard.type("d");
    await expect(field(page)).toHaveValue("abcd");
  });

  test("Alt+arrows walk the agents, the cursor in each one's field", async ({
    page,
  }) => {
    await open(page, "/?mock=1&scenario=box-host");
    await page.keyboard.press("Alt+ArrowDown");
    await expect(field(page)).toBeFocused();
    const first = page.url();
    await page.keyboard.press("Alt+ArrowDown");
    await expect.poll(() => page.url()).not.toBe(first);
    await expect(field(page)).toBeFocused();
  });

  test("a card to answer keeps the keys", async ({ page }) => {
    await open(page, "/?mock=1");
    await row(page, "devbox/permission").click();
    await expect(page.getByTestId("conversation")).toBeVisible();
    await expect(page.getByTestId("ask-card")).toBeVisible();
    await expect(field(page)).not.toBeFocused();
  });

  test("an address opened by itself takes no focus", async ({ page }) => {
    await open(page, "/a/local/builder?mock=1&scenario=chat");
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
    await row(page, "local/builder").click();
    await expect(field(page)).toBeVisible();
    await expect(field(page)).not.toBeFocused();
  });
});
