import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// Renaming an agent that noclip started (api.md §2.9, agent.rename).
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

const list = (page: Page) => page.getByTestId("agent-list");
const header = (page: Page) => page.locator(".conv-title .name");
const more = (page: Page) => page.getByRole("button", { name: "More" });
const menu = (page: Page) => page.getByRole("dialog", { name: "Conversation" });
const sheet = (page: Page) =>
  page.getByRole("dialog", { name: "Rename agent" });
const line = (page: Page) => sheet(page).getByRole("textbox", { name: "Name" });
const save = (page: Page) => sheet(page).getByRole("button", { name: "Save" });
const words = (page: Page) => sheet(page).getByRole("status");
const rows = (page: Page) =>
  page
    .locator("[data-agent]")
    .evaluateAll((all) => all.map((row) => (row as HTMLElement).dataset.agent));
/** A change that didn't come from this page: the agent's own, or another device's. */
const elsewhere = (page: Page, name: string, was: string) =>
  page.evaluate(
    ({ name, was }) =>
      window.__mockHub!.patchAgent("box:host", "a-2-idle", {
        name,
        renamed: { by: "agent", was },
      }),
    { name, was },
  );
/** Keeps the names that `agent.rename` asks for. */
const record = (page: Page) =>
  page.evaluate(() => {
    const store = (
      document.querySelector("hub-transcript") as unknown as {
        model: { askRequest(message: { t: string; name?: string }): unknown };
      }
    ).model;
    const ask = store.askRequest.bind(store);
    const asked: string[] = [];
    Object.assign(window, { asked });
    store.askRequest = (message) => {
      if (message.t === "agent.rename") asked.push(message.name!);
      return ask(message);
    };
  });
const asked = (page: Page) =>
  page.evaluate(() => (window as unknown as { asked: string[] }).asked);

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(header(page)).toBeVisible();
}
async function rename(page: Page) {
  await more(page).click();
  await menu(page).getByRole("button", { name: "Rename" }).click();
  await expect(line(page)).toBeFocused();
}

for (const [size, viewport] of [
  ["desk", { width: 1106, height: 723 }],
  ["phone", { width: 390, height: 844 }],
] as const)
  test.describe(size, () => {
    test.use(
      size === "phone"
        ? { viewport, hasTouch: true, isMobile: true }
        : { viewport },
    );

    test("the name's line is as wide as the sheet's text, and stays put when words come below it", async ({
      page,
    }) => {
      await open(page);
      await rename(page);
      const at = () =>
        line(page).evaluate((el) => el.getBoundingClientRect().top);
      const before = await at();
      const [field, text] = await line(page).evaluate((el) => {
        const sheet = el.closest(".sheet")!;
        const style = getComputedStyle(sheet);
        return [
          el.getBoundingClientRect().right,
          sheet.getBoundingClientRect().left +
            sheet.clientLeft +
            sheet.clientWidth -
            parseFloat(style.paddingRight),
        ];
      });
      expect(Math.abs(field! - text!)).toBeLessThan(1);
      await line(page).fill("x".repeat(80));
      await expect(words(page)).toHaveText("This name is too long.");
      expect(await at()).toBe(before);
    });

    test("Rename in ⋯ gives an agent a name, shown in place", async ({
      page,
    }) => {
      await open(page);
      const before = await rows(page);
      await more(page).click();
      await expect(menu(page).locator(".sheet-name bdi")).toHaveText(
        "a-2-idle",
      );
      await menu(page).getByRole("button", { name: "Rename" }).click();
      await expect(menu(page)).toHaveCount(0);
      await expect(line(page)).toHaveValue("a-2-idle");
      // All of it marked, so that typing replaces it.
      await page.keyboard.type("login-fix");
      await page.keyboard.press("Enter");
      await expect(sheet(page)).toHaveCount(0);
      await expect(header(page)).toHaveText("login-fix");
      expect(await rows(page)).toEqual(before);
      if (size === "desk")
        await expect(
          page.locator('[data-testid="agent-row"][data-agent$="a-2-idle"]'),
        ).toContainText("login-fix");
      await more(page).click();
      await expect(menu(page).locator(".sheet-name bdi")).toHaveText(
        "login-fix",
      );
    });
  });

