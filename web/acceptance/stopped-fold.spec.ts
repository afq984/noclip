import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// The host's stopped agents fold into one line (tasks/first-day-ux-2.md, choice 1).

const rows = (page: Page) =>
  page.getByTestId("box-group").getByTestId("agent-row");
const names = (page: Page) =>
  rows(page).evaluateAll((all) =>
    all.map((row) => row.getAttribute("data-agent")!.split("/")[1]),
  );
const fold = (page: Page, count: number) =>
  page.getByRole("button", { name: `Stopped · ${count}` });
/** What is saved of the folds, which is what a reload reads. */
const saved = (page: Page) =>
  page.evaluate(
    () =>
      new Promise((resolve) => {
        const request = indexedDB.open("hub-lit-v1");
        request.onsuccess = () => {
          const get = request.result
            .transaction("data")
            .objectStore("data")
            .get("folded");
          get.onsuccess = () => {
            request.result.close();
            resolve(get.result);
          };
        };
      }),
  );
async function open(page: Page, path = "/") {
  await page.goto(`${path}?mock=1&scenario=box-host-mixed`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(rows(page).first()).toBeAttached();
}
const atWork = ["a-6-working", "a-5-unknown", "a-3-failed", "a-2-idle"];

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("stopped agents wait in a closed fold, newest first", async ({
    page,
  }) => {
    await open(page);
    // One that couldn't start, or whose turn's outcome is unknown, stays out.
    expect(await names(page)).toEqual(atWork);
    await expect(fold(page, 2)).toHaveAttribute("aria-expanded", "false");
    await fold(page, 2).click();
    const all = [...atWork, "a-4-stopped", "a-1-stopped"];
    expect(await names(page)).toEqual(all);
    // A tap inside it moves no row.
    await rows(page).filter({ hasText: "a-1-stopped" }).click();
    await expect(page.getByTestId("composer-input")).toBeVisible();
    expect(await names(page)).toEqual(all);
    // It stays open over a reload.
    await page.reload();
    await expect(rows(page).first()).toBeAttached();
    expect(await names(page)).toEqual(all);
    await fold(page, 2).click();
    // Closed again, the open agent stays in sight, where it was started.
    expect(await names(page)).toEqual([...atWork, "a-1-stopped"]);
    await expect(fold(page, 1)).toBeVisible();
  });

  test("an agent that stops while it's open keeps its place", async ({
    page,
  }) => {
    await open(page, "/a/box:host/a-2-idle");
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-2-idle", {
        status: "unknown",
        driver: { state: "stopped", run: "j-scenario", resume: true },
      }),
    );
    await expect(
      rows(page).filter({ hasText: "a-2-idle" }).locator(".row-state"),
    ).toHaveText(/^Stopped( · \S+)?$/);
    expect(await names(page)).toEqual(atWork);
    // Once another is open, it joins the others.
    await rows(page).filter({ hasText: "a-6-working" }).click();
    await expect(fold(page, 3)).toBeVisible();
    expect(await names(page)).toEqual(atWork.slice(0, -1));
  });

  test("Alt+arrows don't walk into a closed fold", async ({ page }) => {
    // The group's last row.
    await open(page, "/a/box:host/a-2-idle");
    await page.keyboard.press("Alt+ArrowDown");
    // Past the end: the terminals, not the folded agents.
    await expect(page).not.toHaveURL(/stopped|box:host/);
    await page.keyboard.press("Alt+ArrowUp");
    await expect(page).toHaveURL(/a-2-idle/);
  });
});

test("a host with nothing but stopped agents shows them", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-host-failed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(fold(page, 2)).toHaveAttribute("aria-expanded", "true");
  await expect(rows(page)).toHaveCount(2);
  // The first one resumes, and the other doesn't vanish.
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      status: "idle",
      driver: { state: "live", run: "j-next" },
    }),
  );
  await expect(fold(page, 1)).toHaveAttribute("aria-expanded", "true");
  await expect(rows(page)).toHaveCount(2);
  // The user's own closing is kept, over a reload too.
  await page.reload();
  await expect(fold(page, 2)).toHaveAttribute("aria-expanded", "true");
  await fold(page, 2).click();
  await expect(rows(page)).toHaveCount(0);
  // It's written after the fold has closed: a reload before that loses it.
  await expect.poll(() => saved(page)).toMatchObject({ "stopped:host": false });
  await page.reload();
  await expect(fold(page, 2)).toHaveAttribute("aria-expanded", "false");
  await expect(rows(page)).toHaveCount(0);
});

test("on a phone the open agent folds once the list is back", async ({
  page,
}) => {
  await open(page, "/a/box:host/a-4-stopped");
  await page.getByTestId("back-agents").click();
  await expect(fold(page, 2)).toBeVisible();
  expect(await names(page)).toEqual(atWork);
});

test.describe("on a phone, a start that failed", () => {
  test.use({ viewport: { width: 390, height: 844 } });
  test("joins the fold once it was opened and left", async ({ page }) => {
    await open(page);
    expect(await names(page)).toEqual(atWork);
    await rows(page).filter({ hasText: "a-3-failed" }).click();
    await expect(page.getByTestId("start-failed")).toBeVisible();
    // Not from under the finger while it's open.
    expect(await names(page)).toEqual(atWork);
    await page.getByTestId("back-agents").click();
    const left = atWork.filter((name) => name !== "a-3-failed");
    await expect(fold(page, 3)).toBeVisible();
    expect(await names(page)).toEqual(left);
    // A later attempt that fails too is news again.
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-3-failed", {
        driver: { state: "failed", run: "j-next", reason: "init_failed" },
      }),
    );
    await expect(fold(page, 2)).toBeVisible();
    expect(await names(page)).toEqual(atWork);
  });
});
