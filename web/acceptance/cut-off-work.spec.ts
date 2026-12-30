import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Agent, TranscriptEvent } from "../shared/protocol.ts";

// Work that was cut off: the hub says so on the agent (`interrupted`) until a turn ends, and the
// list says it on the agent's row and on the closed fold of stopped ones. In the conversation the
// first message of the next run carries the same, and has a grey line above it.

test.use({ viewport: { width: 1280, height: 800 } });

async function open(page: Page) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await expect(page.locator("hub-transcript article").first()).toBeAttached();
}
/** What the hub lists of the agent from now on. `undefined` takes a field away. */
const lists = (
  page: Page,
  change: { [K in keyof Agent]?: Agent[K] | undefined },
) =>
  page.evaluate(
    (change) =>
      window.__mockHub!.boxScene("a-2-idle", change as Partial<Agent>),
    change,
  );
/** Its row under Host; one that wants the user stands in Needs you too. */
const row = (page: Page) =>
  page
    .getByTestId("box-group")
    .getByTestId("agent-row")
    .filter({ hasText: "a-2-idle" });
const line = (page: Page) => row(page).locator(".row-line2");
/** A run that ended, as the hub lists it. */
const stopped = {
  status: "unknown",
  driver: { state: "stopped", run: "j-scenario", resume: true },
} as const;

for (const by of ["user", "itself", "noclip"] as const)
  test(`work cut off by ${by} is said in the list until a turn ends`, async ({
    page,
  }) => {
    await open(page);
    // A hub without the field says nothing, and nothing stands in its place.
    await expect(line(page)).not.toContainText("Last task interrupted");

    await lists(page, { interrupted: by });
    await expect(line(page)).toContainText("Last task interrupted");

    // While the next turn is open the line says what the agent does.
    await lists(page, { turn: "t-next", status: "working" });
    await expect(line(page)).not.toContainText("Last task interrupted");

    // That turn has ended, so the hub has taken the field away.
    await lists(page, {
      turn: undefined,
      status: "idle",
      interrupted: undefined,
    });
    await expect(line(page)).not.toContainText("Last task interrupted");
  });

test("one the user stopped in the middle of work says it on its row too", async ({
  page,
}) => {
  await open(page);
  await lists(page, {
    ...stopped,
    driver: { ...stopped.driver, userStopped: true },
    outcome: "unknown",
    interrupted: "user",
  });
  await expect(row(page).locator(".row-state")).toContainText("Stopped");
  await expect(line(page)).toContainText("Last task interrupted");
  // The conversation says it as before, once.
  await expect(page.getByText("Stopped while it was working.")).toHaveCount(1);
});

test("a row that reads Cut off keeps its line", async ({ page }) => {
  await open(page);
  await lists(page, {
    ...stopped,
    driver: { ...stopped.driver, cutOff: "protocol" },
    outcome: "unknown",
    interrupted: "noclip",
  });
  await expect(row(page).locator(".row-state")).toContainText("Cut off");
  await expect(row(page)).not.toContainText("Last task interrupted");
  await expect(
    page.getByTestId("needs-you").locator('[data-agent$="a-2-idle"]'),
  ).toContainText("noclip couldn't read its output");
});

test("the closed fold says how many of its rows were cut off", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const fold = page.locator(".stopped-fold");
  await expect(fold).toHaveText("Stopped · 2");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-4-stopped", { interrupted: "user" }),
  );
  await expect(fold).toHaveText("Stopped · 2 · 1 interrupted");
  // Open, the rows say it themselves.
  await fold.click();
  await expect(fold).toHaveText("Stopped · 2");
  await expect(
    page
      .getByTestId("agent-row")
      .filter({ hasText: "a-4-stopped" })
      .locator(".row-line2"),
  ).toContainText("Last task interrupted");
});

const said = {
  user: "Stopped while it was working. What it was writing then may be missing.",
  itself:
    "Cut off while it was working. What it was writing then may be missing.",
  noclip:
    "Stopped by noclip while it was working. What it was writing then may be missing.",
};
/** Any of the three. */
const missing = /What it was writing then may be missing\./;
const append = (page: Page, ...events: object[]) =>
  page.evaluate(
    (events) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events),
    events as TranscriptEvent[],
  );
/** The first message of a run that came after work cut off by `by`. */
const message = (id: number, by?: string) => ({
  id: `${id}:0`,
  kind: "user",
  source: "prompt",
  text: `Go on, ${id}`,
  ...(by ? { interrupted: by } : {}),
});

for (const [by, words] of Object.entries(said))
  test(`the first message after work cut off by ${by} has the line directly above it`, async ({
    page,
  }) => {
    await open(page);
    await append(page, message(900000000, by));
    const after = page
      .getByTestId("event")
      .filter({ hasText: "Go on, 900000000" });
    await expect(after.locator("p.system-note")).toHaveText(words);
    const above = (await after.locator("p.system-note").boundingBox())!;
    const bubble = (await after.locator(".msg-user").boundingBox())!;
    expect(above.y + above.height).toBeLessThanOrEqual(bubble.y);
    await expect(page.getByText(missing)).toHaveCount(1);
    // It stays once the turn is over, and over a later message.
    await append(
      page,
      { id: "900000100:0", kind: "text", text: "Done." },
      message(900000200),
    );
    await lists(page, { turn: undefined, status: "idle" });
    await expect(page.getByText(missing)).toHaveCount(1);
  });

test("the agent's own Interrupted for that stop gives way, and no other one does", async ({
  page,
}) => {
  await open(page);
  const own = page
    .getByTestId("transcript")
    .getByText("Interrupted", { exact: true });
  const notice = (id: number) => ({
    id: `${id}:0`,
    kind: "notice",
    code: "interrupted",
    text: "Interrupted",
  });
  // The user's Interrupt of a turn, and what they wrote then.
  await append(page, notice(900000000), message(900000100));
  await expect(own).toHaveCount(1);
  // The agent is stopped at work: what its file says of that stands until the next run.
  await append(page, notice(900000200));
  await expect(own).toHaveCount(2);
  await append(page, message(900000300, "user"));
  await expect(own).toHaveCount(1);
  await expect(page.getByText(missing)).toHaveText(said.user);
});

test("a way of cutting off that this build doesn't know says nothing", async ({
  page,
}) => {
  await open(page);
  await append(
    page,
    {
      id: "900000000:0",
      kind: "notice",
      code: "interrupted",
      text: "Interrupted",
    },
    message(900000100, "later"),
  );
  await expect(page.getByText("Go on, 900000100")).toBeVisible();
  await expect(page.getByText(missing)).toHaveCount(0);
  await expect(
    page.getByTestId("transcript").getByText("Interrupted", { exact: true }),
  ).toHaveCount(1);
});
