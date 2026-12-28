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
    route.fulfill({ json: { long: { key: claude.key, text: whole } } }),
  );
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events, more: false, fromStart: true },
    }),
  );
  await page.goto("/a/local/claude?mock=1");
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
