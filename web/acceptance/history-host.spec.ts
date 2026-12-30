import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// History without herdr: this computer's conversations are read from their files, and a host
// agent's is the agent itself.

const day = 86_400_000;
const now = 1794016800000;
const row = (more: object) => ({
  m: "local",
  kind: "claude",
  term: "t-old",
  firstSeenAt: now - 4 * day,
  lastSeenAt: now - 3 * day,
  live: false,
  open: true,
  ...more,
});

/** A hub with no link to herdr, a devbox of another computer, and these rows. */
async function withHistory(page: Page, history: object[]) {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        agents: [],
        machines: json.machines.map((machine: { m: string }) =>
          machine.m === "local" ? { ...machine, state: "down" } : machine,
        ),
        history,
      },
    });
  });
}
const files = () => [
  row({ key: "claude/fixture", title: "From a terminal", cwd: "~/s" }),
  row({
    m: "box:host",
    term: "a-1-stopped",
    key: "claude/a-1-stopped",
    title: "A host agent's",
    cwd: "~",
    lastSeenAt: now - 3 * day - 1,
  }),
];
const rows = (page: Page) => page.locator(".history-row");
/** The host agent is in the list of agents, so only a search shows its row. */
const openHistory = async (page: Page, search = "") => {
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  if (search) await page.getByRole("searchbox").fill(search);
  await expect(rows(page)).toHaveCount(search ? 2 : 1);
};

for (const [device, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("rows that open say nothing of a connection, nor name this computer", async ({
      page,
    }) => {
      await withHistory(page, files());
      await openHistory(page, "claude");
      await expect(page.locator(".history-away")).toHaveCount(0);
      await expect(page.locator(".history-row.stale")).toHaveCount(0);
      await expect(rows(page).first().locator(".history-where")).toHaveText(
        "~/s",
      );
      await expect(rows(page).nth(1)).not.toContainText(/box:|Host|Local/);
      await expect(page.locator(".history-page")).not.toContainText("Local");
    });

    test("an old terminal conversation is only read only", async ({ page }) => {
      await withHistory(page, files());
      await openHistory(page);
      await rows(page).first().click();
      await expect(page.locator(".conv-header .meta")).toHaveText(
        /^\s*Terminal\s+· History\s*$/,
      );
      await expect(page.getByTestId("event").first()).toBeVisible();
      // Named as its row was, and with no screen: nothing runs there.
      await expect(page.locator(".conv-title .name")).toHaveText(
        "From a terminal",
      );
      await expect(page.getByRole("button", { name: "Screen" })).toHaveCount(0);
      await expect(page.locator(".away-note")).toHaveCount(0);
      await expect(page.getByText(/unreachable|connected/)).toHaveCount(0);
      await expect(page.getByText("Read only")).toBeVisible();
    });

    test("a host agent's row opens the agent, ready for a message", async ({
      page,
    }) => {
      await withHistory(page, files());
      await openHistory(page, "claude");
      await rows(page).nth(1).click();
      await expect(page).toHaveURL(/\/a\/box:host\/a-1-stopped/);
      await expect(page.locator("#composer-hint")).toHaveText(
        "Send resumes the agent",
      );
      await expect(page.locator(".conv-header .meta")).toContainText("Host");
      await expect(page.locator(".conv-header .meta")).not.toContainText(
        "box:",
      );
    });
  });

