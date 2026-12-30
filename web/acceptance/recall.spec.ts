import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

// Up in the empty message field brings back what was said before: docs/design/ux.md §5.1.

const two = "Then the tests.\nAll of them.";
const whole = `${"A long message. ".repeat(20)}The end of it.`;
const said = (id: string, text: string): TranscriptEvent => ({
  id: id as TranscriptEvent["id"],
  kind: "user",
  source: "prompt",
  text,
});
const answered = (id: string): TranscriptEvent => ({
  id: id as TranscriptEvent["id"],
  kind: "text",
  text: "Done.",
});

async function opened(page: Page, events: TranscriptEvent[]) {
  await page.route("**/fixtures/fetch.json", (route) =>
    route.fulfill({ json: { long: { key: "claude/a-2-idle", text: whole } } }),
  );
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events, more: false, fromStart: true },
    }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toContainText("Done.");
  await page.getByTestId("composer-input").click();
}
const turns = [
  said("1:0", "First the build."),
  answered("2:0"),
  said("3:0", two),
  answered("4:0"),
];

test("Up brings back what was said, newest first, and Down leads back", async ({
  page,
}) => {
  await opened(page, turns);
  const field = page.getByTestId("composer-input");
  await field.press("ArrowUp");
  await expect(field).toHaveValue(two);
  await field.press("ArrowUp");
  await expect(field).toHaveValue("First the build.");
  await field.press("ArrowUp");
  await expect(field).toHaveValue("First the build.");
  await field.press("ArrowDown");
  await expect(field).toHaveValue(two);
  await field.press("ArrowDown");
  await expect(field).toHaveValue("");
});

test("once edited, the arrows move the cursor", async ({ page }) => {
  await opened(page, turns);
  const field = page.getByTestId("composer-input");
  await field.press("ArrowUp");
  await field.pressSequentially(" Twice.");
  await field.press("ArrowUp");
  await expect(field).toHaveValue(`${two} Twice.`);
  await field.press("ArrowDown");
  await expect(field).toHaveValue(`${two} Twice.`);
  // Moved, and not edited, is enough.
  await field.fill("");
  await field.press("ArrowUp");
  await field.press("Home");
  await field.press("ArrowUp");
  await expect(field).toHaveValue(two);
});

test("what has just been sent comes first", async ({ page }) => {
  await opened(page, turns);
  const field = page.getByTestId("composer-input");
  await field.fill("And the docs.");
  await field.press("Enter");
  await expect(field).toHaveValue("");
  await field.press("ArrowUp");
  await expect(field).toHaveValue("And the docs.");
  await field.press("ArrowUp");
  await expect(field).toHaveValue(two);
});

test("a message the hub cut comes back whole", async ({ page }) => {
  await opened(page, [
    {
      ...said("1:0", "A long message."),
      more: { bytes: whole.length, lines: 1, h: "long" },
    } as TranscriptEvent,
    answered("2:0"),
  ]);
  const field = page.getByTestId("composer-input");
  await field.press("ArrowUp");
  await expect(field).toHaveValue(whole);
});

test("on a phone the arrows are left alone", async ({ newPage }) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  await opened(page, turns);
  const field = page.getByTestId("composer-input");
  await field.press("ArrowUp");
  await expect(field).toHaveValue("");
});

test("a host agent's too, also while it's on its way", async ({ page }) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator(".opening-page")).toHaveCount(0);
  const field = page.getByTestId("composer-input");
  await field.fill("Run it again.");
  await field.press("Enter");
  await expect(field).toHaveValue("");
  await field.press("ArrowUp");
  await expect(field).toHaveValue("Run it again.");
});

test("Down at the empty field goes no further", async ({ page }) => {
  await opened(page, turns);
  const field = page.getByTestId("composer-input");
  for (const key of ["ArrowUp", "ArrowDown", "ArrowDown", "ArrowDown"])
    await field.press(key);
  await expect(field).toHaveValue("");
  await field.press("ArrowUp");
  await expect(field).toHaveValue(two);
});

test("a cut message doesn't arrive after what was typed", async ({ page }) => {
  await opened(page, [
    {
      ...said("1:0", "A long message."),
      more: { bytes: whole.length, lines: 1, h: "long" },
    } as TranscriptEvent,
    answered("2:0"),
  ]);
  const field = page.getByTestId("composer-input");
  // In one go, so that all of it happens before the whole text comes.
  await field.evaluate((el: HTMLTextAreaElement) => {
    el.dispatchEvent(
      new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true }),
    );
    for (const value of ["typed", ""]) {
      el.value = value;
      el.dispatchEvent(new Event("input", { bubbles: true }));
    }
  });
  await expect(field).toHaveValue("");
  // Asked for again, it comes.
  await field.press("ArrowUp");
  await expect(field).toHaveValue(whole);
});

const hosted = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
async function send(page: Page, text: string) {
  const field = page.getByTestId("composer-input");
  await field.fill(text);
  await field.press("Enter");
  await expect(field).toHaveValue("");
}

test("a message that failed doesn't come back", async ({ page }) => {
  await page.goto(hosted);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator(".opening-page")).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.failNextBox("harness_refused"));
  await send(page, "Refused.");
  await expect(page.getByTestId("transcript")).toContainText(
    "The agent dropped it",
  );
  await send(page, "Taken.");
  const field = page.getByTestId("composer-input");
  await field.press("ArrowUp");
  await expect(field).toHaveValue("Taken.");
  await field.press("ArrowUp");
  await expect(field).not.toHaveValue("Refused.");
});

test("a command brought back doesn't take the arrows", async ({ page }) => {
  await page.goto(hosted);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator(".opening-page")).toHaveCount(0);
  await send(page, "Before it.");
  const field = page.getByTestId("composer-input");
  // Sent as words, not picked from the menu.
  await field.fill("/compact");
  await expect(page.locator("#command-menu")).toBeVisible();
  await field.press("Enter");
  await expect(field).toHaveValue("");
  await field.press("ArrowUp");
  await expect(field).toHaveValue("/compact");
  await expect(page.locator("#command-menu")).toHaveCount(0);
  await field.press("ArrowUp");
  await expect(field).toHaveValue("Before it.");
});
