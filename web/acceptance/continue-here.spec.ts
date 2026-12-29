import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { BoxFailure } from "../shared/mock-box-hub.ts";

// Going on with an old conversation as a host agent.

const now = 1794016800000;
/** A hub with no terminal connected, and one old conversation of this computer's. */
async function old(page: Page, offer: object | null) {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        agents: [],
        history: [
          {
            m: "local",
            key: "claude/fixture",
            kind: "claude",
            term: "t-old",
            title: "Fix the flaky test",
            cwd: "~/s",
            firstSeenAt: now - 4000,
            lastSeenAt: now - 3000,
            live: false,
            open: true,
            ...(offer ? { continue: offer } : {}),
          },
        ],
      },
    });
  });
}
const host = { box: "host" };
const open = async (page: Page, offer: object | null = host) => {
  await old(page, offer);
  await page.goto("/c/local/claude/fixture?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("event").first()).toBeVisible();
};
const button = (page: Page) => page.getByTestId("continue");
const field = (page: Page) => page.getByTestId("composer-input");
const line = (page: Page) => page.locator("#composer-hint");
const refusal = (page: Page) => page.locator("#composer-refusal");
const fail = (page: Page, failure: BoxFailure) =>
  page.evaluate((f) => window.__mockHub!.failNextBox(f), failure);
const starts = (page: Page) =>
  page.evaluate(() =>
    window
      .__mockHub!.inspect()
      .agents.filter((a) => a.m === "box:host")
      .map((a) => a.conv?.key),
  );

for (const [device, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("as the page changes to the agent's, nothing fails", async ({
      page,
    }) => {
      const errors: string[] = [];
      page.on("pageerror", (e) => errors.push(e.stack ?? String(e)));
      await open(page);
      await button(page).click();
      await expect(page).toHaveURL(/\/a\/box:host\/a-mock/);
      await expect(page.getByTestId("event").first()).toBeVisible();
      await expect(page.locator(".msg-user").first()).not.toBeEmpty();
      expect(errors).toEqual([]);
    });

    test("Continue here makes the page the agent's, with what was typed", async ({
      page,
    }) => {
      await open(page);
      await expect(page.locator(".conv-title .name")).toHaveText(
        "Fix the flaky test",
      );
      await expect(page.locator(".continue-note")).toHaveText(
        "Goes on as a host agent: it can do anything you can, without asking. Commands from the terminal don’t come along.",
      );
      await expect(line(page)).toHaveText("Continue here to send");
      await field(page).fill("and add a test");
      await field(page).press("Enter");
      await expect(page.getByTestId("composer-send")).toBeDisabled();
      await button(page).click();
      await expect(page).toHaveURL(/\/a\/box:host\/a-mock/);
      await expect(page.getByTestId("event").first()).toBeVisible();
      await expect(field(page)).toHaveValue("and add a test");
      await expect(page.locator(".conv-title .name")).toHaveText(
        "Fix the flaky test",
      );
      await expect(button(page)).toHaveCount(0);
      // Nothing was sent by itself.
      expect(
        await page.evaluate(() => window.__mockHub!.inspect().sends),
      ).toEqual([]);
      expect(await starts(page)).toContain("claude/fixture");
    });
  });

test("a second tap starts no second agent", async ({ page }) => {
  await open(page);
  const before = (await starts(page)).length;
  await button(page).dblclick();
  await expect(page).toHaveURL(/\/a\/box:host\//);
  expect((await starts(page)).length).toBe(before + 1);
});

test("a conversation that another tap has taken opens that agent", async ({
  page,
}) => {
  await open(page);
  await fail(page, "session_taken");
  await field(page).fill("kept");
  await button(page).click();
  await expect(page).toHaveURL(/\/a\/box:host\//);
  await expect(field(page)).toHaveValue("kept");
  await expect(page.getByText(/Can’t continue|couldn’t/i)).toHaveCount(0);
});

for (const [failure, words, label] of [
  [
    "session_held",
    "Still open in another program, perhaps in a terminal. End it there first. Commands still running there end too.",
    "Continue here",
  ],
  [
    "scan_incomplete",
    "noclip couldn’t check every program. If it’s still open somewhere, messages can get lost.",
    "Continue anyway",
  ],
  [
    "scan_failed",
    "Can’t continue: noclip couldn’t check whether it’s open somewhere else.",
    "Continue here",
  ],
] as const)
  test(`a refusal says why: ${failure}`, async ({ page }) => {
    await open(page);
    await fail(page, failure);
    await button(page).click();
    await expect(refusal(page)).toHaveText(words);
    await expect(button(page)).toHaveText(label);
    // In place of what was said before the tap, and the line keeps to what's short.
    await expect(page.getByText("Goes on as a host agent")).toHaveCount(0);
    await expect(line(page)).toHaveText(
      label === "Continue anyway" ? "" : "Continue here to send",
    );
    // And it can be asked again.
    await button(page).click();
    await expect(page).toHaveURL(/\/a\/box:host\//);
  });

test("an agent that never shows up in the list doesn't keep the button busy", async ({
  page,
}) => {
  await page.clock.install({ time: now });
  await open(page);
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: { t: string }): unknown };
    };
    const ask = hub.askRequest;
    hub.askRequest = (message) => {
      if (message.t !== "agent.start") return ask.call(hub, message);
      hub.askRequest = ask;
      return Promise.resolve({ t: "ok", box: "host", agent: "a-gone" });
    };
  });
  await button(page).click();
  await expect(button(page)).toHaveText("Continuing…");
  await page.clock.runFor(31_000);
  await expect(button(page)).toHaveText("Continue here");
});

test("offline it's off, and nothing is asked", async ({ page }) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(button(page)).toBeDisabled();
});

test("with host agents off it says what turns them on", async ({ page }) => {
  await open(page, { why: "host_off" });
  await expect(page.locator(".ended")).toContainText("Read only");
  await expect(page.locator(".ended")).toContainText(
    "To continue it here, turn on host agents in noclip.toml.",
  );
  await expect(button(page)).toHaveCount(0);
  await expect(field(page)).toHaveCount(0);
});

test("a conversation that can't go on is only read", async ({ page }) => {
  await open(page, null);
  await expect(page.locator(".ended")).toContainText("Read only");
  await expect(button(page)).toHaveCount(0);
});
