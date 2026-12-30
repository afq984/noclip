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

// The widest state the header shows as a rule, with counts to give way beside it.
const widest = {
  status: "working" as const,
  turnStartedAt: 1794016800000 - 3_599_000, // by the mock hub's clock
  background: { agents: 2, commands: 1 },
};
for (const [width, short] of [
  [320, true],
  [360, true], // 2 px short of holding them
  [390, false],
] as const)
  test.describe(`on a ${width} px phone`, () => {
    test.use({
      viewport: { width, height: 640 },
      hasTouch: true,
      isMobile: true,
    });
    test(`it says ${short ? "the share alone" : "Context"}, and the number is whole`, async ({
      page,
    }) => {
      await open(page, full(200_000));
      const near = header(page).locator(".context-near");
      const cut = (part = near) =>
        part.evaluate((el) => el.scrollWidth > el.clientWidth);
      const word = () =>
        near
          .locator(".context-word")
          .evaluate((el) => el.getBoundingClientRect().width > 1);
      // The same words in a short state as in the widest.
      for (const change of [{}, widest]) {
        await tell(page, { ...full(200_000), ...change });
        if (change === widest)
          await expect(header(page)).toContainText("Working · 59m");
        // Read out in full either way.
        await expect(near).toHaveText("· Context 100% full");
        expect(await word()).toBe(!short);
        expect(await cut()).toBe(false);
        expect(await cut(header(page).locator(".status"))).toBe(false);
        const line = (await header(page).boundingBox())!,
          part = (await near.boundingBox())!;
        expect(part.x + part.width).toBeLessThanOrEqual(
          line.x + line.width + 0.5,
        );
      }
    });
  });

test.describe("counts on narrow phones", () => {
  test.use({
    viewport: { width: 360, height: 640 },
    hasTouch: true,
    isMobile: true,
  });
  test("they show cut where enough fits, else nothing of them", async ({
    page,
  }) => {
    await open(page, full(200_000));
    const counts = header(page).locator(".beside > .counts");
    // Whether any of the words is inside the line they belong to.
    const seen = () =>
      counts.evaluate(
        (el) =>
          el.getBoundingClientRect().top <
          el.parentElement!.getBoundingClientRect().bottom - 1,
      );
    // A short state leaves them room, cut.
    await tell(page, {
      ...full(200_000),
      background: { agents: 2, commands: 1 },
    });
    await expect(counts).toContainText("2 subagents");
    expect(await seen()).toBe(true);
    expect(await counts.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(
      true,
    );

    const noCountsOrGap = async () => {
      expect(await seen()).toBe(false);
      // And no hole where they were.
      const [state, near] = await Promise.all(
        [".status", ".context-near"].map(
          async (part) => (await header(page).locator(part).boundingBox())!,
        ),
      );
      expect(near!.x - state!.x - state!.width).toBeLessThanOrEqual(4.5);
    };
    // Expanding “Context” must not push the counts off the line.
    for (const width of [367, 368, 369, 370, 371]) {
      await page.setViewportSize({ width, height: 640 });
      expect(await seen()).toBe(true);
    }
    // At 320 px even the short state leaves only a stub.
    await page.setViewportSize({ width: 320, height: 640 });
    await noCountsOrGap();
    await page.setViewportSize({ width: 360, height: 640 });
    // At 360 px the widest state still takes that space.
    await tell(page, { ...full(200_000), ...widest });
    await expect(header(page)).toContainText("Working · 59m");
    await noCountsOrGap();
  });
});
