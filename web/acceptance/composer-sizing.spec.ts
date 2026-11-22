import { test, expect, type Locator } from "../shared/browser-test.ts";

const fourLines = "first line\nsecond line\nthird line\nfourth line";
const size = (field: Locator) =>
  field.evaluate((field: HTMLTextAreaElement) => ({
    height: field.offsetHeight,
    client: field.clientHeight,
    scroll: field.scrollHeight,
    overflow: field.style.overflowY,
  }));

for (const viewport of [
  { width: 390, height: 844 },
  { width: 1440, height: 900 },
]) {
  test.describe(`${viewport.width}px composer sizing`, () => {
    test.use({ viewport });
    test("one line fits, sending four lines shrinks, and ten lines scroll at the cap", async ({
      page,
    }) => {
      await page.goto("/a/local/claude?mock=1");
      const field = page.getByTestId("composer-input");
      await expect(field).toBeVisible();
      await expect.poll(async () => (await size(field)).height).toBe(44);
      await field.fill("one line");
      const one = await size(field);
      expect(one.height).toBe(44);
      expect(one.scroll).toBeLessThanOrEqual(one.client);
      expect(one.overflow).toBe("hidden");
      await field.fill(fourLines);
      const multi = await size(field);
      expect(multi.height).toBeGreaterThan(44);
      expect(multi.scroll).toBeLessThanOrEqual(multi.client);
      await page.getByTestId("composer-send").click();
      await expect(field).toHaveValue("");
      await expect.poll(async () => (await size(field)).height).toBe(44);
      const empty = await size(field);
      expect(empty.scroll).toBeLessThanOrEqual(empty.client);
      await field.fill(
        Array.from({ length: 10 }, (_, n) => `line ${n}`).join("\n"),
      );
      const capped = await size(field);
      expect(capped.height).toBe(164);
      expect(capped.scroll).toBeGreaterThan(capped.client);
      expect(capped.overflow).toBe("auto");
    });

    test("editing retained text and restoring saved drafts resize without a keystroke", async ({
      page,
    }) => {
      await page.goto("/a/local/claude?mock=1");
      const field = page.getByTestId("composer-input");
      await field.fill(fourLines);
      const expanded = (await size(field)).height;
      await page.evaluate(() => window.__mockHub!.stalePrompt());
      await page.getByTestId("composer-send").click();
      await expect(page.getByTestId("send-refusal")).toBeVisible();
      await expect(field).toHaveValue("");
      await expect.poll(async () => (await size(field)).height).toBe(44);
      await page.getByRole("button", { name: "Edit retained text" }).click();
      await expect(field).toHaveValue(fourLines);
      await expect.poll(async () => (await size(field)).height).toBe(expanded);
      // The next two agents include a different conversation with an empty draft.
      await page.keyboard.press("Alt+ArrowDown");
      await page.keyboard.press("Alt+ArrowDown");
      await expect(page).toHaveURL(/\/a\/devbox\/permission/);
      await expect(field).toHaveValue("");
      await expect.poll(async () => (await size(field)).height).toBe(44);
      await page.keyboard.press("Alt+ArrowUp");
      await page.keyboard.press("Alt+ArrowUp");
      await expect(page).toHaveURL(/\/a\/local\/claude/);
      await expect(field).toHaveValue(fourLines);
      await expect.poll(async () => (await size(field)).height).toBe(expanded);
      await page.reload();
      await expect(field).toHaveValue(fourLines);
      await expect.poll(async () => (await size(field)).height).toBe(expanded);
    });
  });
}
