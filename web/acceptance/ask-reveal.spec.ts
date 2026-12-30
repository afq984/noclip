import { test, expect } from "../shared/browser-test.ts";
// The hint is drawn for a mouse, in the count's place, and only announced on touch. Either way the
for (const width of [360, 375, 390, 1280])
  for (const hasTouch of [true, false])
    test(`the hint leaves the actions whole at ${width} px, ${hasTouch ? "touch" : "mouse"}`, async ({
      newPage,
    }) => {
      const page = await newPage({
        viewport: { width, height: 844 },
        hasTouch,
      });
      await page.goto(
        "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question-long",
      );
      const card = page.getByTestId("ask-card");
      await expect(card).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await card.getByRole("checkbox", { name: /Light/ }).check();
      const docusaurus = card.getByRole("radio", { name: /Docusaurus/ });
      // The automation scrolls to Docusaurus at once and may tap where Light was. A finger would have
      // to swipe there; a second tap this soon is a double tap (lit/press-guard.ts).
      await page.waitForTimeout(500);
      await docusaurus.check();
      // The row of actions as it is before the hint, to compare with.
      const layout = () =>
        card.evaluate((el) => {
          const rect = (selector: string) => {
            const r = el.querySelector(selector)!.getBoundingClientRect();
            return { left: r.left, right: r.right, width: r.width };
          };
          return {
            card: el.getBoundingClientRect().right,
            send: rect('[data-testid="ask-send"]'),
          };
        });
      const before = await layout();
      await docusaurus.press("Enter");
      const hint = card.getByRole("status").filter({ hasText: "Press Send" });
      await expect(hint).toHaveText("Press Send to answer");
      const box = (await hint.boundingBox())!;
      expect(box.width > 1).toBe(!hasTouch);
      const after = await layout();
      expect(after.send.right).toBeLessThanOrEqual(after.card);
      expect(after.send).toEqual(before.send);
      const count = card.locator(".ask-actions .count");
      if (hasTouch) {
        // Announced only: the row is exactly as it was, count and all.
        await expect(count).toBeVisible();
        expect(after).toEqual(before);
      } else {
        // Drawn in the count's place.
        await expect(count).toBeHidden();
        expect(box.x + box.width).toBeLessThanOrEqual(after.send.left + 0.5);
      }
    });
