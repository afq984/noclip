import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// A box or host agent's open question, to read only (tasks/first-day-ux-2.md, point 1).

const card = (page: Page) =>
  page.getByRole("region", { name: "The agent asks" });
const field = (page: Page) => page.getByTestId("composer-input");
const hint = (page: Page) => page.locator("#composer-hint");
const how = "Can’t be answered here yet. Press Stop, then write your answer.";

async function open(page: Page) {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(card(page)).toBeVisible();
}

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("the questions and their options stand above the field", async ({
    page,
  }) => {
    await open(page);
    for (const text of ["Which generator?", "Which theme?", "One", "Two", how])
      await expect(card(page)).toContainText(text);
    // To read only, and nothing says when a message would go in.
    await expect(card(page).locator("input, button")).toHaveCount(0);
    await expect(hint(page)).toHaveCount(0);
    await expect(page.getByTestId("composer-stop")).toBeVisible();
    await field(page).fill("The first.");
    await expect(page.getByTestId("composer-send")).toBeEnabled();
    await expect(hint(page)).toHaveCount(0);
  });

  test("long ones scroll, the line under them stays, and what's left out is counted", async ({
    page,
  }) => {
    await open(page);
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-scenario", {
        questions: [
          {
            id: "q-long",
            since: 0,
            parts: [
              {
                header: "Theme",
                question: "<img src=x onerror=alert(1)> Which? ".repeat(30),
                multiple: true,
                options: [
                  { label: "A", description: "x".repeat(300) },
                  { label: "B" },
                ],
              },
            ],
            moreParts: 2,
            clipped: true,
          },
        ],
        moreQuestions: 1,
      }),
    );
    await expect(card(page)).toContainText("<img src=x");
    await expect(card(page).locator("img")).toHaveCount(0);
    for (const text of [
      "and 2 more",
      "Shortened to fit.",
      "and 1 more question",
    ])
      await expect(card(page)).toContainText(text);
    await expect(card(page).getByText(how)).toBeInViewport();
    await expect(field(page)).toBeInViewport();
    const box = (await card(page).boundingBox())!;
    expect(box.height).toBeLessThanOrEqual(844 * 0.4 + 1);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(390);
  });
});

test("where there's no Stop, it isn't asked for", async ({ page }) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      driver: { state: "live", run: "j-scenario", reason: "stalled" },
    }),
  );
  await expect(card(page)).toContainText("Can’t be answered here yet.");
  await expect(card(page)).not.toContainText("Press Stop");
  // The hold is still said.
  await expect(hint(page)).toContainText("noclip can't follow this agent");
});

test("it goes when the question does", async ({ page }) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      questions: [],
      status: "working",
    }),
  );
  await expect(card(page)).toHaveCount(0);
});
