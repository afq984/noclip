import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Enter in a message field: at a desk it sends, on a phone it's the keyboard's new line.

const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends.length);
async function open(page: Page, url: string) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
/** A terminal agent's conversation, and one on the host or in a box. */
const agents = {
  terminal: "/a/local/live?mock=1",
  box: "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
};
/** The New agent screen of a hub with a host, its one place ticked. */
async function newAgent(page: Page) {
  await open(page, "/new?mock=1&scenario=box-host");
  const screen = page.getByTestId("new-agent");
  await screen.locator(".place").first().click();
  return screen.getByRole("textbox", { name: "Message" });
}

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  for (const [whose, url] of Object.entries(agents))
    test(`Enter sends to a ${whose} agent, Shift+Enter makes a new line`, async ({
      page,
    }) => {
      await open(page, url);
      const field = page.getByTestId("composer-input");
      const before = await sends(page);
      // Nothing to send, and no line added.
      await field.press("Enter");
      await expect(field).toHaveValue("");
      await field.pressSequentially("One");
      await field.press("Shift+Enter");
      await field.pressSequentially("two");
      await expect(field).toHaveValue("One\ntwo");
      // It finishes a composed character: nothing is sent.
      await field.dispatchEvent("keydown", {
        key: "Enter",
        isComposing: true,
      });
      expect(await sends(page)).toBe(before);
      await field.press("Enter");
      await expect(field).toHaveValue("");
      await expect.poll(() => sends(page)).toBe(before + 1);
      await field.fill("Three.");
      await field.press("Control+Enter");
      await expect.poll(() => sends(page)).toBe(before + 2);
    });

  test("a held Enter sends once", async ({ page }) => {
    await open(page, agents.terminal);
    const field = page.getByTestId("composer-input");
    const before = await sends(page);
    await field.fill("Once.");
    await page.keyboard.down("Enter");
    await field.fill("Typed while it's held.");
    await page.keyboard.down("Enter"); // the held key repeats
    await page.keyboard.up("Enter");
    await expect.poll(() => sends(page)).toBe(before + 1);
    await expect(field).toHaveValue("Typed while it's held.");
  });

  test("Enter starts an agent", async ({ page }) => {
    const field = await newAgent(page);
    await field.fill("Look around.");
    await field.press("Shift+Enter");
    await expect(field).toHaveValue("Look around.\n");
    await field.press("Enter");
    await expect(page).toHaveURL(/\/a\/box:host\//);
  });

  test("the setting and the buttons say so", async ({ page }) => {
    await open(page, agents.terminal);
    await page.getByTestId("composer-input").fill("x");
    await expect(page.getByTestId("composer-send")).toHaveAttribute(
      "title",
      /\(Enter\)$/,
    );
    await open(page, "/settings?mock=1");
    await expect(
      page.getByText("Enter sends. Shift + Enter starts a new line."),
    ).toBeVisible();
  });
});

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  for (const [whose, url] of Object.entries(agents))
    test(`Enter makes a new line for a ${whose} agent`, async ({ page }) => {
      await open(page, url);
      const field = page.getByTestId("composer-input");
      const before = await sends(page);
      await field.pressSequentially("One");
      await field.press("Enter");
      await field.pressSequentially("two");
      await expect(field).toHaveValue("One\ntwo");
      expect(await sends(page)).toBe(before);
      // A keyboard plugged into it.
      await field.press("Control+Enter");
      await expect.poll(() => sends(page)).toBe(before + 1);
    });

  test("Enter makes a new line on New agent", async ({ page }) => {
    const field = await newAgent(page);
    await field.fill("Look around.");
    await field.press("Enter");
    await expect(field).toHaveValue("Look around.\n");
    await expect(page).toHaveURL(/\/new/);
  });

  test("the setting says so", async ({ page }) => {
    await open(page, "/settings?mock=1");
    await expect(
      page.getByText("Ctrl / ⌘ + Enter sends. Enter starts a new line."),
    ).toBeVisible();
  });
});
