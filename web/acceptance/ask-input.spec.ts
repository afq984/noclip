import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
const open = async (page: Page) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
};
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends);

for (const modifier of ["Control", "Alt", "Meta"]) {
  test(`${modifier} digit does not select an answer`, async ({ page }) => {
    await open(page);
    await page.getByTestId("ask-option").first().focus();
    await page.keyboard.press(`${modifier}+2`);
    await expect(page.getByTestId("ask-option").nth(1)).not.toBeChecked();
    expect(await sends(page)).toHaveLength(0);
  });
}
test("digits typed into the answer field remain text", async ({ page }) => {
  await open(page);
  const option = page.getByRole("radio", { name: /Type an answer/ });
  await page.locator("label.opt-pick").click();
  await page.getByTestId("ask-text").pressSequentially("Plan 21");
  await expect(page.getByTestId("ask-text")).toHaveValue("Plan 21");
  await expect(option).toBeChecked();
  expect(await sends(page)).toHaveLength(0);
});
test("phone whitespace is trimmed before Send", async ({ page }) => {
  await open(page);
  await page.getByTestId("ask-text").fill("  Kiwi ");
  await page.getByTestId("ask-send").click();
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({
    answers: [{ q: 0, picks: [], text: "Kiwi" }],
  });
});

test("Enter on an option only selects it; Send confirms", async ({ page }) => {
  await open(page);
  await page.getByTestId("ask-option").nth(1).click();
  await page.getByTestId("ask-option").first().focus();
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("ask-option").first()).toBeChecked();
  expect(await sends(page)).toHaveLength(0);
  // A second Enter on the chosen option sends nothing either (council session 029).
  await page.keyboard.press("Enter");
  await page.waitForTimeout(200);
  expect(await sends(page)).toHaveLength(0);
  await page.getByTestId("ask-send").click();
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({
    answers: [{ q: 0, picks: [0] }],
  });
});
