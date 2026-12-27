import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Agent } from "../shared/protocol.ts";

/* A new agent's page is there before its conversation is known, and takes words meanwhile. */
const scenario = "?mock=1&scenario=box-host-mixed";
const idle = "a-2-idle";

const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const chip = (page: Page) => page.getByTestId("file-chip");
const said = (page: Page) =>
  page.getByTestId("transcript").locator("hub-event .msg-user");
/** The hub tells of the agent's conversation, or that it isn't known yet. */
const tell = (page: Page, term: string, known: boolean) =>
  page.evaluate(
    ({ term, conv }) =>
      window.__mockHub!.boxScene(term, { conv } as Partial<Agent>),
    {
      term,
      conv: known
        ? { key: `claude/${term}`, liveness: "live" as const }
        : undefined,
    },
  );
const at = (page: Page) =>
  field(page).evaluate((el: HTMLTextAreaElement) => [
    document.activeElement === el,
    el.selectionStart,
    el.selectionEnd,
  ]);

for (const [size, viewport] of [
  ["a desk", { width: 1106, height: 723 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test.describe(`at ${size}`, () => {
    const phone = viewport.width === 390;
    test.use({ viewport, hasTouch: phone, isMobile: phone });

    test("words, a file and the cursor stay when the conversation becomes known, and go out once", async ({
      page,
    }) => {
      const words = "> a line\n> of a quote\n\nWhat about this?";
      await page.goto(`/a/box:host/${idle}${scenario}`);
      await expect(field(page)).toBeVisible();
      await tell(page, idle, false);
      await field(page).fill(words);
      await page
        .locator('[data-testid="attach"] + input[type=file]')
        .setInputFiles({
          name: "notes.md",
          mimeType: "text/markdown",
          buffer: Buffer.from("# Notes\n"),
        });
      await expect(chip(page)).toContainText("notes.md8 B");
      await field(page).focus();
      await field(page).evaluate((el: HTMLTextAreaElement) =>
        el.setSelectionRange(4, 6),
      );
      // Pressed before there is anywhere to send it: it stays.
      await expect(send(page)).toBeDisabled();
      await page.keyboard.press("Control+Enter");
      await expect(field(page)).toHaveValue(words);

      await tell(page, idle, true);
      await expect(send(page)).toBeEnabled();
      await expect(field(page)).toHaveValue(words);
      await expect(chip(page)).toContainText("notes.md8 B");
      expect(await at(page)).toEqual([true, 4, 6]);
      await expect(said(page).filter({ hasText: "What about" })).toHaveCount(0);

      await send(page).click();
      await expect(said(page).filter({ hasText: "What about" })).toHaveCount(1);
      await expect(field(page)).toHaveValue("");
      await expect(chip(page)).toHaveCount(0);
      await page.reload();
      await expect(field(page)).toHaveValue("");
    });
  });

test("each of two new agents keeps its own words", async ({ page }) => {
  await page.goto(`/new${scenario}`);
  const screen = page.getByTestId("new-agent");
  const begin = async (text: string) => {
    await screen.locator(".place", { hasText: "Host ·" }).first().click();
    await screen.getByRole("textbox", { name: "Message" }).fill(text);
    await screen.getByRole("button", { name: "Start", exact: true }).click();
    await expect(page).toHaveURL(/\/a\/box:host\/a-mock/);
    const term = new URL(page.url()).pathname.split("/").at(-1)!;
    await tell(page, term, false);
    return term;
  };
  const one = await begin("Start one.");
  await field(page).fill("for the first");
  await page.keyboard.press("Alt+a");
  const two = await begin("Start two.");
  expect(two).not.toBe(one);
  await field(page).fill("for the second");
  await tell(page, one, true);
  await expect(field(page)).toHaveValue("for the second");
  await tell(page, two, true);
  await expect(send(page)).toBeEnabled();
  await expect(field(page)).toHaveValue("for the second");
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/a/box:host/${one}`));
  await expect(field(page)).toHaveValue("for the first");
});

test("words that were left under the page's address come back, beside those there are", async ({
  page,
}) => {
  await page.goto(`/a/box:host/${idle}${scenario}`);
  await field(page).fill("written since");
  const stored = () =>
    page.evaluate(() =>
      JSON.parse(localStorage.getItem("hub-lit-draft-recovery") ?? "{}"),
    );
  const key = `box:host/claude/${idle}`,
    address = `/a/box:host/${idle}`;
  await expect.poll(stored).toMatchObject({ [key]: "written since" });
  await page.evaluate((address) => {
    const all = JSON.parse(localStorage.getItem("hub-lit-draft-recovery")!);
    all[address] = "left behind";
    localStorage.setItem("hub-lit-draft-recovery", JSON.stringify(all));
  }, address);
  await page.reload();
  await expect(field(page)).toHaveValue("written since\nleft behind");
  expect(await stored()).toMatchObject({ [key]: "written since\nleft behind" });
  expect(await stored()).not.toHaveProperty([address]);
  await page.reload();
  await expect(field(page)).toHaveValue("written since\nleft behind");
});

test("two tabs on one new agent have the words once", async ({
  page,
  context,
}) => {
  const other = await context.newPage();
  for (const tab of [page, other]) {
    await tab.goto(`/a/box:host/${idle}${scenario}`);
    await expect(field(tab)).toBeVisible();
    await tell(tab, idle, false);
    await expect(send(tab)).toBeDisabled();
  }
  await field(page).fill("only once");
  await expect(field(other)).toHaveValue("only once");
  await tell(page, idle, true);
  await expect(send(page)).toBeEnabled();
  await field(page).fill("only once, and more");
  // The other tab hears of it later.
  await tell(other, idle, true);
  await expect(send(other)).toBeEnabled();
  for (const tab of [other, page])
    await expect(field(tab)).toHaveValue("only once, and more");
  await page.reload();
  await expect(field(page)).toHaveValue("only once, and more");
});
