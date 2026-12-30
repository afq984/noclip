import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// An agent that noclip has lost track of (api.md §2.9: `stalled`, `session_moved` and
// `output_unusable` while it's live or initializing). It may still be running, and only stopping
// it is left.

const agent = "/a/box:b-scenario/a-scenario?mock=1&scenario=box-";

const card = (page: Page) => page.getByTestId("lost-track");
const unknown = (page: Page) => page.getByTestId("outcome-unknown");
const meta = (page: Page) => page.locator(".conv-header .meta");
const hint = (page: Page) => page.locator("#composer-hint");
const row = (page: Page) =>
  page.locator('[data-testid="agent-row"][aria-current="page"]').first();
async function open(page: Page, scenario: string) {
  await page.goto(agent + scenario);
  await expect(page.getByTestId("composer-input")).toBeVisible();
}
/** The card's "Stop agent…", which opens the sheet that ⋯ opens. */
async function ask(page: Page) {
  await card(page).getByRole("button", { name: "Stop agent…" }).click();
  return page.getByRole("dialog", { name: "Stop agent" });
}
const stop = async (page: Page) =>
  (await ask(page)).getByRole("button", { name: "Stop agent" }).click();

for (const [scene, turn] of [
  ["agent-suspended", true],
  ["agent-stalled", false],
] as const) {
  test(`${scene} has its own card, not an unknown outcome`, async ({
    page,
  }) => {
    await open(page, scene);
    await expect(card(page)).toContainText(
      "noclip lost track of this agent. It may still be working. What it does now may not show here, and it gets no more messages. The conversation is kept: stop the agent, then send a message.",
    );
    await expect(unknown(page)).toHaveCount(0);
    await expect(meta(page)).toContainText("Lost track");
    await page.getByTestId("composer-input").fill("Hello?");
    await expect(hint(page)).toHaveText("Can't send: stop the agent first");
    await expect(page.getByTestId("composer-send")).toBeDisabled();
    await expect(await ask(page)).toContainText(
      "Ends the agent, in the middle of whatever it’s doing. The conversation stays, and a message resumes it.",
    );
  });

  test(`Stop from the card of ${scene} ends it, to be resumed`, async ({
    page,
  }) => {
    await open(page, scene);
    await stop(page);
    await expect(meta(page)).toContainText("Stopped");
    await expect(card(page)).toHaveCount(0);
    await expect(unknown(page)).toHaveCount(0);
    await expect(
      page.getByText("Last task stopped before it finished."),
    ).toHaveCount(turn ? 1 : 0);
    await expect(
      page.getByText("Part of its output may be missing."),
    ).toBeVisible();
    await expect(page.locator("#composer-hint")).toHaveText(
      "Send resumes the agent",
    );
  });
}

test("its row says what to do, on a phone too", async ({ page }) => {
  await open(page, "agent-suspended");
  await page.getByTestId("back-agents").click();
  const listed = page
    .locator('[data-testid="agent-row"][data-agent$="a-scenario"]')
    .first();
  await expect(listed).toContainText("Lost track");
  await expect(listed).toContainText("Stop it, then send a message");
});

test("while the Stop isn't listed yet, neither card shows, and a refused one brings it back", async ({
  page,
}) => {
  await open(page, "agent-suspended");
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await stop(page);
  await expect(hint(page)).toHaveText("Stopping…");
  await expect(meta(page)).toContainText("Stopping…");
  await expect(row(page)).toContainText("Stopping…");
  await expect(row(page)).not.toContainText("Stop it, then");
  await expect(card(page)).toHaveCount(0);
  await expect(unknown(page)).toHaveCount(0);
  await page.evaluate(() => {
    window.__mockHub!.failNextBox("box_unavailable");
    window.__mockHub!.holdBoxRequests(false);
  });
  await expect(card(page)).toBeVisible();
  await expect(meta(page)).toContainText("Lost track");
});

test("lost before it was ready, it's to be stopped and started again", async ({
  page,
}) => {
  await open(page, "agent-suspended-starting");
  await expect(card(page)).toContainText(
    "noclip lost track of this agent before it was ready. It may still be running, and it gets no messages. Stop it, then try again.",
  );
  await expect(unknown(page)).toHaveCount(0);
  await expect(meta(page)).toContainText("Lost track");
  await expect(row(page)).toContainText("Stop it, then try again");
  await stop(page);
  await expect(meta(page)).toContainText("Stopped");
  await expect(card(page)).toHaveCount(0);
  await expect(page.getByTestId("start-failed")).toContainText(
    "Stopped before it was ready.",
  );
  await expect(
    page.getByRole("button", { name: "Start again…" }),
  ).toBeVisible();
});

// The user stopped it mid-turn and resumed it: `userStopped` and the outcome are still that
// turn's while it comes up, and say nothing once noclip has lost track of it.
test("one lost as it was resumed after a Stop needs you, and isn't said to be stopped", async ({
  page,
}) => {
  await open(page, "agent-suspended-starting");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      driver: {
        state: "initializing",
        run: "j-scenario",
        reason: "output_unusable",
        userStopped: true,
      },
    }),
  );
  await expect(card(page)).toContainText("before it was ready");
  await expect(
    page.getByTestId("needs-you").locator('[data-agent$="a-scenario"]'),
  ).toHaveCount(1);
  await expect(
    page.getByText("Last task stopped before it finished."),
  ).toHaveCount(0);
});

test("one that moved to another conversation says so", async ({ page }) => {
  await open(page, "agent-session-moved");
  await expect(card(page)).toContainText(
    "It switched to another conversation, which noclip doesn’t show, and may still be working there. It gets no more messages. Stop the agent, then a message returns to this one.",
  );
});

test("an open question goes from the page", async ({ page }) => {
  await page.goto(agent + "agent-question");
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await expect(meta(page)).toContainText("Has a question");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      driver: { state: "live", run: "j-scenario", reason: "stalled" },
      outcome: "unknown",
    }),
  );
  await expect(page.getByTestId("ask-card")).toHaveCount(0);
  await expect(card(page)).toBeVisible();
  await expect(meta(page)).toContainText("Lost track");
  await expect(row(page)).toContainText("Stop it, then send a message");
  await expect(row(page)).not.toContainText("Which generator?");
});
