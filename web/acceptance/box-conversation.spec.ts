import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

const key = "claude/s";

/** The mock serves no box conversation: the test gives the app a box agent and says what the
 * hub would. */
async function open(page: Page) {
  await page.goto("/?mock=1&scenario=boxes");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate((key) => {
    history.pushState(null, "", "/a/box:b-1/a?mock=1&scenario=boxes");
    const hub = (document.querySelector("hub-app") as any).hub;
    hub.agents = [
      ...hub.agents,
      {
        m: "box:b-1",
        term: "a",
        box: { box: "b-1", agent: "a" },
        kind: "claude",
        name: "boxed",
        status: "unknown",
        transcript: true,
        conv: { key, liveness: "live" },
      },
    ];
    hub.route = "/a/box:b-1/a";
    hub.openRoute();
  }, key);
  // The mock knows no such agent.
  await expect(page.getByTestId("transcript")).toContainText(
    "could not be found",
  );
}

const receive = (page: Page, message: object) =>
  page.evaluate((message) => {
    const hub = (document.querySelector("hub-app") as any).hub;
    hub.receive({ ...message, re: (message as any).re && hub.opened.id });
  }, message);

const answer = (page: Page, liveness: object) =>
  receive(page, {
    t: "conv.page",
    m: "box:b-1",
    key,
    stream: { key, gen: "g", pv: "box" },
    liveness,
    events: [
      { id: "1:0", kind: "user", source: "prompt", text: "Run the tests" },
    ],
    start: "k:g:1",
    cursor: "live:0",
    fromStart: true,
    more: false,
    reset: { reason: "replaced" },
  });

test("a saved page says why it isn't current", async ({ page }) => {
  await open(page);
  await answer(page, { state: "live" });
  const transcript = page.getByTestId("transcript");
  await expect(transcript).toContainText("Run the tests");
  for (const [code, says] of [
    [
      "box_unavailable",
      "The box can’t be read right now · showing a saved copy",
    ],
    ["queue_full", "Trying again · showing a saved copy"],
  ]) {
    await receive(page, { t: "err", re: true, code, msg: code });
    await expect(page.locator(".away-note")).toContainText(says!);
  }
  await answer(page, { state: "live" });
  await expect(page.locator(".away-note")).toHaveCount(0);
});

test("held-back live text is said", async ({ page }) => {
  await open(page);
  const held = page.getByText("Live text is held back until the turn ends.");
  await answer(page, { state: "live", reason: "limited" });
  await expect(held).toBeVisible();
  await answer(page, { state: "live" });
  await expect(held).toHaveCount(0);
});