test.describe("desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("an empty name takes the given one away", async ({ page }) => {
    await open(page);
    await record(page);
    await rename(page);
    // Never renamed: nothing to take away.
    await line(page).fill("");
    await expect(line(page)).toHaveAttribute("placeholder", "a-2-idle");
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    expect(await asked(page)).toEqual([]);
    await rename(page);
    await line(page).fill("login-fix");
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    await rename(page);
    await line(page).fill("  ");
    await expect(line(page)).toHaveAttribute("placeholder", "a-2-idle");
    await expect(words(page)).toHaveText(
      "Without a name, it's called a-2-idle again.",
    );
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(header(page)).toHaveText("a-2-idle");
    expect(await asked(page)).toEqual(["login-fix", ""]);
  });

  test("an agent that had no name from its start is called by its folder again", async ({
    page,
  }) => {
    await open(page);
    await page.evaluate(() =>
      window.__mockHub!.patchAgent("box:host", "a-2-idle", {
        cwd: "~/website",
      }),
    );
    await elsewhere(page, "self-named", "");
    await rename(page);
    await line(page).fill("");
    await expect(line(page)).toHaveAttribute("placeholder", "website");
    await expect(words(page)).toHaveText(
      "Without a name, it's called website again.",
    );
  });

  test("the same name, or Escape, changes nothing", async ({ page }) => {
    await open(page);
    await record(page);
    await rename(page);
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(more(page)).toBeFocused();
    await rename(page);
    await line(page).fill("other");
    await page.keyboard.press("Escape");
    await expect(sheet(page)).toHaveCount(0);
    await expect(header(page)).toHaveText("a-2-idle");
    expect(await asked(page)).toEqual([]);
  });

  test("a name that changes meanwhile is said, and what's typed stays", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    await rename(page);
    await line(page).fill("mine");
    await elsewhere(page, "theirs", "a-2-idle");
    await expect(words(page)).toHaveText("It's now called theirs.");
    await expect(line(page)).toHaveValue("mine");
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(header(page)).toHaveText("mine");
    // Also the very name it has by then: saved, it's the user's.
    await rename(page);
    await elsewhere(page, "again", "a-2-idle");
    await line(page).fill("again");
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    expect(await asked(page)).toEqual(["mine", "again"]);
  });

  test("offline it can't be saved, and what's typed stays", async ({
    page,
  }) => {
    await open(page);
    await rename(page);
    await line(page).fill("later");
    await page.evaluate(() => window.__mockHub!.online(false));
    await expect(words(page)).toHaveText(
      "Offline. You can rename it when you reconnect.",
    );
    await expect(save(page)).toBeDisabled();
    await page.evaluate(() => window.__mockHub!.online(true));
    await expect(save(page)).toBeEnabled();
    await expect(line(page)).toHaveValue("later");
  });

  test("a refusal is said, until the name is typed on", async ({ page }) => {
    await open(page);
    await rename(page);
    await line(page).fill("refused");
    await page.evaluate(() => window.__mockHub!.failNextBox("box_unavailable"));
    await save(page).click();
    await expect(words(page)).toHaveText(
      "Its box isn't available, so it can't be renamed now.",
    );
    await expect(line(page)).toHaveValue("refused");
    await line(page).press("End");
    await line(page).press("2");
    await expect(words(page)).toHaveText("");
    await page.evaluate(() =>
      window.__mockHub!.removeAgent("box:host", "a-2-idle"),
    );
    await expect(words(page)).toHaveText("This agent isn't there anymore.");
    await expect(save(page)).toBeDisabled();
  });

  test("without an answer in 10 s it says so, and Save tries again", async ({
    page,
  }) => {
    await page.clock.install();
    await open(page);
    await rename(page);
    await line(page).fill("slow");
    await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
    await save(page).click();
    await expect(save(page)).toHaveAttribute("aria-busy", "true");
    await page.clock.fastForward(10_500);
    await expect(words(page)).toHaveText(
      "No answer. It may have been renamed anyway.",
    );
    await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(header(page)).toHaveText("slow");
  });

  test("while it's saved the line takes no more, and a late answer closes no other sheet", async ({
    page,
  }) => {
    await open(page);
    const hold = (on: boolean) =>
      page.evaluate((on) => window.__mockHub!.holdBoxRequests(on), on);
    await rename(page);
    await line(page).fill("first");
    await hold(true);
    await line(page).press("Enter");
    // What's typed now would go with the sheet when the answer comes.
    await line(page).press("End");
    await line(page).pressSequentially(" and more");
    await expect(line(page)).toHaveValue("first");
    await sheet(page).getByRole("button", { name: "Close" }).click();
    await rename(page);
    await line(page).fill("second");
    await hold(false);
    await expect(header(page)).toHaveText("first");
    await expect(line(page)).toHaveValue("second");
  });

  test("a pasted line break is a space, and too long a name isn't saved", async ({
    page,
  }) => {
    await open(page);
    await rename(page);
    await line(page).evaluate((el) => {
      const data = new DataTransfer();
      data.setData("text/plain", "two\r\nlines");
      el.dispatchEvent(
        new ClipboardEvent("paste", {
          clipboardData: data,
          bubbles: true,
          cancelable: true,
        }),
      );
    });
    await expect(line(page)).toHaveValue("two lines");
    await line(page).fill("é".repeat(33));
    await expect(words(page)).toHaveText("This name is too long.");
    await expect(save(page)).toBeDisabled();
    await line(page).fill("é".repeat(32));
    await expect(save(page)).toBeEnabled();
  });

  test("a stopped agent takes a name too, a terminal's agent none", async ({
    page,
  }) => {
    await open(page, "/a/box:host/a-3-failed?mock=1&scenario=box-host-mixed");
    await rename(page);
    await line(page).fill("kept");
    await save(page).click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(header(page)).toHaveText("kept");
    await open(page, "/a/local/claude?mock=1&scenario=box-host-mixed");
    await more(page).click();
    await expect(menu(page)).toBeVisible();
    await expect(
      menu(page).getByRole("button", { name: "Rename" }),
    ).toHaveCount(0);
  });
});
