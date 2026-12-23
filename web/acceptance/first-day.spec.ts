import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// The first day (tasks/first-day-ux.md): how to begin, and where the cursor is after Send.

const desk = { width: 1280, height: 800 };
const phone = { width: 390, height: 844 };

/** A hub that nothing has run on yet, with a host or one box in the state named. */
async function firstDay(page: Page, box = "host") {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), agents: [] },
    });
  });
  await page.goto(`/?mock=1&scenario=box-${box}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const newAgent = (page: Page) =>
  page.getByRole("button", { name: /^New agent/ }).filter({
    hasText: "New agent",
  });

for (const [what, viewport] of [
  ["a desk", desk],
  ["a phone", phone],
] as const)
  test(`with no agents, one button says how to begin, on ${what}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await firstDay(page);
    const button = page
      .getByRole("button", { name: /^New agent/ })
      .filter({ hasText: "New agent" });
    await expect(button).toBeVisible();
    await expect(page.getByText("Pick an agent")).toHaveCount(0);
    await expect(page.getByText("No agents running")).toHaveCount(0);
    const box = (await button.boundingBox())!;
    const middle = box.x + box.width / 2;
    if (viewport === desk) expect(middle).toBeGreaterThan(desk.width / 2);
    else expect(middle).toBeCloseTo(phone.width / 2, -1);
    await button.click();
    await expect(page.getByTestId("new-agent")).toBeVisible();
  });

// Whether the button shows, and whether it can be pressed, by the only box's state.
for (const [box, shown] of [
  ["running", "enabled"],
  ["starting", "disabled"],
  ["recovering", "disabled"],
  ["stopped", "none"],
  ["failed", "none"],
  ["stalled", "none"],
  ["restart", "none"],
] as const)
  test(`New agent on an empty hub whose box is ${box}: ${shown}`, async ({
    page,
  }) => {
    await page.setViewportSize(desk);
    await firstDay(page, box);
    if (shown === "none") {
      await expect(page.getByText("Pick an agent")).toBeVisible();
      await expect(newAgent(page)).toHaveCount(0);
    } else {
      await expect(newAgent(page)).toBeVisible();
      await expect(newAgent(page)).toBeEnabled({
        enabled: shown === "enabled",
      });
    }
  });

test("offline, New agent can't be pressed", async ({ page }) => {
  await page.setViewportSize(desk);
  await firstDay(page);
  await expect(newAgent(page)).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(newAgent(page)).toBeDisabled();
});

test("the empty pane says nothing before the list has arrived", async ({
  page,
}) => {
  await page.setViewportSize(desk);
  await firstDay(page);
  await page.evaluate(() => {
    const app = document.querySelector("hub-app") as unknown as {
      hub: { ready: boolean };
    };
    app.hub.ready = false;
  });
  await expect(page.locator(".desktop-empty")).toHaveText("");
});

test("with agents, the empty screen is as before", async ({ page }) => {
  await page.setViewportSize(desk);
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByText("Pick an agent")).toBeVisible();
  await expect(page.locator(".empty-first")).toHaveCount(0);
});

test("a hub that can start no agent says what it said before", async ({
  page,
}) => {
  await page.setViewportSize(desk);
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), agents: [] },
    });
  });
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByText("No agents running")).toBeVisible();
  await expect(page.getByText("Pick an agent")).toBeVisible();
});

for (const [what, viewport, touch] of [
  ["a desk", desk, false],
  ["a phone", phone, true],
] as const)
  test.describe(what, () => {
    test.use({ viewport, hasTouch: touch, isMobile: touch });
    test(`the cursor ${touch ? "leaves the field" : "stays in the field"} after Send on ${what}`, async ({
      page,
    }) => {
      await page.goto("/a/local/claude?mock=1");
      await expect(page.getByTestId("app-ready")).toBeVisible();
      const field = page.getByTestId("composer-input");
      await field.fill("first words");
      const send = page.getByTestId("composer-send");
      await (touch ? send.tap() : send.click());
      await expect(field).toHaveValue("");
      if (touch) await expect(field).not.toBeFocused();
      else {
        await expect(field).toBeFocused();
        await page.keyboard.type("and the next");
        await expect(field).toHaveValue("and the next");
      }
    });
  });
