import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// A host agent that finished reads "Done" until it's opened (tasks/first-day-ux-2.md, point 4).

const row = (page: Page, name: string) =>
  page
    .getByTestId("box-group")
    .getByTestId("agent-row")
    .filter({ hasText: name });
const finishes = (page: Page, term: string, completionSeq: number) =>
  page.evaluate(
    ([term, completionSeq]) =>
      window.__mockHub!.boxScene(term as string, {
        status: "idle",
        completionSeq: completionSeq as number,
      }),
    [term, completionSeq],
  );

test("done until opened, and not for one watched finishing", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const worker = row(page, "a-6-working");
  await expect(row(page, "a-2-idle").locator(".row-state")).toContainText(
    "Idle",
  );
  await finishes(page, "a-6-working", 1);
  await expect(worker.locator(".row-state")).toContainText("Done");
  await expect(worker.locator(".mark")).toHaveClass(/mark--done/);
  await worker.click();
  await expect(worker.locator(".row-state")).toContainText("Idle");
  // It finishes another turn while on screen.
  await finishes(page, "a-6-working", 2);
  await row(page, "a-2-idle").click();
  await expect(worker.locator(".row-state")).toContainText("Idle");
  // What was seen is remembered.
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await finishes(page, "a-6-working", 2);
  await expect(worker.locator(".row-state")).toContainText("Idle");
  await finishes(page, "a-6-working", 3);
  await expect(worker.locator(".row-state")).toContainText("Done");
});

test("one that finishes while the app is away reads idle once it's back on it", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto("/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const state = row(page, "a-6-working").locator(".row-state");
  const visibility = (value: string) =>
    page.evaluate((value) => {
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        get: () => value,
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }, value);
  await visibility("hidden");
  await finishes(page, "a-6-working", 1);
  await expect(state).toContainText("Done");
  await visibility("visible");
  await expect(state).toContainText("Idle");
});
