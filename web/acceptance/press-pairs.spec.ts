import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// A second press soon and near after another, on something else, is taken for a double tap
// (web/lit/press-guard.ts). Quick honest presses on neighbouring controls are not.

type Point = { x: number; y: number };
const box = async (target: Locator) => {
  await target.scrollIntoViewIfNeeded();
  return (await target.boundingBox())!;
};
const middle = async (target: Locator): Promise<Point> => {
  const b = await box(target);
  return { x: b.x + b.width / 2, y: b.y + b.height / 2 };
};

const cards = [
  ["exact approval", "/a/devbox/permission?mock=1&scenario=exact-bash"],
  ["one question", "/a/devbox/question?mock=1"],
  ["transcript question", "/a/local/builder?mock=1&scenario=chat"],
] as const;

async function open(
  newPage: (o: object) => Promise<Page>,
  path: string,
  touch: boolean,
) {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: touch,
  });
  await page.goto(path);
  const chat = path.includes("chat");
  const card = page.locator(chat ? ".chat--ask" : '[data-testid="ask-card"]');
  await expect(card).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  const options = card.getByTestId(chat ? "chat-option" : "ask-option");
  const send = card.getByTestId(chat ? "chat-send" : "ask-send");
  const tap = (at: Point) =>
    touch ? page.touchscreen.tap(at.x, at.y) : page.mouse.click(at.x, at.y);
  const sent = () =>
    page.evaluate(
      () =>
        window.__mockHub!.inspect().sends.length +
        document.querySelectorAll(".chat-answer-receipt").length,
    );
  // A row, whatever the test id sits on: the radio's label, or the button that stands for the row.
  const row = (at: number) =>
    options
      .nth(at)
      .locator("xpath=ancestor-or-self::*[self::label or self::button][1]");
  const chosen = (at: number) =>
    options.nth(at).evaluate((el) => {
      const input = el.matches("input") ? el : el.querySelector("input");
      return input
        ? (input as HTMLInputElement).checked
        : el.getAttribute("aria-checked") === "true";
    });
  return { page, card, row, send, tap, sent, chosen };
}

for (const touch of [true, false])
  for (const [name, path] of cards)
    test.describe(`${name} by ${touch ? "touch" : "mouse"}`, () => {
      test("an option and then Send at once sends", async ({ newPage }) => {
        const { row, send, tap, sent } = await open(newPage, path, touch);
        await tap(await middle(row(0)));
        await tap(await middle(send));
        await expect.poll(sent).toBe(1);
      });

      test("a quick change of mind takes the second option", async ({
        newPage,
      }) => {
        const { row, tap, chosen } = await open(newPage, path, touch);
        await tap(await middle(row(0)));
        await tap(await middle(row(1)));
        await expect.poll(() => chosen(1)).toBe(true);
      });

      test("a miss just over Send and then Send at once sends", async ({
        newPage,
      }) => {
        const { row, send, tap, sent } = await open(newPage, path, touch);
        await tap(await middle(row(0)));
        const b = await box(send);
        const x = b.x + b.width / 2;
        await tap({ x, y: b.y - 4 });
        await tap({ x, y: b.y + 6 });
        await expect.poll(sent).toBe(1);
      });

      // What the rule costs: two neighbours pressed at their shared edge, in quick succession.
      test("at the shared edge of two rows the second press waits half a second", async ({
        newPage,
      }) => {
        const { page, row, tap, chosen } = await open(newPage, path, touch);
        const a = await box(row(0));
        const b = await box(row(1));
        const x = a.x + 40;
        await tap({ x, y: a.y + a.height - 4 });
        await tap({ x, y: b.y + 4 });
        await page.waitForTimeout(100);
        expect(await chosen(1)).toBe(false);
        await page.waitForTimeout(500);
        await tap({ x, y: b.y + 4 });
        await expect.poll(() => chosen(1)).toBe(true);
      });
    });

for (const touch of [true, false])
  test(`two boxes in a row are both checked, by ${touch ? "touch" : "mouse"}`, async ({
    newPage,
  }) => {
    const { row, tap, chosen } = await open(
      newPage,
      "/a/devbox/question?mock=1&scenario=exact-question",
      touch,
    );
    // The second question of the held card takes several.
    await expect(row(3).locator("input[type=checkbox]")).toHaveCount(1);
    await tap(await middle(row(3)));
    await tap(await middle(row(4)));
    await expect.poll(() => chosen(3)).toBe(true);
    await expect.poll(() => chosen(4)).toBe(true);
  });

test("a turn of the wheel between two clicks makes them no pair", async ({
  newPage,
}) => {
  const { page, row, tap, chosen } = await open(newPage, cards[1][1], false);
  const a = await box(row(0));
  const b = await box(row(1));
  const x = a.x + 40;
  await tap({ x, y: a.y + a.height - 4 });
  await page.mouse.wheel(0, 1);
  await tap({ x, y: b.y + 4 });
  await expect.poll(() => chosen(1)).toBe(true);
});