test("what's in the list of agents is left out, but for a search", async ({
  page,
}) => {
  await withHistory(page, [
    ...files(),
    row({
      m: "box:host",
      term: "a-6-working",
      key: "claude/a-6-working",
      title: "At work now",
      live: true,
    }),
    // Running, and of no listed agent: nothing else shows it.
    row({ key: "claude/unlisted", term: "t-x", title: "Unlisted", live: true }),
  ]);
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  await expect(rows(page)).toHaveCount(2);
  await expect(page.locator(".history-rows")).not.toContainText("At work now");
  await expect(rows(page).filter({ hasText: "Unlisted" })).toContainText(
    "Running",
  );
  const search = page.getByRole("searchbox");
  await search.fill("work");
  await expect(rows(page)).toHaveText(/At work now.*· Running/s);
  // A listed agent that has stopped is found too, and isn't running.
  await search.fill("host agent");
  await expect(rows(page)).toHaveText(/A host agent's/);
  await expect(rows(page)).not.toContainText("Running");
  await search.fill("");
  await expect(rows(page)).toHaveCount(2);
});

test("History with nothing but listed agents says where they are", async ({
  page,
}) => {
  await withHistory(page, files().slice(1));
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  await expect(
    page.getByRole("heading", { name: "No past conversations" }),
  ).toBeVisible();
  await expect(rows(page)).toHaveCount(0);
});

test("only the rows that can't be opened are greyed, and said", async ({
  page,
}) => {
  await withHistory(page, [
    ...files().slice(0, 1),
    row({
      key: "agy/gone",
      term: "t-gone",
      title: "No file",
      open: false,
      lastSeenAt: now - 3 * day - 2,
    }),
  ]);
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  await expect(rows(page)).toHaveCount(2);
  await expect(page.locator(".history-away")).toHaveText(
    "The greyed ones can't be opened now.",
  );
  await expect(page.locator(".history-row.stale")).toHaveCount(1);
  await expect(page.locator(".history-row.stale")).toContainText("No file");
  await rows(page).nth(1).click();
  await expect(
    page.getByText("This conversation can't be opened now."),
  ).toBeVisible();
  await expect(page.locator(".conv-title .name")).toHaveText("No file");
});

test("a host agent's conversation that's no longer listed still says Host", async ({
  page,
}) => {
  await withHistory(page, []);
  await page.goto("/c/box:host/claude%2Fgone?mock=1&scenario=box-host");
  await expect(page.locator(".conv-header .meta")).toContainText("Host");
  await expect(page.locator(".conv-header .meta")).not.toContainText("box:");
});

test("Settings leaves out this computer's herdr line where there's none", async ({
  page,
}) => {
  await withHistory(page, []);
  await page.goto("/settings?mock=1&scenario=box-host");
  await expect(
    page.locator(".setting-row", { hasText: "devbox" }),
  ).toBeVisible();
  await expect(page.locator(".setting-row", { hasText: "Local" })).toHaveCount(
    0,
  );
  await page.evaluate(() => window.__mockHub!.setMachine("local", "up"));
  await expect(
    page.locator(".setting-row", { hasText: "Local" }),
  ).toContainText("Connected");
});

test("Settings leaves out what only concerns terminal agents where there's no machine", async ({
  page,
}) => {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    const local = json.machines.find((x: { m: string }) => x.m === "local");
    await route.fulfill({
      response,
      json: { ...json, agents: [], machines: [{ ...local, state: "down" }] },
    });
  });
  await page.goto("/settings?mock=1&scenario=box-host");
  const settings = page.locator("hub-settings");
  await expect(settings.getByText("Needs you")).toBeVisible();
  const gone = [
    "Machines",
    "Machine not connected",
    "Chat messages",
    "Approvals",
  ];
  for (const word of gone)
    await expect(settings.getByText(word, { exact: true })).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.setMachine("local", "up"));
  for (const word of gone)
    await expect(settings.getByText(word, { exact: true })).toBeVisible();
});

test("an old conversation that's open says nothing when the link drops", async ({
  page,
}) => {
  // Opened over the link: no agent has it.
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({ response, json: { ...json, agents: [] } });
  });
  await page.goto("/c/local/claude/fixture?mock=1");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await page.evaluate(() => window.__mockHub!.setMachine("local", "down"));
  await expect(page.getByText("Read only")).toBeVisible();
  await expect(page.getByText(/unreachable|saved copy/)).toHaveCount(0);
});

test("an agent that ends while its screen is up offers Agents and History", async ({
  page,
}) => {
  await page.goto("/a/local/claude?mock=1");
  await page.getByRole("button", { name: "Screen" }).first().click();
  await expect(page.locator("hub-screen")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.removeAgent("local", "claude"));
  await expect(page.locator("hub-screen")).toHaveCount(0);
  const pane = page.getByTestId("conversation");
  await expect(pane).toContainText("This agent isn't here any more.");
  await expect(pane.getByRole("button", { name: "Agents" })).toBeVisible();
  await expect(pane.getByRole("button", { name: "History" })).toBeVisible();
  await expect(pane.locator(".spinner")).toHaveCount(0);
});
