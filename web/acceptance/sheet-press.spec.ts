import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// A sheet takes a press at once, but not the further taps of the run that opened it
// (press-guard.ts).

const url = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const stopKeys = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().stopKeys.length);
const middle = async (what: Locator) => {
  const box = (await what.boundingBox())!;
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};

for (const [device, viewport, touch] of [
  ["a phone", { width: 390, height: 844 }, true],
  ["a desk", { width: 1280, height: 800 }, false],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport, hasTouch: touch, isMobile: touch });
    const press = (page: Page, at: { x: number; y: number }) =>
      touch ? page.touchscreen.tap(at.x, at.y) : page.mouse.click(at.x, at.y);
    const more = (page: Page) =>
      page.getByRole("button", { name: "More", exact: true });
    const stopItem = (page: Page) =>
      page.getByRole("button", { name: "Stop agent…" });
    const question = (page: Page) =>
      page.getByRole("dialog", { name: "Stop agent" });
    const answer = (page: Page) =>
      question(page).getByRole("button", { name: "Stop agent" });
    async function openMenu(page: Page) {
      await page.goto(url);
      await expect(page.getByTestId("composer-input")).toBeVisible();
      await press(page, await middle(more(page)));
      await expect(stopItem(page)).toBeVisible();
      await page.waitForTimeout(600);
    }

    test("a press elsewhere counts at once", async ({ page }) => {
      await openMenu(page);
      // At the far end of the row, well away from where the question's button comes.
      const row = (await stopItem(page).boundingBox())!;
      await press(page, {
        x: row.x + row.width - 8,
        y: row.y + row.height / 2,
      });
      await expect(question(page)).toBeVisible();
      await page.waitForTimeout(100);
      await press(page, await middle(answer(page)));
      await expect(question(page)).toHaveCount(0);
      expect(await stopKeys(page)).toBe(1);
    });

    test("a double tap asks and stops nothing", async ({ page }) => {
      // Where the question's button comes: on a phone, over the row that asks for it.
      await openMenu(page);
      await press(page, await middle(stopItem(page)));
      const button = await middle(answer(page));
      await page.keyboard.press("Escape");
      await expect(question(page)).toHaveCount(0);
      await openMenu(page);
      const spot = touch ? button : await middle(stopItem(page));
      expect(
        await page.evaluate(
          ({ x, y }) =>
            document.elementFromPoint(x, y)?.closest("button")?.textContent,
          spot,
        ),
      ).toContain("Stop agent…");
      await press(page, spot);
      await page.waitForTimeout(100);
      await press(page, spot);
      await expect(question(page)).toBeVisible();
      expect(await stopKeys(page)).toBe(0);
      // The refused press started no new wait: the next one counts.
      await page.waitForTimeout(600);
      await press(page, touch ? spot : await middle(answer(page)));
      await expect(question(page)).toHaveCount(0);
      expect(await stopKeys(page)).toBe(1);
    });

    test("a triple tap, however unhurried, stops nothing", async ({ page }) => {
      await openMenu(page);
      await press(page, await middle(stopItem(page)));
      const button = await middle(answer(page));
      await page.keyboard.press("Escape");
      await openMenu(page);
      const spot = touch ? button : await middle(stopItem(page));
      // Each within half a second of the one before, the last well over that after the first.
      for (let tap = 0; tap < 4; tap++) {
        if (tap) await page.waitForTimeout(300);
        await press(page, spot);
      }
      await expect(question(page)).toBeVisible();
      expect(await stopKeys(page)).toBe(0);
      await page.waitForTimeout(600);
      await press(page, touch ? spot : await middle(answer(page)));
      await expect(question(page)).toHaveCount(0);
      expect(await stopKeys(page)).toBe(1);
    });

    test("a double tap on ⋯ leaves its sheet open", async ({ page }) => {
      await page.goto(url);
      await expect(page.getByTestId("composer-input")).toBeVisible();
      const spot = await middle(more(page));
      await press(page, spot);
      await page.waitForTimeout(100);
      await press(page, spot);
      await page.waitForTimeout(100);
      await expect(stopItem(page)).toBeVisible();
      // And a press on what's behind it closes it, once that's no double tap.
      await page.waitForTimeout(500);
      await press(page, spot);
      await expect(stopItem(page)).toHaveCount(0);
    });
  });
