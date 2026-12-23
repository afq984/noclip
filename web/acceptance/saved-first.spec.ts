import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Create, Start and Resume are saved before the app says they're under way: a reload loses
// nothing it has said it's doing.

/** Holds back every write to the app's store: a write transaction opened before them, and kept
 * busy, has the app's wait behind it. A reload drops them, as it drops one not yet done. */
const holdWrites = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<void>((resolve, reject) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onerror = () => reject(open.error);
        open.onsuccess = () => {
          const store = open.result
            .transaction("data", "readwrite")
            .objectStore("data");
          const w = window as unknown as { holding: boolean };
          w.holding = true;
          const busy = () => {
            if (w.holding) store.get("").onsuccess = busy;
          };
          busy();
          resolve();
        };
      }),
  );
const letWrites = (page: Page) =>
  page.evaluate(() => {
    (window as unknown as { holding: boolean }).holding = false;
  });
/** Long enough for a press to show, were it shown before its write. */
const shows = 300;

test("a Create says Creating… once it's saved, and a reload keeps it", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const row = page.getByRole("button", { name: "+ New box" });
  await row.click();
  const dialog = page.getByRole("dialog", { name: "New box" });
  await dialog.getByLabel("Name").fill("api");
  // A sheet ignores taps while it arrives.
  await page.waitForTimeout(650);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await holdWrites(page);
  const create = dialog.locator('button[type="submit"]');
  await create.click();
  await create.click();
  await page.waitForTimeout(shows);
  await expect(create).toHaveText("Create box");
  await expect(row).not.toContainText("Creating…");
  await letWrites(page);
  await expect(create).toContainText("Creating…");
  // The mock hub starts over with the page; the app's saved Create stays.
  await page.reload();
  await expect(page.getByTestId("box-group")).toHaveCount(1);
});

test("a Start says Starting… once it's saved, and its message is never lost", async ({
  page,
}) => {
  const url = "/?mock=1&scenario=box-host";
  await page.goto(url);
  const screen = page.getByTestId("new-agent");
  const field = screen.getByRole("textbox", { name: "Message" });
  const start = screen.getByRole("button", { name: /^Start(ing…)?$/ });
  const write = async () => {
    await page.getByRole("button", { name: "New agent" }).click();
    await screen.getByRole("button", { name: /Home/ }).click();
  };
  await write();
  await field.fill("Look around");
  await holdWrites(page);
  await start.click();
  await page.waitForTimeout(shows);
  await expect(start).toHaveText("Start");
  // Reloaded before the write: nothing was said, and the message is still the draft.
  await page.goto(url);
  await write();
  await expect(field).toHaveValue("Look around");
  await holdWrites(page);
  await start.click();
  await page.waitForTimeout(shows);
  await expect(start).toHaveText("Start");
  await expect(screen).toBeVisible();
  await letWrites(page);
  await expect(screen).toHaveCount(0);
  await expect(
    page.getByRole("log", { name: "Conversation transcript" }),
  ).toContainText("Look around");
});

test("a Resume says Resuming… once it's saved", async ({ page }) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-ended",
  );
  const resume = page.getByTestId("resume");
  await expect(resume).toHaveText("Resume");
  await holdWrites(page);
  await resume.click();
  await page.waitForTimeout(shows);
  await expect(resume).toHaveText("Resume");
  await expect(resume).toHaveAttribute("aria-disabled", "false");
  await letWrites(page);
  await expect(resume).toHaveCount(0);
});
