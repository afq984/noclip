import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

test("a mid-turn first page renders and load earlier reaches the start", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-midturn");
  const transcript = page.getByTestId("transcript");
  await expect(transcript).toHaveAttribute("data-event-count", "2");
  await expect(page.getByTestId("event").first()).toBeAttached();
  const earlier = page.getByRole("button", { name: "Load earlier messages" });
  const count = () => transcript.getAttribute("data-event-count").then(Number);
  // A press reads on through pages of steps alone, so it may bring several. Pressed where the
  // button is: scrolling up to it, as click() does, reads by itself and may take it away.
  for (let have = 2; have < claude.events.length; have = await count()) {
    await earlier.dispatchEvent("click");
    await expect.poll(count).toBeGreaterThan(have);
    await page.waitForTimeout(100);
  }
  await expect(earlier).toHaveCount(0);
  await expect(page.locator('[data-kind="user"]').first()).toBeAttached();
});
