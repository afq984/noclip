import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// ⋯ of a conversation: a menu under its button at a desk, a sheet on a phone, with the same rows
// (docs/design/ui/design.md, More).

const url = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const desk = { width: 1106, height: 723 };
const phone = { width: 390, height: 844 };
const more = (page: Page) =>
  page.getByRole("button", { name: "More", exact: true });
const menu = (page: Page) => page.getByRole("dialog", { name: "Conversation" });
const row = (page: Page, name: string) =>
  menu(page).getByRole("button", { name, exact: true });
async function open(page: Page, size: typeof desk, prompts = 0) {
  await page.setViewportSize(size);
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeAttached();
  if (prompts) {
    await page.evaluate(
      (prompts) =>
        window.__mockHub!.appendEvents(
          "box:host",
          "claude/a-2-idle",
          Array.from({ length: prompts }, (_, i) => ({
            id: `${9000 + i}:0`,
            ts: new Date(1794016800000).toISOString(),
            kind: "user",
            source: "prompt",
            text:
              i % 2 ? `Prompt ${i}` : `Prompt ${i} ${"and more ".repeat(12)}`,
          })),
        ),
      prompts,
    );
    await expect(
      page.locator("hub-event", { hasText: `Prompt ${prompts - 1}` }),
    ).toBeVisible();
  }
  await more(page).click();
  await expect(menu(page)).toBeVisible();
}

test("at a desk the menu stands under its button, and nothing is dimmed", async ({
  page,
}) => {
  await open(page, desk);
  const button = (await more(page).boundingBox())!,
    box = (await menu(page).boundingBox())!;
  expect(box.x + box.width).toBeCloseTo(button.x + button.width, 0);
  expect(box.y - (button.y + button.height)).toBeCloseTo(4, 0);
  expect(box.width).toBe(320);
  await expect(page.locator(".sheet-backdrop")).toHaveCSS(
    "background-color",
    "rgba(0, 0, 0, 0)",
  );
  await expect(more(page)).toHaveAttribute("aria-expanded", "true");
  // With another width of the window it still stands there.
  await page.setViewportSize({ width: 1000, height: 723 });
  await expect
    .poll(async () => {
      const button = (await more(page).boundingBox())!,
        box = (await menu(page).boundingBox())!;
      return Math.round(box.x + box.width - button.x - button.width);
    })
    .toBe(0);
});

test("on a phone it is a sheet at the bottom", async ({ page }) => {
  await open(page, phone);
  const box = (await menu(page).boundingBox())!;
  expect([box.x, box.width, box.y + box.height]).toEqual([0, 390, 844]);
});

for (const [name, close] of [
  ["Escape", (page: Page) => page.keyboard.press("Escape")],
  ["a press beside it", (page: Page) => page.mouse.click(500, 600)],
] as const)
  test(`${name} closes the menu, and its button has the focus again`, async ({
    page,
  }) => {
    await open(page, desk);
    await close(page);
    await expect(menu(page)).toHaveCount(0);
    await expect(more(page)).toBeFocused();
    await expect(more(page)).toHaveAttribute("aria-expanded", "false");
  });

test("a sheet that a row opens gives the focus back to the button", async ({
  page,
}) => {
  await open(page, desk);
  await row(page, "Stop agent…").click();
  await expect(page.getByRole("dialog", { name: "Stop agent" })).toBeVisible();
  await expect(menu(page)).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(more(page)).toBeFocused();
});

test("the arrow keys go through the rows and around", async ({ page }) => {
  await open(page, desk);
  await page.keyboard.press("ArrowDown");
  await expect(row(page, "Rename")).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(row(page, "Stop agent…")).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(row(page, "Continue in a terminal…")).toBeFocused();
});

for (const size of [desk, phone])
  test(`nothing moves in it when the agent stops and a prompt comes, ${size.width} px`, async ({
    page,
  }) => {
    await open(page, size, 2);
    const places = () =>
      menu(page)
        .locator("button")
        .evaluateAll((all) =>
          all.map((el) => {
            const { x, y, width, height } = el.getBoundingClientRect();
            return [el.textContent!.trim(), x, y, width, height];
          }),
        );
    const before = await places();
    await page.evaluate(() => {
      window.__mockHub!.append("box:host", "claude/a-2-idle", "One more");
      window.__mockHub!.boxScene("a-2-idle", {
        status: "unknown",
        driver: { state: "stopped", run: "j-scenario", resume: true },
      });
    });
    await expect(row(page, "Stop agent…")).toBeDisabled();
    expect(await places()).toEqual(before);
  });

test("at a desk one line stands between the prompts and the menu's end", async ({
  page,
}) => {
  await open(page, desk);
  const prompts = menu(page).locator(".sheet-prompts"),
    end = menu(page).locator(".sheet-end");
  await expect(end).toHaveCSS("border-top-width", "1px");
  await expect(prompts).toHaveCSS("border-bottom-width", "0px");
  // As much room above the line as the other lines have: no empty band.
  const above = (await prompts.boundingBox())!;
  expect((await end.boundingBox())!.y).toBeCloseTo(above.y + above.height, 0);
});

test("opened before the first prompt, it stays without one", async ({
  page,
}) => {
  await page.setViewportSize(desk);
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await more(page).click();
  const none = menu(page).getByText("No prompts yet.");
  await expect(none).toBeVisible();
  const before = await menu(page).boundingBox();
  await page.evaluate(() =>
    window.__mockHub!.append("box:host", "claude/a-2-idle", "The first"),
  );
  await expect(
    page.locator("hub-event", { hasText: "The first" }),
  ).toBeVisible();
  await expect(none).toBeVisible();
  expect(await menu(page).boundingBox()).toEqual(before);
});

for (const size of [desk, phone, { width: 320, height: 640 }])
  test(`many prompts scroll by themselves, the newest in sight, ${size.width} px`, async ({
    page,
  }) => {
    await open(page, size, 60);
    await expect(row(page, "Stop agent…")).toBeInViewport({ ratio: 1 });
    await expect(row(page, "Prompt 59")).toBeInViewport({ ratio: 1 });
    // A row grows with its words: as much room above them as below.
    const room = await menu(page)
      .locator(".prompt-row")
      .evaluateAll((all) =>
        all.map((el) => {
          const words = el.querySelector("span")!.getBoundingClientRect(),
            { top, bottom } = el.getBoundingClientRect();
          return [words.top - top, bottom - words.bottom];
        }),
      );
    for (const [above, below] of room) {
      expect(above).toBeGreaterThanOrEqual(4);
      expect(above).toBeCloseTo(below!, 0);
    }
    const list = page.locator(".prompt-list"),
      rows = await menu(page).getByRole("button").allInnerTexts();
    await list.evaluate((el) => (el.scrollTop = 0));
    await expect(row(page, "Stop agent…")).toBeInViewport({ ratio: 1 });
    // What the hub sends meanwhile doesn't take it back to the newest.
    await page.evaluate(() => {
      window.__mockHub!.append("box:host", "claude/a-2-idle", "One more");
      window.__mockHub!.boxScene("a-2-idle", { name: "Another name" });
    });
    await expect(menu(page).locator("bdi").first()).toHaveText("Another name");
    expect(await list.evaluate((el) => el.scrollTop)).toBe(0);
    expect(
      (await menu(page).getByRole("button").allInnerTexts()).slice(1),
    ).toEqual(rows.slice(1));
  });
