import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The separate Send confirms what is in view (docs/decisions.md, Select, then Send). After a
// choice, and after the hint or the reason field appears, the card scrolls just enough that the
// chosen row is whole between its pinned head and actions: its label, the widening warning and
// the reason field are all what a tap on them would reach.

const sizes = [
  { width: 390, height: 844, hasTouch: true },
  { width: 375, height: 667, hasTouch: true },
  { width: 390, height: 568, hasTouch: true },
  { width: 360, height: 640, hasTouch: true },
  { width: 844, height: 390, hasTouch: true },
  { width: 667, height: 375, hasTouch: true },
  { width: 1280, height: 720, hasTouch: false },
  { width: 1440, height: 900, hasTouch: false },
] as const;

const cards = [
  {
    name: "screen approval",
    path: "/a/devbox/approval?mock=1",
    chosen: "Always approve",
    keycap: "p",
    warning: ".why--widen",
  },
  {
    name: "screen permission",
    path: "/a/devbox/permission?mock=1",
    chosen: "Yes, don't ask again",
    keycap: "2",
    warning: ".why--widen",
  },
  {
    name: "exact approval with a reason",
    path: "/a/devbox/permission?mock=1&scenario=exact-bash",
    chosen: "No",
    keycap: "",
    warning: ".reason",
  },
] as const;

/** Each part of the chosen row is what a tap at its middle reaches. */
async function inView(row: Locator, parts: string[]) {
  for (const part of parts) {
    const target = row.locator(part).first();
    await expect(target).toBeVisible();
    await expect
      .poll(
        () =>
          target.evaluate((el) => {
            const box = el.getBoundingClientRect();
            const hit = document.elementFromPoint(
              box.left + Math.min(box.width / 2, 40),
              box.top + box.height / 2,
            );
            return !!hit && el.closest(".opt")!.contains(hit);
          }),
        { message: `${part} is covered` },
      )
      .toBe(true);
  }
}

const chosenRow = (page: Page) =>
  page
    .locator(
      '.ask-card .opt:has([aria-checked="true"]), .ask-card .opt[aria-checked="true"]',
    )
    .first();

for (const size of sizes)
  for (const card of cards)
    for (const how of ["arrows", "keycap", "pointer"] as const) {
      if (how === "keycap" && !card.keycap) continue;
      test(`${card.name} at ${size.width}x${size.height}, chosen by ${how}: label and warning show`, async ({
        newPage,
      }) => {
        const page = await newPage({
          viewport: { width: size.width, height: size.height },
          hasTouch: size.hasTouch,
        });
        await page.goto(card.path);
        const ask = page.getByTestId("ask-card");
        await expect(ask).toBeVisible();
        await page.evaluate(() => document.fonts.ready);
        const option = ask
          .getByTestId("ask-option")
          .filter({ hasText: card.chosen });
        if (how === "arrows") {
          // The review's path: from the head, Tab to the first option, Right to the next.
          await ask.locator(".ask-head").focus();
          const first = ask.getByTestId("ask-option").first();
          for (let i = 0; i < 6; i++) {
            await page.keyboard.press("Tab");
            if (await first.evaluate((el) => el === document.activeElement))
              break;
          }
          await expect(first).toBeFocused();
          await page.keyboard.press("ArrowRight");
        } else if (how === "keycap") {
          await ask.locator(".ask-head").focus();
          await page.keyboard.press(card.keycap);
        } else if (size.hasTouch) await option.tap();
        else await option.click();
        await expect(option).toHaveAttribute("aria-checked", "true");
        const row = chosenRow(page);
        const parts = [".label", card.warning];
        await inView(row, parts);
        // Enter on it shows the hint, which takes room of its own; the row stays whole.
        await option.focus();
        await page.keyboard.press("Enter");
        await expect(ask.locator(".ask-hint")).toHaveText(
          "Press Send to answer",
        );
        await inView(row, parts);
        // Nothing went out on the way.
        expect(
          await page.evaluate(() => window.__mockHub!.inspect().sends.length),
        ).toBe(0);
      });
    }

