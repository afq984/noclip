import { test, expect } from "../shared/browser-test.ts";

// Settings and History give the cursor back to the message field it was in
// (tasks/first-day-ux-6.md, 9).

test.use({ viewport: { width: 1106, height: 723 } });

for (const [button, name] of [
  ["Settings", "Settings"],
  ["History", "History"],
] as const)
  test(`Escape from ${name} goes back into the message field`, async ({
    page,
  }) => {
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const field = page.getByTestId("composer-input");
    const opener = page
      .getByTestId("agents-list")
      .getByRole("button", { name: button, exact: true });
    await field.fill("half a message");
    await field.evaluate((el: HTMLTextAreaElement) =>
      el.setSelectionRange(4, 4),
    );
    for (const close of ["Escape", "close", "opener"]) {
      await opener.click();
      await expect(page.getByRole("region", { name })).toBeVisible();
      if (close === "Escape") await page.keyboard.press("Escape");
      else if (close === "close") await page.getByTitle("Close (Esc)").click();
      else await opener.click();
      await expect(field).toBeFocused();
      expect(
        await field.evaluate((el: HTMLTextAreaElement) => el.selectionStart),
      ).toBe(4);
    }
    // With the cursor elsewhere, the button keeps the keyboard.
    await field.blur();
    await opener.click();
    await expect(page.getByRole("region", { name })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(opener).toBeFocused();
  });

test("a page left for another agent forgets where the cursor was", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const list = page.getByTestId("agents-list");
  const opener = list.getByRole("button", { name: "Settings", exact: true });
  const settings = page.getByRole("region", { name: "Settings" });
  const row = (agent: string) =>
    list.locator(`[data-testid="agent-row"][data-agent="${agent}"]`).first();
  await page.getByTestId("composer-input").focus();
  await opener.click();
  await expect(settings).toBeVisible();
  await row("box:host/a-6-working").click();
  await expect(settings).toHaveCount(0);
  await row("box:host/a-2-idle").click();
  await expect(page).toHaveURL(/a-2-idle/);
  // By keyboard: the cursor wasn't in the field this time.
  await opener.focus();
  await page.keyboard.press("Enter");
  await expect(settings).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(settings).toHaveCount(0);
  await expect(opener).toBeFocused();
});
