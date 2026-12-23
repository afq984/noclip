import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The app follows the on-screen keyboard (ux.md section 10, lit/keyboard.ts). No browser here has
// one, so the visual viewport is a stand-in that shrinks as a phone's does: the page keeps its
// size, and the browser may pan the view down it. What a real phone reports isn't shown by this.

const tall = 844;
const keys = 336;
test.use({ viewport: { width: 390, height: tall }, hasTouch: true });

test.beforeEach(({ page }) =>
  page.addInitScript(() => {
    const view = Object.assign(new EventTarget(), {
      covered: 0,
      offsetTop: 0,
      offsetLeft: 0,
      scale: 1,
    });
    Object.defineProperty(view, "height", {
      get: () => innerHeight - view.covered,
    });
    Object.defineProperty(window, "visualViewport", { value: view });
  }),
);

/** The keyboard covers the bottom `covered` px, and the view is panned `top` down the page. */
const keyboard = (page: Page, covered: number, top = 0, scale = 1) =>
  page.evaluate(
    (now) => {
      const view = window.visualViewport!;
      Object.assign(view, now);
      view.dispatchEvent(new Event("resize"));
    },
    { covered, offsetTop: top, scale },
  );

const shell = (page: Page) =>
  page.locator(".app-shell").evaluate((element) => {
    const box = element.getBoundingClientRect();
    return [Math.round(box.top), Math.round(box.height)];
  });

/** All of it is in the part of the page the keyboard leaves, with nothing over its middle. */
async function inSight(part: Locator, top: number, bottom = top + tall - keys) {
  await expect
    .poll(async () => {
      const box = (await part.boundingBox())!;
      return (
        box.y >= top &&
        box.y + box.height <= bottom &&
        (await part.evaluate((element) => {
          const { x, y, width, height } = element.getBoundingClientRect();
          return element.contains(
            document.elementFromPoint(x + width / 2, y + height / 2),
          );
        }))
      );
    })
    .toBe(true);
}

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}

for (const top of [0, 120])
  test(`the composer, Send and a refusal stay above the keyboard, the view panned ${top}`, async ({
    page,
  }) => {
    await open(page, "/a/local/claude?mock=1");
    const field = page.getByTestId("composer-input");
    await field.tap();
    await keyboard(page, keys, top);
    await expect.poll(() => shell(page)).toEqual([top, tall - keys]);
    await field.fill("keep this text");
    await inSight(field, top);
    await inSight(page.getByTestId("composer-send"), top);
    await inSight(page.locator(".conv-pane header").first(), top);
    await page.evaluate(() => window.__mockHub!.stalePrompt());
    // The tap takes the focus to the button, which mustn't move from under it.
    await page.getByTestId("composer-send").tap();
    await expect(page.getByTestId("send-refusal")).toContainText("Not sent");
    await field.tap();
    await keyboard(page, keys, top);
    await inSight(page.getByTestId("send-refusal"), top);

    // The keyboard goes: the whole page again.
    await keyboard(page, 0);
    await expect.poll(() => shell(page)).toEqual([0, tall]);
  });

for (const [what, scenario] of [
  ["one question", ""],
  ["several questions", "&scenario=exact-question"],
] as const)
  test(`a card's answer and its button stay above the keyboard, ${what}`, async ({
    page,
  }) => {
    // A small phone, where the card has the least room.
    await page.setViewportSize({ width: 375, height: 667 });
    await open(page, `/a/devbox/question?mock=1${scenario}`);
    const card = page.getByTestId("ask-card");
    const field = card.getByTestId("ask-text").last();
    await field.tap();
    await keyboard(page, keys);
    // Before anything is typed, which would scroll to the caret by itself.
    await inSight(field, 0, 667 - keys);
    await page.keyboard.type("Neither: keep what we have");
    const answer = card.locator(".ask-actions .btn-primary");
    await inSight(answer, 0, 667 - keys);
    // With several questions, the others are still to be answered.
    if (scenario) return;
    await answer.tap();
    await expect
      .poll(() => page.evaluate(() => window.__mockHub!.inspect().sends.length))
      .toBe(1);
  });

test("a sheet with a field stays above the keyboard", async ({ page }) => {
  await open(page, "/?mock=1");
  await page.getByRole("button", { name: "+ New box" }).tap();
  const dialog = page.getByRole("dialog", { name: "New box" });
  // The sheet takes no press for its first 600 ms.
  await page.waitForTimeout(650);
  const name = dialog.getByRole("textbox").first();
  await name.tap();
  // So much is covered that the sheet has to scroll inside what's left.
  await keyboard(page, 540, 80);
  await inSight(name, 80, 80 + tall - 540);
  await inSight(dialog, 80, 80 + tall - 540);
});

test("only a keyboard moves the app", async ({ page }) => {
  await open(page, "/a/local/claude?mock=1");
  const field = page.getByTestId("composer-input");
  // Nothing is being written in.
  await keyboard(page, keys);
  expect(await shell(page)).toEqual([0, tall]);
  await field.tap();
  // A browser's bar.
  await keyboard(page, 100);
  expect(await shell(page)).toEqual([0, tall]);
  // A view zoomed by the user.
  await keyboard(page, keys, 0, 2);
  expect(await shell(page)).toEqual([0, tall]);
  // A phone that reports the small view after the keyboard has gone.
  await keyboard(page, keys);
  await expect.poll(() => shell(page)).toEqual([0, tall - keys]);
  await field.blur();
  await expect.poll(() => shell(page)).toEqual([0, tall]);
});
