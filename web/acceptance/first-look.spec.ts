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
  // One with nothing to say has its folder there, so its name is where the others' are.
  await expect(row(page, "a-2-idle").locator(".row-folder")).toBeVisible();
  // A lone "~" would look like a stray mark.
  await expect(row(page, "a-2-idle").locator(".row-folder")).toHaveText("Home");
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

test("on a phone every row has two lines, the folder where there's nothing else to say", async ({
  newPage,
}) => {
  const show = async (options: object) => {
    const page = await newPage(options);
    await page.route("**/fixtures/agents.json", async (route) => {
      const response = await route.fetch();
      const list = await response.json();
      for (const a of list.agents) a.cwd = `/home/me/src/${a.term}`;
      await route.fulfill({ response, json: list });
    });
    await page.goto("/?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    return page;
  };
  const phone = await show({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  // "permission" is in Needs you with its question, so its group row has only its state.
  const short = phone.locator(
    '.machine-groups [data-agent="devbox/permission"]',
  );
  await expect(short.locator(".row-folder")).toHaveText(
    "/home/me/src/permission",
  );
  await expect(short.locator(".row-folder")).toBeVisible();
  // How far each name stands from its row's top.
  const names = await phone
    .locator('[data-testid="agent-row"]')
    .evaluateAll((rows) =>
      rows
        .filter((row) => row.getClientRects().length)
        .map((row) =>
          Math.round(
            row.querySelector(".row-name")!.getBoundingClientRect().top -
              row.getBoundingClientRect().top,
          ),
        ),
    );
  expect(new Set(names).size).toBe(1);
  // At a desk those rows stay short.
  const desk = await show({ viewport: { width: 1106, height: 723 } });
  const row = desk.locator('.machine-groups [data-agent="devbox/permission"]');
  await expect(row.locator(".row-folder")).toBeHidden();
  const two = desk.locator('[data-testid="agent-row"]:has(.row-line2)').first();
  expect((await row.boundingBox())!.height).toBeLessThan(
    (await two.boundingBox())!.height,
  );
});
