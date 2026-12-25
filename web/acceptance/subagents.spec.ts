import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { BackgroundTask } from "../shared/protocol.ts";

/* What runs in the background, under "Working": the host's working agent, whose work the mock
 * hub tells as the real one does. */
const url = (term: string) =>
  `/a/box:host/${term}?mock=1&scenario=box-host-mixed`;
const term = "a-6-working";

/** A task and how many seconds ago it started; without that, its start isn't known. */
type Task = Omit<BackgroundTask, "kind" | "startedAt"> & {
  kind?: "command";
  ago?: number;
};
const links: Task = {
  id: "a1",
  type: "Explore",
  description: "Check the links in the docs",
  ago: 134,
};
const tests: Task = { id: "a2", description: "Run the tests", ago: 30 };
const server: Task = {
  id: "c1",
  kind: "command",
  description: "npm run dev",
  ago: 600,
};

/** Has the agent's record say that these run; `unlisted`, that there are more agents. */
const runs = (page: Page, tasks: Task[], unlisted = 0) =>
  page.evaluate(
    ({ term, tasks, unlisted }) => {
      const { model } = document.querySelector("hub-transcript")!;
      // One start for a task, however often it's told.
      const w = window as unknown as { from?: number };
      const from = (w.from ??= model.now);
      const list = tasks.map(({ ago, kind, ...task }) => ({
        ...task,
        kind: kind ?? ("agent" as const),
        ...(ago === undefined ? {} : { startedAt: from - ago * 1000 }),
      }));
      const commands = list.filter((t) => t.kind === "command").length;
      const agents = list.length - commands + unlisted;
      window.__mockHub!.boxScene(
        term,
        list.length
          ? {
              background: {
                ...(agents ? { agents } : {}),
                ...(commands ? { commands } : {}),
                tasks: list,
              },
            }
          : ({ background: undefined } as never),
      );
    },
    { term, tasks, unlisted },
  );

const line = (page: Page) => page.getByTestId("tasks");
const toggle = (page: Page) => line(page).locator(".tasks-toggle");
const rows = (page: Page) => line(page).locator("li");
const words = (page: Page) => line(page).locator("li .task-words");

async function open(page: Page, tasks: Task[], unlisted = 0) {
  await page.goto(url(term));
  await expect(page.getByTestId("transcript")).toBeVisible();
  await expect(page.locator(".working-row")).toBeVisible();
  await runs(page, tasks, unlisted);
}

test("one subagent is its own line, under Working, with how long it has run", async ({
  page,
}) => {
  await open(page, [links]);
  await expect(line(page).locator(".task-words")).toHaveText(
    "Subagent · Check the links in the docs",
  );
  await expect(line(page).locator(".task-time")).toHaveText(/^2m \d+s$/);
  const working = (await page.locator(".working-row").boundingBox())!;
  const own = (await line(page).boundingBox())!;
  expect(own.y).toBeGreaterThanOrEqual(working.y + working.height - 1);
  await runs(page, [server]);
  await expect(line(page)).toContainText("Command · npm run dev");
  await expect(line(page).getByRole("button")).toHaveCount(0);
});

test("several are counted on a line that opens to a row each", async ({
  page,
}) => {
  await open(page, [links, tests]);
  await expect(toggle(page)).toHaveText("2 subagents running");
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await expect(rows(page)).toHaveCount(0);
  await runs(page, [links, tests, server]);
  await expect(toggle(page)).toHaveText("2 subagents, 1 command running");
  await toggle(page).click();
  await expect(words(page)).toHaveText([
    "Check the links in the docs",
    "Run the tests",
    "Command · npm run dev",
  ]);
  await expect(line(page).locator("li .task-time")).toHaveText([
    /^2m \d+s$/,
    /^\d+s$/,
    /^10m \d+s$/,
  ]);
});

test("one that ends while the list is open stays in its place, grey, until it's closed", async ({
  page,
}) => {
  await open(page, [links, tests]);
  await toggle(page).click();
  const extra: Task = { id: "a3", description: "Read the logs", ago: 1 };
  await runs(page, [tests, extra]);
  await expect(words(page)).toHaveText([
    "Check the links in the docs",
    "Run the tests",
    "Read the logs",
  ]);
  await expect(rows(page).first()).toHaveClass(/task-row--ended/);
  await expect(rows(page).first().locator(".task-time")).toHaveText(
    "Ended · 2m",
  );
  await expect(toggle(page)).toHaveText("2 subagents running");
  // Told to go on, it's listed anew, at the end.
  await runs(page, [tests, extra, { ...links, ago: 0 }]);
  await expect(words(page)).toHaveText([
    "Run the tests",
    "Read the logs",
    "Check the links in the docs",
  ]);
  await expect(line(page).locator(".task-row--ended")).toHaveCount(0);
  // With one still running and one ended, it's a list yet.
  await runs(page, [extra]);
  await expect(toggle(page)).toHaveText("1 subagent running");
  await expect(rows(page)).toHaveCount(3);
  await toggle(page).click();
  // Closed, the ended ones are gone: the one that runs is the line.
  await expect(line(page)).toContainText("Subagent · Read the logs");
  await expect(rows(page)).toHaveCount(0);
});

