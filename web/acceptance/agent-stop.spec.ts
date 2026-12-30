import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// "Stop agent…": the end of one box or host agent, which isn't the Stop of its turn.

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const run = "j-scenario";

const composer = (page: Page) => page.locator("#composer-hint");
const stopKeys = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().stopKeys);
async function open(page: Page, path = idle) {
  await page.goto(path);
  await expect(page.getByTestId("composer-input")).toBeVisible();
}
/** The ⋯ sheet's "Stop agent…", then the confirmation. */
async function ask(page: Page) {
  await page.getByRole("button", { name: "More", exact: true }).click();
  // At its start: the button that answers comes under its middle, and a second press there at once
  // is taken for a double tap (press-guard.ts).
  await page
    .getByRole("button", { name: "Stop agent…" })
    .click({ position: { x: 8, y: 8 } });
  return page.getByRole("dialog", { name: "Stop agent" });
}
async function confirm(page: Page) {
  const dialog = await ask(page);
  await dialog.getByRole("button", { name: "Stop agent" }).click();
  await expect(dialog).toHaveCount(0);
}

test("says what ends and what stays, then ends the agent, which a message resumes", async ({
  page,
}) => {
  await open(page);
  const dialog = await ask(page);
  await expect(dialog).toContainText(
    "Ends the agent. The conversation stays, and a message resumes it.",
  );
  // It's idle: nothing is unfinished, and there's no turn to tell it from.
  await expect(dialog).not.toContainText("current turn");
  await dialog.getByRole("button", { name: "Stop agent" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
  await expect(page.locator(".conv-header .meta")).toContainText("Stopped");
  expect(await stopKeys(page)).toHaveLength(1);
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(page.getByRole("button", { name: "Stop agent…" })).toHaveCount(
    0,
  );
});

test("with a turn open, says which button ends the turn alone", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  const dialog = await ask(page);
  await expect(dialog).toContainText(
    "Ends the agent and its unfinished work. The conversation stays, and a message resumes it.",
  );
  await expect(dialog).toContainText(
    "To end only the current turn, close this and press Stop.",
  );
});

test("promises no Resume to an agent that hasn't started yet", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-initializing",
  );
  const dialog = await ask(page);
  await expect(dialog).toContainText("Ends the agent. The conversation stays.");
  await expect(dialog).not.toContainText("resume");
});

for (const [what, path] of [
  ["an ended agent", "/a/box:host/a-1-stopped?mock=1&scenario=box-host-mixed"],
  ["a terminal agent", "/a/local/claude?mock=1"],
  [
    "one that's stopping",
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-stopping",
  ],
] as const)
  test(`isn't offered for ${what}`, async ({ page }) => {
    await page.goto(path);
    await page.getByRole("button", { name: "More", exact: true }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await expect(page.getByRole("button", { name: "Stop agent…" })).toHaveCount(
      0,
    );
  });

test("shows Stopping… until the hub answers, and nothing is left of it after a reload", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await confirm(page);
  await expect(composer(page)).toHaveText("Stopping…");
  // Not offered twice.
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(page.getByRole("button", { name: "Stop agent…" })).toHaveCount(
    0,
  );
  await open(page);
  await expect(page.getByText("Stopping…")).toHaveCount(0);
  await expect(page.locator(".conv-header .meta")).toContainText("Idle");
  await page.waitForTimeout(2500);
  expect(await stopKeys(page)).toEqual([]);
});

test("while it's stopping, the turn's Stop goes too and nothing is sent", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  const stopTurn = page
    .locator(".composer")
    .getByRole("button", { name: "Stop", exact: true });
  await expect(stopTurn).toBeVisible();
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await confirm(page);
  await expect(composer(page)).toHaveText("Stopping…");
  await expect(stopTurn).toHaveCount(0);
  // The header and the list say what's ending, not that it's working.
  await expect(page.locator(".conv-header .meta")).toContainText("Stopping…");
  await expect(page.locator(".conv-header .meta")).not.toContainText("Working");
  await expect(
    page.locator('[data-testid="agent-row"][aria-current="page"]'),
  ).toContainText("Stopping…");
  await expect(page.locator(".working-row")).toHaveCount(0);
  await page.getByTestId("composer-input").fill("and another thing");
  await expect(page.getByTestId("composer-send")).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
  // What was typed stays, and the line is that of any ended agent.
  await expect(composer(page)).toHaveText("Send resumes the agent");
  await expect(page.getByTestId("composer-input")).toHaveValue(
    "and another thing",
  );
});

test("is at the end of the ⋯ sheet, in reach over a long list of prompts", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 640 });
  await open(page);
  await page.evaluate(() => {
    for (let i = 0; i < 40; i++)
      window.__mockHub!.append("box:host", "claude/a-2-idle", `Prompt ${i}`);
  });
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(page.locator(".prompt-row")).toHaveCount(40);
  const stop = page.getByRole("button", { name: "Stop agent…" });
  await expect(stop).toBeInViewport({ ratio: 1 });
  const sheet = page.getByRole("dialog");
  await sheet.evaluate((e) => (e.scrollTop = e.scrollHeight));
  await expect(stop).toBeInViewport({ ratio: 1 });
  // Its words stand where the heading above the prompts does.
  const words = await stop.evaluate((e) => {
    const range = document.createRange();
    range.selectNodeContents(e);
    return range.getBoundingClientRect().left;
  });
  const heading = (await sheet.getByRole("heading").boundingBox())!;
  expect(Math.abs(words - heading.x)).toBeLessThanOrEqual(1);
});

test("asks a lost answer again with the same key", async ({ page }) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.failNextBox("stop_lost"));
  await confirm(page);
  await expect(composer(page)).toHaveText("Stopping…");
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
  const keys = await stopKeys(page);
  expect(keys).toHaveLength(2);
  expect(keys[1]).toBe(keys[0]);
});

