import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Managed (startedBy) agents fold per box under "Managed · N" above "Stopped · N".

const rows = (page: Page) =>
  page.getByTestId("box-group").getByTestId("agent-row");
const names = (page: Page) =>
  rows(page).evaluateAll((all) =>
    all.map((row) => row.getAttribute("data-agent")!.split("/")[1]),
  );
const managedFold = (page: Page) => page.locator(".managed-fold");
const stoppedFold = (page: Page) => page.locator(".stopped-fold");
const saved = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<Record<string, boolean> | undefined>((resolve) => {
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
  await page.goto(`${path}?mock=1&scenario=box-host-managed`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(rows(page).first()).toBeAttached();
}

// Rank 0 visible rows when both folds are closed: unseen start failure + user's live agents.
const visibleOutside = ["a-m5-failed", "a-6-working", "a-2-idle"];
const managedRows = ["a-m6-blocked", "a-m4-bg", "a-m3-working", "a-m2-idle"];
const stoppedRows = ["a-m1-stopped", "a-1-stopped"];

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("managed agents fold closed with working count, respect Stopped precedence, and persist state", async ({
    page,
  }) => {
    await open(page);
    // Unseen failed-to-start managed agent stays outside; blocked managed agent is in Needs you
    // while its group row waits inside Managed; stopped managed agent is counted only in Stopped.
    expect(await names(page)).toEqual(visibleOutside);
    await expect(
      page.getByTestId("needs-you").getByTestId("agent-row"),
    ).toHaveCount(1);
    await expect(managedFold(page)).toHaveText("Managed · 4 · 2 working");
    await expect(managedFold(page)).toHaveAttribute("aria-expanded", "false");
    await expect(stoppedFold(page)).toHaveText("Stopped · 2");
    await expect(stoppedFold(page)).toHaveAttribute("aria-expanded", "false");

    // Visual order: Managed fold sits above Stopped fold.
    const managedBox = (await managedFold(page).boundingBox())!;
    const stoppedBox = (await stoppedFold(page).boundingBox())!;
    expect(managedBox.y).toBeLessThan(stoppedBox.y);

    // Expanding Managed omits the working count and shows managed rows newest-first above Stopped.
    await managedFold(page).click();
    await expect(managedFold(page)).toHaveAttribute("aria-expanded", "true");
    await expect(managedFold(page)).toHaveText("Managed · 4");
    expect(await names(page)).toEqual([...visibleOutside, ...managedRows]);

    // Tapping a row inside the open Managed fold moves no row.
    await rows(page).filter({ hasText: "a-m2-idle" }).click();
    await expect(page.getByTestId("composer-input")).toBeVisible();
    expect(await names(page)).toEqual([...visibleOutside, ...managedRows]);

    // Open fold state persists across a reload under managed:host.
    await expect
      .poll(() => saved(page))
      .toMatchObject({ "managed:host": true });
    await page.reload();
    await expect(rows(page).first()).toBeAttached();
    await expect(managedFold(page)).toHaveAttribute("aria-expanded", "true");
    expect(await names(page)).toEqual([...visibleOutside, ...managedRows]);

    // Closing Managed keeps the currently open managed agent visible outside in rank 0.
    await managedFold(page).click();
    await expect(managedFold(page)).toHaveAttribute("aria-expanded", "false");
    await expect(managedFold(page)).toHaveText("Managed · 3 · 2 working");
    expect(await names(page)).toEqual([
      "a-m5-failed",
      "a-m2-idle",
      "a-6-working",
      "a-2-idle",
    ]);
    await expect
      .poll(async () => (await saved(page))?.["managed:host"])
      .toBeUndefined();

    // Expanding Stopped shows both stopped user and stopped managed agents (counted once).
    await stoppedFold(page).click();
    expect(await names(page)).toEqual([
      "a-m5-failed",
      "a-m2-idle",
      "a-6-working",
      "a-2-idle",
      ...stoppedRows,
    ]);
  });

  test("working count is omitted when zero (and Done count is skipped)", async ({
    page,
  }) => {
    await open(page);
    await expect(managedFold(page)).toHaveText("Managed · 4 · 2 working");
    // Finish both working managed agents (one direct, one via background.agents); a-m2-idle
    // also has completionSeq > 0 (Done) and must not add a Done count to the fold label.
    await page.evaluate(() => {
      window.__mockHub!.boxScene("a-m3-working", {
        status: "idle",
        completionSeq: 5,
      });
      window.__mockHub!.boxScene("a-m4-bg", {
        status: "idle",
        background: {},
        completionSeq: 6,
      });
    });
    await expect(managedFold(page)).toHaveText("Managed · 4");
  });

  test("open managed agent that stops while Managed is open stays in Managed until left", async ({
    page,
  }) => {
    await open(page);
    await managedFold(page).click();
    await rows(page).filter({ hasText: "a-m2-idle" }).click();
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-m2-idle", {
        status: "unknown",
        driver: { state: "stopped", run: "j-scenario", resume: true },
      }),
    );
    // Stays in Managed while open and Stopped is closed.
    await expect(managedFold(page)).toHaveText("Managed · 4");
    await expect(stoppedFold(page)).toHaveText("Stopped · 2");
    expect(await names(page)).toEqual([...visibleOutside, ...managedRows]);

    // Once another agent is opened, it moves into Stopped and is counted once.
    await rows(page).filter({ hasText: "a-6-working" }).click();
    await expect(managedFold(page)).toHaveText("Managed · 3");
    await expect(stoppedFold(page)).toHaveText("Stopped · 3");
    expect(await names(page)).toEqual([
      ...visibleOutside,
      "a-m6-blocked",
      "a-m4-bg",
      "a-m3-working",
    ]);
  });

  test("Alt+arrows skip closed Managed and Stopped folds, walk open Managed rows, and Alt+N still works", async ({
    page,
  }) => {
    // Start at the last visible row outside closed folds.
    await open(page, "/a/box:host/a-2-idle");
    // Alt+ArrowDown skips closed Managed and Stopped rows and wraps to first visible row.
    await page.keyboard.press("Alt+ArrowDown");
    await expect(page).toHaveURL(/a-m5-failed/);
    await page.keyboard.press("Alt+ArrowUp");
    await expect(page).toHaveURL(/a-2-idle/);

    // Alt+N still jumps directly to the blocked managed agent in Needs you.
    await page.keyboard.press("Alt+n");
    await expect(page).toHaveURL(/a-m6-blocked/);

    // Once Managed is expanded, Alt+ArrowDown walks through Managed rows in visual order,
    // still skipping closed Stopped rows.
    await managedFold(page).click();
    await rows(page).filter({ hasText: "a-2-idle" }).click();
    await page.keyboard.press("Alt+ArrowDown");
    await expect(page).toHaveURL(/a-m6-blocked/);
    await page.keyboard.press("Alt+ArrowDown");
    await expect(page).toHaveURL(/a-m4-bg/);
    await page.keyboard.press("Alt+ArrowDown");
    await expect(page).toHaveURL(/a-m3-working/);
    await page.keyboard.press("Alt+ArrowDown");
    await expect(page).toHaveURL(/a-m2-idle/);
    // Skips closed Stopped (which now also holds the seen a-m5-failed) and wraps to a-6-working.
    await page.keyboard.press("Alt+ArrowDown");
    await expect(page).toHaveURL(/a-6-working/);
  });
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("Managed fold fits one line, and Back from an open managed agent focuses the Managed fold heading", async ({
    page,
  }) => {
    await open(page, "/a/box:host/a-m2-idle");
    await expect(page.getByTestId("back-agents")).toBeVisible();
    await page.getByTestId("back-agents").click();
    await expect(managedFold(page)).toBeVisible();
    await expect(managedFold(page)).toHaveText("Managed · 4 · 2 working");
    expect(await names(page)).toEqual(visibleOutside);
    // Focus lands cleanly on the Managed fold button rather than getting lost.
    await expect(managedFold(page)).toBeFocused();
    // Single-line heading on 390px phone viewport (no wrapping).
    const box = (await managedFold(page).boundingBox())!;
    expect(box.height).toBeLessThanOrEqual(52);
  });

  test("unseen failed managed agent stays outside until opened and left, then folds into Stopped and focuses Stopped", async ({
    page,
  }) => {
    await open(page);
    expect(await names(page)).toEqual(visibleOutside);
    await rows(page).filter({ hasText: "a-m5-failed" }).click();
    await expect(page.getByTestId("start-failed")).toBeVisible();
    await page.getByTestId("back-agents").click();
    await expect(stoppedFold(page)).toHaveText("Stopped · 3");
    await expect(managedFold(page)).toHaveText("Managed · 4 · 2 working");
    expect(await names(page)).toEqual(["a-6-working", "a-2-idle"]);
    await expect(stoppedFold(page)).toBeFocused();
  });
});