test("the line goes with the last one, and is open again for the next", async ({
  page,
}) => {
  await open(page, [links, tests]);
  await toggle(page).click();
  await runs(page, [tests]);
  await runs(page, []);
  await expect(line(page)).toHaveCount(0);
  await runs(page, [server, { ...tests, id: "a9" }]);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(words(page)).toHaveText([
    "Command · npm run dev",
    "Run the tests",
  ]);
});

test("whether it's open is kept for each agent", async ({ page }) => {
  // At a desk, the list stands beside the conversation.
  await page.setViewportSize({ width: 1106, height: 723 });
  await open(page, [links, tests]);
  await toggle(page).click();
  await page.locator('button[data-agent$="a-2-idle"]').click();
  await expect(page).toHaveURL(/a-2-idle/);
  await expect(line(page)).toHaveCount(0);
  await page.locator(`button[data-agent$="${term}"]`).click();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(rows(page)).toHaveCount(2);
});

test("of more than six, five and how many more", async ({ page }) => {
  const many = Array.from({ length: 8 }, (_, i) => ({
    id: `m${i}`,
    description: `Task ${i + 1}`,
    ago: 100 - i,
  }));
  await open(page, many.slice(0, 6));
  await toggle(page).click();
  await expect(words(page)).toHaveCount(6);
  await runs(page, many, 3);
  await expect(toggle(page)).toHaveText("11 subagents running");
  await expect(words(page)).toHaveCount(5);
  await line(page).getByRole("button", { name: "6 more" }).click();
  await expect(words(page)).toHaveCount(8);
  // Those the hub had no room to list.
  await expect(rows(page).last()).toHaveText("and 3 more");
});

test("no start known, no time; no words, the type or what it is", async ({
  page,
}) => {
  await open(page, [
    { id: "n1", type: "Explore" },
    { id: "n2" },
    { id: "n3", kind: "command" },
  ]);
  await toggle(page).click();
  await expect(words(page)).toHaveText(["Explore", "Subagent", "Command"]);
  await expect(line(page).locator(".task-time")).toHaveCount(0);
  await runs(page, [{ id: "n2" }, { id: "n3", kind: "command" }]);
  await expect(rows(page).first().locator(".task-time")).toHaveText("Ended");
});

test("how long one ran isn't said if it may have ended while the app was away", async ({
  page,
}) => {
  await open(page, [links, tests]);
  await toggle(page).click();
  await page.evaluate(() => window.__mockHub!.online(false));
  await runs(page, [tests]);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(rows(page).first().locator(".task-time")).toHaveText("Ended");
});

test("it stands alone once the turn is over, and goes with Stopping…", async ({
  page,
}) => {
  await open(page, [links]);
  await page.evaluate(
    (term) => window.__mockHub!.boxScene(term, { status: "idle" }),
    term,
  );
  await expect(page.locator(".working-row")).toHaveCount(0);
  await expect(line(page)).toContainText("Check the links");
  await page.evaluate((term) => {
    const { model } = document.querySelector("hub-transcript")!;
    const driver = model.agent!.driver!;
    window.__mockHub!.boxScene(term, {
      driver: { ...driver, state: "stopping" },
    });
  }, term);
  await expect(line(page)).toHaveCount(0);
});

for (const [size, viewport, height] of [
  ["a desk", { width: 1106, height: 723 }, 24],
  ["a phone", { width: 390, height: 844 }, 44],
] as const)
  test.describe(`at ${size}`, () => {
    test.use({ viewport, hasTouch: height === 44 });

    test("a row is one line, its time whole, and what opens at the end comes into view", async ({
      page,
    }) => {
      const long = {
        id: "l1",
        description:
          "Check every link in the documentation, the images too,\nand report what is broken with the page it's on. ".repeat(
            2,
          ),
        ago: 3800,
      };
      await open(page, [long, tests]);
      await toggle(page).click();
      await expect(rows(page).last()).toBeInViewport({ ratio: 1 });
      const row = rows(page).first();
      const box = (await row.boundingBox())!;
      expect(box.height).toBeGreaterThanOrEqual(height);
      expect(box.height).toBeLessThan(48);
      const cut = await row
        .locator(".task-words")
        .evaluate((el) => el.scrollWidth > el.clientWidth);
      expect(cut).toBe(true);
      await expect(row.locator(".task-time")).toHaveText("1h");
      await expect(row.locator(".task-time")).toBeInViewport({ ratio: 1 });
    });
  });
