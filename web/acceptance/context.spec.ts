import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Agent } from "../shared/protocol.ts";

// How full an agent's context is: always in ⋯ where known, in the header from 75%.

const url = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const header = (page: Page) => page.locator(".conv-title .meta");
const inMore = (page: Page) => page.locator(".sheet-context");
const full = (used: number) => ({ context: { used, limit: 200_000 } });
// Sent as the hub sends an agent without one: the field is left out.
const gone = { context: null } as unknown as Partial<Agent>;
const tell = (page: Page, change: Partial<Agent>) =>
  page.evaluate(
    (change) => window.__mockHub!.boxScene("a-2-idle", change),
    change,
  );
async function open(page: Page, change: Partial<Agent> = {}) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(header(page)).toContainText("Idle");
  await tell(page, change);
}
const more = (page: Page) =>
  page.getByRole("button", { name: "More", exact: true }).click();

test("⋯ says it, and the header only from 75%", async ({ page }) => {
  await open(page, full(124_900));
  await expect(header(page)).not.toContainText("Context");
  await more(page);
  await expect(inMore(page)).toHaveText("Context 62% full · 124k of 200k");
  await page.keyboard.press("Escape");
  await tell(page, full(164_000));
  await expect(header(page)).toContainText("· Context 82% full");
  // Past where it compacts, it's full and no more.
  await tell(page, full(210_000));
  await expect(header(page)).toContainText("Context 100% full");
});

test("where it isn't known, nothing is shown", async ({ page }) => {
  await open(page);
  await more(page);
  await expect(
    page.getByRole("heading", { name: "Jump to prompt" }),
  ).toBeVisible();
  await expect(inMore(page)).toHaveCount(0);
  await page.keyboard.press("Escape");
  await tell(page, full(164_000));
  await expect(header(page)).toContainText("Context 82% full");
  // As after a compaction.
  await tell(page, gone);
  await expect(header(page)).not.toContainText("Context");
  await more(page);
  await expect(
    page.getByRole("heading", { name: "Jump to prompt" }),
  ).toBeVisible();
  await expect(inMore(page)).toHaveCount(0);
});

test("an open ⋯ keeps its rows where they are", async ({ page }) => {
  await open(page);
  await more(page);
  const heading = page.getByRole("heading", { name: "Jump to prompt" });
  await expect(heading).toBeVisible();
  // The sheet has arrived.
  await page.waitForTimeout(650);
  const at = (await heading.boundingBox())!.y;
  // One that comes while it's open waits for the next opening.
  await tell(page, full(124_000));
  await expect(inMore(page)).toHaveCount(0);
  expect((await heading.boundingBox())!.y).toBe(at);
  await page.keyboard.press("Escape");
  await more(page);
  await expect(inMore(page)).toHaveText("Context 62% full · 124k of 200k");
  await page.waitForTimeout(650);
  const then = (await heading.boundingBox())!.y;
  await tell(page, full(150_000));
  await expect(inMore(page)).toHaveText("Context 75% full · 150k of 200k");
  // And one that goes leaves its last words.
  await tell(page, gone);
  await expect(header(page)).not.toContainText("Context");
  await expect(inMore(page)).toHaveText("Context 75% full · 150k of 200k");
  expect((await heading.boundingBox())!.y).toBe(then);
});

test.describe("on the narrowest phone", () => {
  test.use({
    viewport: { width: 320, height: 640 },
    hasTouch: true,
    isMobile: true,
  });
  test("it's cut last, with …, and the state never", async ({ page }) => {
    await open(page, full(164_000));
    const near = header(page).locator(".context-near");
    const cut = (part = near) =>
      part.evaluate((el) => el.scrollWidth > el.clientWidth);
    const inside = async () => {
      const line = (await header(page).boundingBox())!,
        part = (await near.boundingBox())!;
      return part.x + part.width <= line.x + line.width + 0.5;
    };
    // Where it fits, it is whole.
    await expect(near).toHaveText("· Context 82% full");
    expect(await cut()).toBe(false);
    await tell(page, {
      ...full(200_000),
      status: "working",
      turnStartedAt: 1794016800000 - 59 * 60_000, // by the mock hub's clock
      background: { agents: 2, commands: 1 },
    });
    await expect(header(page)).toContainText("Working · 59m");
    await expect(near).toHaveText("· Context 100% full");
    expect(await inside()).toBe(true);
    expect(await cut()).toBe(true);
    const state = header(page).locator(".status");
    expect(await cut(state)).toBe(false);
  });
});
