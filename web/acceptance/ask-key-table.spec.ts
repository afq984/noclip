import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// The parts of the UX lead's key table (tasks/ux-lead/card-keys.md) that the matrix's single press
// per cell does not show: the hint and what clears it, focus surviving a redrawn row, arrows past
// an option that cannot be chosen, the "Default" tag, and a held Escape.

test.use({ viewport: { width: 1440, height: 900 } });

const approval = "/a/devbox/approval?mock=1";
const bash = "/a/devbox/permission?mock=1&scenario=exact-bash";
const single = "/a/devbox/question?mock=1";

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  return card;
}
const option = (page: Page, name: string) =>
  page.getByTestId("ask-option").filter({ hasText: name });
const hint = (page: Page) => page.getByText("Press Send to answer");

for (const how of ["click", "Space", "Enter"] as const)
  test(`choosing "No" by ${how} keeps focus on it as its reason appears`, async ({
    page,
  }) => {
    const card = await open(page, bash);
    const no = card.getByTestId("ask-option").filter({ hasText: "No" });
    if (how === "click") await no.click();
    else {
      await no.focus();
      await page.keyboard.press(how);
    }
    await expect(card.getByTestId("ask-reason")).toBeVisible();
    await expect(no).toHaveAttribute("aria-checked", "true");
    await expect(no).toBeFocused();
  });

test("Enter on a chosen option says to press Send, until the next choice or send", async ({
  page,
}) => {
  await open(page, approval);
  await option(page, "Always approve").click();
  await expect(hint(page)).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("status").filter({ hasText: "Press Send" }),
  ).toHaveText("Press Send to answer");
  await option(page, "Reject").click();
  await expect(hint(page)).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(hint(page)).toBeVisible();
  await page.getByTestId("ask-send").click();
  await expect(hint(page)).toHaveCount(0);
});

test("editing the deny reason clears the hint", async ({ page }) => {
  const card = await open(page, bash);
  await card.getByTestId("ask-option").filter({ hasText: "No" }).click();
  await page.keyboard.press("Enter");
  await expect(hint(page)).toBeVisible();
  await card.getByTestId("ask-reason").fill("because");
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
  await option(page, "Hugo").focus();
  await page.keyboard.press("Enter");
  await expect(hint(page)).toHaveCount(0);
});

test("arrows pass over an option that cannot be chosen", async ({ page }) => {
  await open(page, single);
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    const ask = hub.inspect().agents.find((a) => a.term === "question")!.ask!;
    hub.patchAsk(
      {
        options: ask.options.map((o) =>
          o.n === "3" ? { ...o, clipped: true } : o,
        ),
      },
      "devbox",
      "question",
    );
  });
  await option(page, "Hugo").click();
  await page.keyboard.press("ArrowDown");
  await expect(option(page, "Astro")).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("ArrowLeft");
  await expect(option(page, "Hugo")).toHaveAttribute("aria-checked", "true");
});

test("the terminal's default is tagged Default, not Enter", async ({
  page,
}) => {
  const card = await open(page, approval);
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    const ask = hub.inspect().agents.find((a) => a.term === "approval")!.ask!;
    hub.patchAsk(
      { options: ask.options.map((o, i) => ({ ...o, def: i === 0 })) },
      "devbox",
      "approval",
    );
  });
  await expect(card.locator(".tag")).toHaveText("Default");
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

test("Escape in the deny reason goes to its option first", async ({ page }) => {
  const card = await open(page, bash);
  const no = card.getByTestId("ask-option").filter({ hasText: "No" });
  await no.click();
  await card.getByTestId("ask-reason").fill("why");
  await page.keyboard.press("Escape");
  await expect(no).toBeFocused();
  await expect(card).toHaveAttribute("data-collapsed", "false");
  await expect(card.getByTestId("ask-reason")).toHaveValue("why");
});
