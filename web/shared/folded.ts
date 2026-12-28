import { expect, type Page } from "@playwright/test";

/** Opens the finished turns, which are folded, so that their steps are there to look at. */
export async function unfold(page: Page) {
  const shut = page.locator(".worked-line[aria-expanded=false]");
  await expect(shut).not.toHaveCount(0);
  while (await shut.count()) await shut.first().click();
}
