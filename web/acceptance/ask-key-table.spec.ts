import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

test.use({ viewport: { width: 1440, height: 900 } });

const single =
  "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question";

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  return card;
}
const option = (page: Page, name: string) => page.getByRole("radio", { name });
const hint = (page: Page) => page.getByText("Press Send to answer");

test("Enter on a chosen option says to press Send, until the next choice or send", async ({
  page,
}) => {
  await open(page, single);
  await option(page, "Two").click();
  await expect(hint(page)).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("status").filter({ hasText: "Press Send" }),
  ).toHaveText("Press Send to answer");
  await option(page, "One").click();
  await expect(hint(page)).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(hint(page)).toBeVisible();
  await page.getByTestId("ask-send").click();
  await expect(hint(page)).toHaveCount(0);
});

test("editing the typed answer clears the hint, and an unchosen option shows none", async ({
  page,
}) => {
  const card = await open(page, single);
  await card.getByTestId("ask-text").fill("Keep this");
  await option(page, "Type an answer").focus();
  await page.keyboard.press("Enter");
  await expect(hint(page)).toBeVisible();
  await card.getByTestId("ask-text").fill("Keep that");
  await expect(hint(page)).toHaveCount(0);
  await option(page, "Two").focus();
  await page.keyboard.press("Enter");
  await expect(hint(page)).toHaveCount(0);
});

test("a held Escape takes one step: from the field to its option, and no further", async ({
  page,
}) => {
  const card = await open(page, single);
  await card.getByTestId("ask-text").focus();
  for (let i = 0; i < 3; i++) await page.keyboard.down("Escape");
  await page.keyboard.up("Escape");
  await expect(option(page, "Type an answer")).toBeFocused();
  await expect(card).toHaveAttribute("data-collapsed", "false");
  // A fresh press collapses; on the collapsed card it stays collapsed.
  await page.keyboard.press("Escape");
  await expect(card).toHaveAttribute("data-collapsed", "true");
  await page.keyboard.press("Escape");
  await expect(card).toHaveAttribute("data-collapsed", "true");
});