for (const [what, change, said] of [
  [
    "a run that has been replaced",
    { driver: { state: "live", run: "j-later" } },
    "Nothing was stopped: the agent has been resumed since.",
  ],
  [
    "an agent that's still starting",
    { driver: { state: "starting", run } },
    "Couldn’t stop it: it’s still starting. Try again in a moment, or stop the host.",
  ],
  [
    "an agent the hub can't tell about",
    { driver: { state: "unconfirmed", run, reason: "exit_unknown" } },
    "noclip can’t tell what became of this agent, so it can’t stop it alone. Stopping the host ends it.",
  ],
] as const)
  test(`says a refusal in plain words: ${what}`, async ({ page }) => {
    await open(page);
    await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
    await confirm(page);
    await page.evaluate((change) => {
      window.__mockHub!.boxScene("a-2-idle", change);
      window.__mockHub!.holdBoxRequests(false);
    }, change);
    await expect(page.getByRole("alert")).toHaveText(said);
  });

test("says a refusal in plain words: a host that isn't ready", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.failNextBox("box_unavailable"));
  await confirm(page);
  await expect(page.getByRole("alert")).toHaveText(
    "Couldn’t stop it: the host isn’t ready.",
  );
  // It can be asked again, and takes.
  await confirm(page);
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
});

test("offline, it can't be pressed", async ({ page }) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Stop agent…" }),
  ).toBeDisabled();
});

/** To the conversation by its row, so that Back has somewhere to go. */
async function enter(page: Page) {
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await page
    .locator('[data-testid="agent-row"][data-agent="box:host/a-2-idle"]')
    .click();
  await expect(page.getByTestId("composer-input")).toBeVisible();
}

test("Back closes what lies over the conversation", async ({ page }) => {
  await enter(page);
  for (const what of ["confirm", "menu"]) {
    await page.getByRole("button", { name: "More", exact: true }).click();
    if (what === "confirm")
      await page.getByRole("button", { name: "Stop agent…" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.goBack();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await page.goForward();
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await expect(page.getByRole("dialog")).toHaveCount(0);
  }
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().stopKeys),
  ).toEqual([]);
});

for (const how of ["types", "leaves", "waits", "sees the agent change"])
  test(`a refusal goes once the user ${how}`, async ({ page }) => {
    await page.clock.install();
    await enter(page);
    await page.evaluate(() => window.__mockHub!.failNextBox("box_unavailable"));
    await confirm(page);
    const said = page.getByText("Couldn’t stop it: the host isn’t ready.");
    await expect(said).toBeVisible();
    if (how === "types")
      await page.getByTestId("composer-input").fill("never mind");
    if (how === "leaves") {
      await page.goBack();
      await page.goForward();
      await expect(page.getByTestId("composer-input")).toBeVisible();
    }
    if (how === "waits") await page.clock.runFor(31_000);
    if (how === "sees the agent change")
      await page.evaluate(() =>
        window.__mockHub!.boxScene("a-2-idle", {
          driver: { state: "failed", run: "j-scenario", reason: "init_failed" },
        }),
      );
    await expect(said).toHaveCount(0);
  });

test("stopped in the middle of work, it reads Stopped, not lost", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-agent-working");
  await page.locator('[data-testid="agent-row"][data-agent^="box:"]').click();
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await confirm(page);
  await expect(page.locator(".stopped-midway")).toHaveText(
    "Stopped while it was working.",
  );
  await expect(page.getByTestId("outcome-unknown")).toHaveCount(0);
  await expect(page.locator(".conv-header .meta")).toContainText("Stopped");
  await expect(page.locator(".conv-header .meta")).not.toContainText("unknown");
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
  // Grey, with the others that have stopped: nothing of it needs the user.
  await expect(
    page.locator('[data-testid="needs-you"] [data-agent^="box:"]'),
  ).toHaveCount(0);
});

test("one that ended by itself still says its outcome is unknown", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-outcome-unknown",
  );
  await expect(page.getByTestId("outcome-unknown")).toBeVisible();
  await expect(page.locator(".stopped-midway")).toHaveCount(0);
});

/** What the hub lists of a run the user stopped, in the states it can be in (api.md §2.9). */
for (const [name, driver, outcome, word, said] of [
  [
    "a Resume of it under way",
    { state: "starting" },
    "unknown",
    "Starting",
    null,
  ],
  [
    "a Resume of it that failed",
    { state: "failed", reason: "start_failed", resume: true },
    "unknown",
    "Couldn't start",
    "didn't start",
  ],
  [
    "stopped before it was ready",
    { state: "failed", reason: "init_failed" },
    undefined,
    "Stopped",
    "Stopped before it was ready.",
  ],
] as const)
  test(`${name} isn't told as an unknown outcome`, async ({ page }) => {
    await page.goto(
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
    );
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(
      ([driver, outcome]) =>
        window.__mockHub!.boxScene("a-scenario", {
          driver: {
            ...(driver as { state: "failed" }),
            run: "j-next",
            userStopped: true,
          },
          status: "unknown",
          ...(outcome ? { outcome: "unknown" } : {}),
        }),
      [driver, outcome ?? ""] as const,
    );
    await expect(page.locator(".conv-header .meta")).toContainText(word);
    await expect(page.getByTestId("outcome-unknown")).toHaveCount(0);
    // In the card's place, for as long as the outcome is the stopped run's.
    await expect(page.getByText("Stopped while it was working.")).toHaveCount(
      outcome ? 1 : 0,
    );
    if (said)
      await expect(page.getByTestId("start-failed")).toContainText(said);
  });
