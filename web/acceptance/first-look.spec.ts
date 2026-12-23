import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// The list at a first look (tasks/first-day-ux-3.md, points 3 to 5).

const rows = (page: Page) => page.getByTestId("agent-row");
const row = (page: Page, name: string) =>
  page.getByTestId("box-group").getByTestId("agent-row").filter({
    hasText: name,
  });
const scene = (page: Page, term: string, change: object) =>
  page.evaluate(
    ([term, change]) =>
      window.__mockHub!.boxScene(term as string, change as object),
    [term, change] as const,
  );
async function open(page: Page, width: number) {
  await page.setViewportSize({ width, height: 800 });
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
}

test("what the first list holds is seen; a later result is Done", async ({
  page,
}) => {
  await open(page, 390);
  const idle = row(page, "a-2-idle");
  // It had finished three times before this device first saw it.
  await expect(idle.locator(".row-state")).toContainText("Idle");
  await scene(page, "a-2-idle", { completionSeq: 4 });
  await expect(idle.locator(".row-state")).toContainText("Done");
  // The mark is the green of "Live".
  const colour = (part: string) =>
    page
      .locator(part)
      .first()
      .evaluate((el) => getComputedStyle(el).backgroundColor);
  const ok = await page.evaluate(() => {
    const probe = document.body.appendChild(document.createElement("i"));
    probe.style.background = "var(--ok)";
    const colour = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return colour;
  });
  expect(await colour(".row .mark--done")).toBe(ok);
});

test("every row on a phone is as high as one with two lines", async ({
  newPage,
}) => {
  // A mouse's one-line rows are lower: this is a phone by its pointer too.
  const page = await newPage({ hasTouch: true });
  await open(page, 390);
  await expect(row(page, "a-2-idle")).toBeVisible();
  const heights = () =>
    rows(page).evaluateAll((all) => [
      ...new Set(
        all
          .filter((r) => r.getClientRects().length)
          .map((r) => r.getBoundingClientRect().height),
      ),
    ]);
  expect(await heights()).toEqual([50]);
  // A name that's alone is in the middle.
  const off = await row(page, "a-2-idle").evaluate((r) => {
    const name = r.querySelector(".row-name")!.getBoundingClientRect();
    const box = r.getBoundingClientRect();
    return name.top + name.height / 2 - (box.top + box.height / 2);
  });
  expect(Math.abs(off)).toBeLessThan(0.5);
  await scene(page, "a-2-idle", { background: { commands: 1 } });
  await expect(row(page, "a-2-idle").locator(".row-line2")).toBeVisible();
  expect(await heights()).toEqual([50]);
});

test("Needs you says what for", async ({ page }) => {
  await open(page, 390);
  await scene(page, "a-2-idle", {
    status: "blocked",
    turn: "t-scenario",
    questions: [
      { id: "q-1", since: 0, parts: [{ question: "Which <b>theme</b>?" }] },
    ],
  });
  const asks = page.locator(".row--attention").filter({ hasText: "a-2-idle" });
  await expect(asks.locator(".row-state")).toContainText("Has a question");
  // The harness wrote the words: they're text, not markup.
  await expect(asks.locator(".row-line2")).toContainText(
    "Host · Which <b>theme</b>?",
  );
});
