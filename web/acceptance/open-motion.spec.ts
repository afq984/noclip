import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What opens moves a little (style.css, `appear` and `rise`), and no press or key goes astray
// meanwhile. The movement is slowed down here, to look into it.

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const phone = {
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  isMobile: true,
  reducedMotion: "no-preference" as const,
};
const desk = {
  viewport: { width: 1106, height: 723 },
  reducedMotion: "no-preference" as const,
};
async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.evaluate(() => {
    document.documentElement.style.setProperty("--dur-in", "2500ms");
    document.documentElement.style.setProperty("--dur-rise", "2500ms");
  });
}
const more = (page: Page) =>
  page.getByRole("button", { name: "More", exact: true });
/** The names of what moves in and on an element now. */
const moving = (page: Page, selector: string) =>
  page
    .locator(selector)
    .first()
    .evaluate((el) =>
      el
        .getAnimations({ subtree: true })
        .flatMap((a) => (a instanceof CSSAnimation ? [a.animationName] : []))
        .sort(),
    );
/** Presses without waiting for the sheet to stand still. */
const tap = async (page: Page, name: string) => {
  const box = (await page
    .getByRole("button", { name, exact: true })
    .boundingBox())!;
  await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
};

test("a phone's sheet takes no press while it rises, and then does", async ({
  newPage,
}) => {
  const page = await newPage(phone);
  await open(page);
  await more(page).tap();
  expect(await moving(page, ".sheet-backdrop")).toEqual(["appear", "rise"]);
  // Longer than the wait after a double tap, so only the movement holds it.
  await page.waitForTimeout(700);
  await tap(page, "Stop agent…");
  await page.touchscreen.tap(195, 40);
  await expect(
    page.getByRole("dialog", { name: "Conversation" }),
  ).toBeVisible();
  await expect(page.getByRole("dialog", { name: "Stop agent" })).toHaveCount(0);
  await expect.poll(() => moving(page, ".sheet-backdrop")).toEqual([]);
  await tap(page, "Stop agent…");
  await expect(page.getByRole("dialog", { name: "Stop agent" })).toBeVisible();
  // One in another's place is there at once.
  expect(await moving(page, ".sheet-backdrop")).toEqual([]);
});

test("what is typed while a sheet opens reaches its field", async ({
  newPage,
}) => {
  const page = await newPage(phone);
  await open(page, "/?mock=1&scenario=box-host-mixed");
  await page.getByRole("button", { name: "New box" }).tap();
  expect(await moving(page, ".sheet-backdrop")).toEqual(["appear", "rise"]);
  const field = page.getByRole("dialog").getByRole("textbox");
  await field.evaluate((el: HTMLElement) => el.focus());
  await page.keyboard.type("docs");
  expect(await moving(page, ".sheet-backdrop")).toEqual(["appear", "rise"]);
  await expect(field).toHaveValue("docs");
});

test("at a desk what opens only fades, and stands where it will stay", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await open(page);
  const place = (selector: string) => page.locator(selector).boundingBox();
  await more(page).click();
  expect(await moving(page, ".sheet-backdrop")).toEqual(["appear"]);
  const sheet = await place(".sheet");
  await expect.poll(() => moving(page, ".sheet-backdrop")).toEqual([]);
  expect(await place(".sheet")).toEqual(sheet);
  await page.keyboard.press("Escape");
  await expect(page.locator(".sheet-backdrop")).toHaveCount(0);

  await page.getByTestId("composer-input").fill("/");
  expect(await moving(page, ".command-menu")).toEqual(["appear"]);
  const menu = await place(".command-menu");
  await expect.poll(() => moving(page, ".command-menu")).toEqual([]);
  expect(await place(".command-menu")).toEqual(menu);
});

test("a tint comes at once", async ({ newPage }) => {
  const page = await newPage(desk);
  await open(page);
  const button = more(page);
  const ground = () =>
    button.evaluate((el) => getComputedStyle(el).backgroundColor);
  const rest = await ground();
  await button.hover();
  const over = await ground();
  expect(over).not.toBe(rest);
  await page.waitForTimeout(100);
  expect(await ground()).toBe(over);
  await expect(button).toHaveCSS("transition-duration", "0s");
});

test("with reduced motion nothing moves", async ({ newPage }) => {
  const page = await newPage({ ...phone, reducedMotion: "reduce" });
  await open(page);
  await more(page).tap();
  expect(await moving(page, ".sheet-backdrop")).toEqual([]);
  await expect(more(page)).toHaveCSS("transition-duration", "0s");
});

test("a question that comes leaves the text above it in its place for one who reads there", async ({
  newPage,
}) => {
  const page = await newPage(phone);
  await open(page, "/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await page.evaluate(() => {
    window.__mockHub!.appendEvents(
      "box:host",
      "claude/a-6-working",
      Array.from({ length: 40 }, (_, i) => ({
        id: `${9000 + i}:0`,
        ts: new Date(1794016800000).toISOString(),
        kind: "text",
        text: `Paragraph ${i}.`,
      })),
    );
  });
  const text = page.getByText("Paragraph 12.", { exact: true });
  await expect(page.getByText("Paragraph 39.")).toBeVisible();
  await page.mouse.move(195, 400);
  await page.mouse.wheel(0, -900);
  await text.scrollIntoViewIfNeeded();
  await page.waitForTimeout(300);
  const before = await text.boundingBox();
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-6-working", {
      status: "blocked",
      questions: [
        {
          id: "q1",
          kind: "ask",
          since: 1794016800000,
          parts: [
            { question: "Which?", options: [{ label: "A" }, { label: "B" }] },
          ],
        },
      ],
    }),
  );
  await expect(page.locator(".ask-card")).toBeVisible();
  expect(await moving(page, ".ask-card")).toEqual(["appear"]);
  expect(await text.boundingBox()).toEqual(before);
});