// The hint is drawn for a mouse, in the count's place, and only announced on touch. Either way the
// buttons stay apart and Send stays inside the card. That place is between the release button and
// Send, and on a phone's width a line above them.
for (const width of [360, 375, 390, 1280])
  for (const hasTouch of [true, false])
    test(`the hint leaves the actions whole at ${width} px, ${hasTouch ? "touch" : "mouse"}`, async ({
      newPage,
    }) => {
      const page = await newPage({
        viewport: { width, height: 844 },
        hasTouch,
      });
      await page.goto("/a/devbox/question?mock=1&scenario=exact-question");
      const card = page.getByTestId("ask-card");
      await expect(card).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await card.getByRole("checkbox", { name: /Search/ }).check();
      const hugo = card.getByRole("radio", { name: /Hugo/ });
      // The automation scrolls to Hugo at once and may tap where Search was. A finger would have
      // to swipe there; a second tap this soon is a double tap (lit/press-guard.ts).
      await page.waitForTimeout(500);
      await hugo.check();
      // The row of actions as it is before the hint, to compare with.
      const layout = () =>
        card.evaluate((el) => {
          const rect = (selector: string) => {
            const r = el.querySelector(selector)!.getBoundingClientRect();
            return { left: r.left, right: r.right, width: r.width };
          };
          const release = el.querySelector(".ask-release")!;
          return {
            card: el.getBoundingClientRect().right,
            release: rect(".ask-release"),
            spill: release.scrollWidth - release.clientWidth,
            send: rect('[data-testid="ask-send"]'),
          };
        });
      const before = await layout();
      await hugo.press("Enter");
      const hint = card.getByRole("status").filter({ hasText: "Press Send" });
      await expect(hint).toHaveText("Press Send to answer");
      const box = (await hint.boundingBox())!;
      expect(box.width > 1).toBe(!hasTouch);
      const after = await layout();
      // The hint never widens anything: the buttons stay where they were or closer, and the
      // release button's words fit no worse than before.
      expect(after.send.right).toBeLessThanOrEqual(after.card);
      expect(after.spill).toBeLessThanOrEqual(before.spill);
      // The release button's words fit it, at 360 px too.
      expect(after.spill).toBeLessThanOrEqual(1);
      const count = card.locator(".ask-actions .count");
      if (hasTouch) {
        // Announced only: the row is exactly as it was, count and all.
        await expect(count).toBeVisible();
        expect(after).toEqual(before);
      } else {
        // Drawn in the count's place.
        await expect(count).toBeHidden();
        if (width > 430) {
          expect(box.x).toBeGreaterThanOrEqual(after.release.right - 0.5);
          expect(box.x + box.width).toBeLessThanOrEqual(after.send.left + 0.5);
        } else {
          const send = (await card.getByTestId("ask-send").boundingBox())!;
          expect(box.y + box.height).toBeLessThanOrEqual(send.y + 0.5);
          expect(box.x + box.width).toBeLessThanOrEqual(after.card);
        }
      }
    });

// The reason row's radio stands beside its label (the button keeps none of its own box).
for (const size of [
  { width: 390, height: 844, hasTouch: true },
  { width: 1440, height: 900, hasTouch: false },
])
  test(`the chosen "No" radio does not touch its label at ${size.width} px`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: size.width, height: size.height },
      hasTouch: size.hasTouch,
    });
    await page.goto("/a/devbox/permission?mock=1&scenario=exact-bash");
    const card = page.getByTestId("ask-card");
    await card.getByTestId("ask-option").filter({ hasText: "No" }).click();
    const gap = await card
      .locator(".opt-reason-pick")
      .evaluate(
        (el) =>
          el.querySelector(".label")!.getBoundingClientRect().left -
          el.querySelector(".radio")!.getBoundingClientRect().right,
      );
    expect(gap).toBeGreaterThanOrEqual(6);
  });

// Where the row and its warning cannot fit between the pinned edges, the card unpins them; where
// even the whole card is too short, the row shows from its top, where the label is.
test("on a very short screen the chosen row shows from its label", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 667, height: 250 },
    hasTouch: true,
  });
  await page.goto("/a/devbox/approval?mock=1");
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  await card.locator(".ask-head").focus();
  await page.keyboard.press("p");
  await expect(card).toHaveAttribute("data-tight", "true");
  const row = chosenRow(page);
  await inView(row, [".label"]);
});
