import { test, expect } from "../shared/browser-test.ts";

// After Start the user's message stands before the conversation's page has come
// (tasks/first-day-ux-3.md, point 1).

test.use({
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  isMobile: true,
});

// Ready at once, so the page brings the message itself; or not yet, so the page comes empty.
for (const [name, outcome] of [
  ["brings it", undefined],
  ["comes empty", "init_silent"],
] as const)
  test(`nothing is said above it while the page is late, or when it ${name}`, async ({
    page,
  }) => {
    await page.goto("/new?mock=1&scenario=box-running");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.locator(".new-agent .place").first().click();
    await page.evaluate((outcome) => {
      if (outcome) window.__mockHub!.failNextBox(outcome);
      window.__mockHub!.holdPageReplies("conv.page", true);
    }, outcome);
    await page.locator(".new-agent textarea").fill("Fix the flaky test.");
    await page.locator(".new-agent textarea").press("Control+Enter");
    await expect(page).toHaveURL(/\/a\/box:/);
    const transcript = page.getByTestId("transcript");
    const message = transcript.getByText("Fix the flaky test.");
    const waiting = /Loading conversation|No conversation yet/;
    await expect(message).toBeVisible();
    await expect(transcript).not.toContainText(waiting);
    const top = (await message.boundingBox())!.y;
    await page.evaluate(() =>
      window.__mockHub!.holdPageReplies("conv.page", false),
    );
    await expect(transcript).not.toContainText(waiting);
    // Within the pixel by which the page's own row differs from the one it replaces.
    expect(
      Math.abs((await message.boundingBox())!.y - top),
    ).toBeLessThanOrEqual(1);
  });
