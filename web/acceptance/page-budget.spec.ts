import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

test("a mid-turn first page renders and load earlier reaches the start", async ({
  page,
}) => {
  await page.goto("/a/local/claude?mock=1&scenario=midturn");
  const transcript = page.getByTestId("transcript");
  await expect(transcript).toHaveAttribute("data-event-count", "2");
  await expect(page.getByTestId("event").first()).toBeAttached();
  const earlier = page.getByRole("button", { name: "Load earlier messages" });
  const steps = Math.ceil(claude.events.length / 2);
  for (let n = 1; n < steps; n++) {
    await earlier.click();
    await expect(transcript).toHaveAttribute(
      "data-event-count",
      String(Math.min((n + 1) * 2, claude.events.length)),
    );
  }
  await expect(earlier).toHaveCount(0);
  await expect(page.locator('[data-kind="user"]').first()).toBeAttached();
});
