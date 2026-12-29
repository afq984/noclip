import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// Chrome on Android can count a system bar in 100dvh. No desktop browser does, so here the
// stylesheet's own dvh is made too large: the app must not take its height from it. What the
// phone does isn't shown by this.

const tall = 805;
test.use({ viewport: { width: 412, height: tall }, hasTouch: true });

/** Every dvh of the app's styles counts `extra` px more. Answers with how many there were. */
const tooLargeDvh = (page: Page, extra = 60) =>
  page.evaluate((extra) => {
    let found = 0;
    const walk = (rules: CSSRuleList) => {
      for (const rule of rules) {
        if (rule instanceof CSSStyleRule)
          for (const name of [...rule.style]) {
            const value = rule.style.getPropertyValue(name);
            if (!value.includes("dvh")) continue;
            rule.style.setProperty(
              name,
              value.replace(/[\d.]+dvh/g, `calc($& + ${extra}px)`),
              rule.style.getPropertyPriority(name),
            );
            found++;
          }
        if ("cssRules" in rule) walk((rule as CSSGroupingRule).cssRules);
      }
    };
    for (const sheet of document.styleSheets) walk(sheet.cssRules);
    return found;
  }, extra);

const bottom = async (page: Page, selector: string) => {
  const box = (await page.locator(selector).boundingBox())!;
  return Math.round(box.y + box.height);
};

for (const [name, path] of [
  ["a conversation", "/a/box:host/a-2-idle"],
  ["New agent", "/new"],
])
  test(`${name} keeps its composer whole where dvh is too large`, async ({
    page,
  }) => {
    await page.goto(`${path}?mock=1&scenario=box-host-mixed`);
    await expect(page.locator(".composer")).toBeVisible();
    expect(await tooLargeDvh(page)).toBeGreaterThan(0);
    await expect.poll(() => bottom(page, ".app-shell")).toBe(tall);
    expect(await bottom(page, ".composer")).toBeLessThanOrEqual(tall);
  });
