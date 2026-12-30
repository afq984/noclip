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
  await expect(
    page.getByText("Last task stopped before it finished."),
  ).toHaveCount(1);
});

test("a Stop that the agent still answered is said at the end as one it didn't", async ({
  page,
}) => {
  await open(page);
  const banner = page.locator(".stopped-midway");
  const byUser = { ...stopped.driver, userStopped: true as const };
  // Stopped with nothing under way: no work was cut off.
  await lists(page, { ...stopped, driver: byUser });
  await expect(banner).toHaveCount(0);
  await lists(page, { interrupted: "user" });
  await expect(banner).toHaveText("Last task stopped before it finished.");
  // A run that took its place and failed says its own, and an end by itself isn't the user's Stop.
  await lists(page, {
    driver: { ...byUser, state: "failed", reason: "start_failed" },
  });
  await expect(banner).toHaveCount(0);
  await lists(page, {
    driver: stopped.driver,
    interrupted: "itself",
  });
  await expect(banner).toHaveCount(0);
  await lists(page, {
    status: "idle",
    driver: { state: "live", run: "j-next" },
    interrupted: "user",
  });
  await expect(banner).toHaveCount(0);
});

test("stopped again with nothing under way, the end still says only what's true", async ({
  page,
}) => {
  await page.clock.install();
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
  const stop = async () => {
    await page.getByRole("button", { name: "More", exact: true }).click();
    await page.getByRole("button", { name: "Stop agent…" }).click();
    const dialog = page.getByRole("dialog", { name: "Stop agent" });
    await page.clock.runFor(1000);
    await dialog.getByRole("button", { name: "Stop agent" }).click();
    await expect(dialog).toHaveCount(0);
  };
  const banner = page.locator(".stopped-midway");
  await stop();
  // The agent answered for the turn that the Stop ended, so `interrupted` alone says it.
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      interrupted: "user",
      outcome: undefined,
    } as unknown as Partial<Agent>),
  );
  await expect(banner).toHaveText("Last task stopped before it finished.");
  // A message, taken back while the start is slow.
  await page.evaluate(() => window.__mockHub!.failNextBox("init_silent"));
  await page.getByTestId("composer-input").fill("Go on.");
  await page.getByTestId("composer-send").click();
  const pending = page.getByTestId("pending-message");
  await expect(pending).toContainText("Goes in when the agent is ready");
  await page.clock.runFor(1500);
  await pending.getByRole("button", { name: "Cancel" }).click();
  await expect(pending).toHaveCount(0);
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    const run = hub.inspect().agents.find((a) => a.term === "a-scenario")!
      .driver!.run;
    hub.patchAgent("box:b-scenario", "a-scenario", {
      driver: { state: "live", run },
    });
    hub.setStatus("box:b-scenario", "a-scenario", "idle");
  });
  await expect(banner).toHaveCount(0);
  // This Stop found it idle. What the end says is about its last task, not about this Stop.
  await stop();
  await expect(banner).toHaveText("Last task stopped before it finished.");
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

const interrupted = {
  kind: "notice",
  code: "interrupted",
  text: "Interrupted",
};
/** What the agent or the user wrote or did after an Interrupt, in the run that was then cut. */
const between = {
  "a command of the user's": {
    kind: "user",
    source: "command",
    text: "/review",
  },
  "words of a turn the agent began": { kind: "text", text: "The build ended." },
  "a call": {
    kind: "call",
    callId: "c-cut",
    tool: "Bash",
    toolKind: "exec",
    title: "sleep 9",
  },
  thinking: { kind: "thinking", text: "Looking." },
};
for (const [name, event] of Object.entries(between))
  test(`the user's own Interrupted stays when ${name} stands before the line`, async ({
    page,
  }) => {
    await open(page);
    await append(
      page,
      { id: "900000000:0", ...interrupted },
      { id: "900000100:0", ...event },
      message(900000200, "user"),
    );
    await expect(page.getByText(missing)).toHaveCount(1);
    await expect(
      page.getByTestId("transcript").getByText("Interrupted", { exact: true }),
    ).toHaveCount(1);
  });

test("the line stands near what it's about, and a turn's gap from the message", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page);
  await append(
    page,
    message(900000000),
    { id: "900000001:0", kind: "text", text: "Moving it." },
    // Gives way, and takes no room.
    { id: "900000002:0", ...interrupted },
    message(900000100, "user"),
  );
  const marked = page
    .getByTestId("event")
    .filter({ hasText: "Go on, 900000100" });
  const note = (await marked.locator(".cut-off-line").boundingBox())!;
  const bubble = (await marked.locator(".msg-user").boundingBox())!;
  const before = (await page
    .getByTestId("event")
    .filter({ hasText: "Moving it." })
    .locator("xpath=following::*[contains(@class,'said-line')][1]")
    .boundingBox())!;
  const above = note.y - (before.y + before.height);
  const below = bubble.y - (note.y + note.height);
  expect(above).toBeLessThanOrEqual(1);
  expect(below).toBeGreaterThanOrEqual(16);
});

test("two lines of the agent's about one stop both give way", async ({
  page,
}) => {
  await open(page);
  await append(
    page,
    { id: "900000000:0", ...interrupted },
    { id: "900000001:0", kind: "notice", code: "cut-off", text: "Cut off" },
    message(900000100, "itself"),
  );
  await expect(page.getByText(missing)).toHaveCount(1);
  const transcript = page.getByTestId("transcript");
  await expect(
    transcript.getByText("Interrupted", { exact: true }),
  ).toHaveCount(0);
  await expect(transcript.getByText("Cut off", { exact: true })).toHaveCount(0);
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
