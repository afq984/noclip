import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Newest first in a group, and rows that stay under the finger (tasks/first-day-ux-5.md, 1).

const list = (page: Page) => page.getByTestId("agents-list");
const rows = (page: Page) =>
  list(page).locator(".machine-groups [data-testid=agent-row]");
const row = (page: Page, term: string) =>
  list(page).locator(`.machine-groups [data-agent="box:host/${term}"]`);
const top = async (page: Page, term: string) =>
  (await row(page, term).boundingBox())!.y;
/** Copies of a listed agent, `a-<ms in hex>-x` as the hub names them: a greater `n` is newer. */
const add = (page: Page, ...ns: number[]) => upsert(page, ns);
/** `resumed`, in ms, is when the hub says their run started. */
const upsert = (page: Page, ns: number[], resumed?: number) =>
  page.evaluate(
    ([ns, resumed]) => {
      const like = window
        .__mockHub!.inspect()
        .agents.find((a) => a.term === "a-2-idle")!;
      window.__mockHub!.upsert(
        ns.map((n) => {
          const term = `a-${n.toString(16).padStart(12, "0")}-x`;
          return {
            ...like,
            term,
            name: `agent ${n}`,
            label: `agent ${n}`,
            box: { box: "host", agent: term },
            ...(resumed
              ? {
                  driver: { run: "j-again", state: "live", startedAt: resumed },
                }
              : {}),
          };
        }),
        [],
      );
    },
    [ns, resumed] as const,
  );
const id = (n: number) => `a-${n.toString(16).padStart(12, "0")}-x`;
const many = Array.from({ length: 20 }, (_, i) => i + 1);
async function open(page: Page, path = "/") {
  await page.goto(`${path}?mock=1&scenario=box-host-mixed`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(row(page, "a-2-idle")).toBeAttached();
}

test("the newest comes first, and a resumed one by the hub's time", async ({
  page,
}) => {
  await open(page);
  await add(page, 1000, 3000, 2000);
  const names = () =>
    rows(page)
      .locator(".row-name")
      .filter({ hasText: /^agent / })
      .allInnerTexts();
  await expect.poll(names).toEqual(["agent 3000", "agent 2000", "agent 1000"]);
  await upsert(page, [1000], 5000);
  await expect.poll(names).toEqual(["agent 1000", "agent 3000", "agent 2000"]);
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 600 } });

  test("an agent that comes while the list is scrolled down moves no row", async ({
    page,
  }) => {
    await open(page);
    await add(page, ...many);
    await expect(row(page, id(20))).toBeAttached();
    await row(page, id(8)).scrollIntoViewIfNeeded();
    // Past the moment in which the list is busy.
    await page.waitForTimeout(1200);
    const before = await top(page, id(8));
    await add(page, 100);
    await expect(row(page, id(100))).toBeAttached();
    expect(await top(page, id(8))).toBeCloseTo(before, 0);
  });
});

test.describe("with a group below, on a phone", () => {
  test.use({ viewport: { width: 390, height: 600 } });

  test("opening and folding the stopped ones moves their heading nowhere", async ({
    page,
  }) => {
    await open(page);
    await add(page, 1, 2, 3, 4);
    await page.evaluate(() => {
      const hub = window.__mockHub!;
      const like = hub.inspect().agents.find((a) => a.term === "a-2-idle")!;
      hub.upsert(
        Array.from({ length: 12 }, (_, i) => ({
          ...like,
          term: `b-${i}`,
          name: `other ${i}`,
          box: { box: "b2", agent: `b-${i}` },
          m: "box:b2",
        })),
        [{ box: "b2", label: "two", harnesses: ["claude"], phase: "running" }],
      );
    });
    const stopped = list(page).locator(".stopped-fold").first();
    await stopped.evaluate((el) => {
      el.scrollIntoView({ block: "start" });
    });
    const scroll = list(page).locator(".list-scroll");
    expect(await scroll.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
    await page.waitForTimeout(1200);
    const at = async () => (await stopped.boundingBox())!.y;
    const before = await at();
    for (const open of ["true", "false"]) {
      await stopped.click();
      await expect(stopped).toHaveAttribute("aria-expanded", open);
      expect(await at()).toBeCloseTo(before, 0);
      await page.waitForTimeout(700);
    }
  });
});

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1280, height: 600 } });

  test("an opened agent's row is brought into view, once", async ({ page }) => {
    await open(page);
    await add(page, ...many);
    await expect(row(page, id(1))).not.toBeInViewport();
    await page.evaluate(
      (path) => {
        history.pushState(null, "", path);
        dispatchEvent(new PopStateEvent("popstate"));
      },
      `/a/box:host/${id(1)}?mock=1&scenario=box-host-mixed`,
    );
    await expect(row(page, id(1))).toBeInViewport();
    const scroll = list(page).locator(".list-scroll");
    await scroll.hover();
    await page.mouse.wheel(0, -5000);
    await expect(row(page, id(1))).not.toBeInViewport();
    // A change of the list doesn't go back to it.
    await add(page, 100);
    await expect(row(page, id(100))).toBeAttached();
    await expect(row(page, id(1))).not.toBeInViewport();
  });
});
