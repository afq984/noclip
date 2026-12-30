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
  [
    "one question",
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  ],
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
  const card = page.locator('[data-testid="ask-card"]');
  await expect(card).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  const options = card.getByTestId("ask-option");
  const send = card.getByTestId("ask-send");
  const tap = (at: Point) =>
    touch ? page.touchscreen.tap(at.x, at.y) : page.mouse.click(at.x, at.y);
  const sent = () =>
    page.evaluate(() => window.__mockHub!.inspect().sends.length);
  const row = (at: number) =>
    options.nth(at).locator("xpath=ancestor::label[1]");
  const chosen = (at: number) => options.nth(at).isChecked();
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

      // What the rule costs a finger: two neighbours pressed at their shared edge, in quick
      // succession. A mouse hardly drifts, and these points are further apart than it needs.
      test(`at the shared edge of two rows the second ${touch ? "tap waits half a second" : "click counts at once"}`, async ({
        newPage,
      }) => {
        const { page, row, tap, chosen } = await open(newPage, path, touch);
        const a = await box(row(0));
        const b = await box(row(1));
        const x = a.x + 40;
        await tap({ x, y: a.y + a.height - 4 });
        await tap({ x, y: b.y + 4 });
        if (touch) {
          await page.waitForTimeout(100);
          expect(await chosen(1)).toBe(false);
          await page.waitForTimeout(500);
          await tap({ x, y: b.y + 4 });
        }
        await expect.poll(() => chosen(1)).toBe(true);
      });
    });

for (const touch of [true, false])
  test(`two boxes in a row are both checked, by ${touch ? "touch" : "mouse"}`, async ({
    newPage,
  }) => {
    const { row, tap, chosen } = await open(
      newPage,
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question-long",
      touch,
    );
    // The second question on the card takes several.
    await expect(row(3).locator("input[type=checkbox]")).toHaveCount(1);
    // Bring both rows above the pinned actions before the two quick taps.
    await row(3).evaluate((el) => el.scrollIntoView({ block: "center" }));
    await tap(await middle(row(3)));
    await tap(await middle(row(4)));
    await expect.poll(() => chosen(3)).toBe(true);
    await expect.poll(() => chosen(4)).toBe(true);
  });

// A click on the bare card with a field focused starts a wait of a second.
for (const [name, path] of cards)
  test(`a mouse click just over Send with the ${name}'s field focused, then Send, sends`, async ({
    newPage,
  }) => {
    const { card, send, tap, sent } = await open(newPage, path, false);
    const field = card.getByTestId("ask-text");
    await field.fill("Neither");
    const b = await box(send);
    const x = b.x + b.width / 2;
    await expect(field).toBeFocused();
    await tap({ x, y: b.y - 4 });
    await tap({ x, y: b.y + 8 });
    await expect.poll(sent).toBe(1);
  });

// The rows are 34 px apart, and a hand doesn't click each in the same place.
test("three boxes ticked quickly with a mouse are all checked", async ({
  newPage,
}) => {
  const { page, row, tap, chosen } = await open(
    newPage,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question-long",
    false,
  );
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      questions: [
        {
          id: "extras",
          kind: "ask",
          since: 0,
          parts: [
            {
              question: "Which extras?",
              multiple: true,
              options: [
                { label: "Search", description: "A static index" },
                { label: "Dark mode" },
                { label: "Versioned docs" },
              ],
            },
          ],
        },
      ],
    }),
  );
  await expect(page.getByRole("checkbox", { name: /Search/ })).toBeEnabled();
  for (const [at, down] of [
    [0, 44],
    [1, 8],
    [2, 3],
  ] as const) {
    const b = await box(row(at));
    await tap({ x: b.x + 40, y: b.y + down });
  }
  for (const at of [0, 1, 2]) await expect.poll(() => chosen(at)).toBe(true);
});

test("a turn of the wheel between two clicks makes them no pair", async ({
  newPage,
}) => {
  const { page, row, tap, chosen } = await open(newPage, cards[0][1], false);
  const a = await box(row(0));
  const b = await box(row(1));
  const x = a.x + 40;
  // Near enough to be a pair without the wheel, also for a mouse.
  await tap({ x, y: a.y + a.height - 1 });
  await page.mouse.wheel(0, 1);
  await tap({ x, y: b.y + 1 });
  await expect.poll(() => chosen(1)).toBe(true);
});
