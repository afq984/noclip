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
      /^\s*What this device saw at \d+:\d+\. Later messages may be\s+missing\.\s*$/,
    ],
    ["queue_full", "Trying again. What this device saw at"],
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

test("a stopped box explains what this device has and offers Start once", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => {
    const h = (document.querySelector("hub-app") as any).hub;
    h.boxes = [
      {
        ...h.boxes[0],
        box: "b-1",
        kind: "box",
        label: "shop",
        phase: "stopped",
        router: undefined,
        reason: undefined,
      },
    ];
    h.agents = h.agents.map((a: any) =>
      a.term === "a"
        ? {
            ...a,
            status: "idle",
            driver: { state: "stopped", run: "r", resume: true },
          }
        : a,
    );
  });
  const refuse = () =>
    receive(page, {
      t: "err",
      re: true,
      code: "box_unavailable",
      msg: "box_unavailable",
    });
  await refuse();
  const start = page.getByRole("button", { name: "Start box…" });
  await expect(page.getByTestId("transcript")).toContainText(
    "Box shop is stopped, and nothing of this conversation is on this device. Start the box to read it.",
  );
  await expect(start).toBeVisible();
  await answer(page, { state: "ended" });
  await refuse();
  const note = page.locator(".away-note");
  await expect(note).toHaveText(
    /^\s*What this device saw at \d+:\d+\. Later messages may be\s+missing\.\s*$/,
  );
  await expect(start).toBeVisible();
  await page.evaluate(() => {
    const h = (document.querySelector("hub-app") as any).hub;
    delete h.page.seenAt;
    h.page.events[0].ts = new Date(2023, 11, 28, 14).toISOString();
    h.pages = new Map(h.pages);
  });
  await expect(note).toHaveText(
    "This device's copy goes up to 28 Dec 2023. Later messages may be missing.",
  );
  await answer(page, { state: "live" });
  await expect(note).toHaveCount(0);
});
