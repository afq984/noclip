import type { Page } from "@playwright/test";
import type { HubFileView } from "../lit/file-view.ts";
import { expect, test } from "../shared/browser-test.ts";
import type { Box, BoxHarness } from "../shared/protocol.ts";

// A start is asked with what was chosen when it was pressed, and nothing changes a draft that
// isn't its own.
const claude: BoxHarness = {
  kind: "claude",
  name: "Claude Code",
  agents: true,
  modes: ["bypassPermissions"],
  places: ["host", "box"],
  models: true,
  midTurn: true,
  commands: ["clear", "compact"],
};
const codex: BoxHarness = {
  kind: "codex",
  name: "Codex",
  agents: true,
  modes: ["bypassPermissions"],
  places: ["host"],
};
const host: Box = {
  box: "host",
  label: "Host",
  kind: "host",
  harnesses: ["claude", "codex"],
  phase: "running",
  models: [{ value: "large", name: "Large 2.0", efforts: [] }],
};
const web: Box = {
  box: "b-web",
  label: "web",
  harnesses: ["codex"],
  phase: "running",
};

const screen = (page: Page) => page.getByTestId("new-agent");
const field = (page: Page) =>
  screen(page).getByRole("textbox", { name: "Message" });
const start = (page: Page) =>
  screen(page).getByRole("button", { name: "Start", exact: true });
const harness = (page: Page) =>
  screen(page).getByRole("combobox", { name: "Harness" });
const place = (page: Page, name: string) =>
  screen(page).locator(".place", { hasText: name }).first();
const chips = (page: Page) => screen(page).getByTestId("file-chip");
const kept = (page: Page) => screen(page).getByText("Your draft was kept.");
const again = (page: Page) =>
  page.getByRole("button", { name: "Start again…" });
const go = (page: Page, route: string) =>
  page.evaluate(
    (route) =>
      document
        .querySelector<HubFileView>("hub-file-view")!
        .model.navigate(route),
    route,
  );
const attach = (page: Page, name: string) =>
  screen(page)
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles({
      name,
      mimeType: "text/markdown",
      buffer: Buffer.from("# Notes"),
    });

/** New agent, with Claude Code and Codex on the host and a box that has Codex alone. */
async function newAgent(page: Page) {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(
    (list) => window.__mockHub!.offerHarnesses(list),
    [claude, codex],
  );
  await page.evaluate(
    (list) => window.__mockHub!.upsert([], list),
    [host, web],
  );
  // The places are those there are when the screen opens.
  await page.getByRole("button", { name: "New agent", exact: true }).click();
  await place(page, "Host ·").click();
  await expect(harness(page)).toBeVisible();
}

/** A Claude Code agent that didn't start, on screen. Returns its conversation's route. */
async function failed(page: Page, text: string) {
  await field(page).fill(text);
  await page.evaluate(() => window.__mockHub!.failNextBox("init_failed"));
  await start(page).click();
  await expect(again(page)).toBeVisible();
  return new URL(page.url()).pathname;
}

test("the choices are off while a start is being saved", async ({ page }) => {
  await newAgent(page);
  await page.evaluate(() => {
    const { model } = document.querySelector<HubFileView>("hub-file-view")!;
    const update = model.storage.update.bind(model.storage);
    let release!: () => void;
    const gate = new Promise<void>((done) => (release = done));
    Object.assign(window, { release });
    model.storage.update = async (key, change) => {
      if (key === "newStarts") await gate;
      return update(key, change);
    };
  });
  await field(page).fill("Fix the login bug");
  await start(page).click();
  await expect(harness(page)).toBeDisabled();
  await expect(place(page, "Box web")).toBeDisabled();
  await expect(screen(page).getByTestId("model-button")).toBeDisabled();
  await expect(
    screen(page).getByRole("button", { name: "Another folder…" }),
  ).toBeDisabled();
  await page.evaluate(() =>
    (window as unknown as { release(): void }).release(),
  );
  await expect(again(page).or(page.getByTestId("transcript"))).toBeVisible();
});

// What New agent ticks or drops by itself as it opens is this tab's alone.
for (const what of ["the only box is ticked", "a dead folder is dropped"])
  test(`another tab's newer draft stays when ${what}`, async ({
    page,
    context,
  }) => {
    const only = what === "the only box is ticked";
    const route = `/?mock=1&scenario=${only ? "box-running" : "boxes"}`;
    const ready = async (tab: Page) => {
      // At a desk, the list stands beside what's open.
      await tab.setViewportSize({ width: 1280, height: 800 });
      await tab.goto(route);
      await expect(tab.getByTestId("app-ready")).toBeVisible();
    };
    const open = (tab: Page) =>
      tab
        .getByRole("button", { name: "New agent", exact: true })
        .first()
        .click();
    await ready(page);
    if (!only) {
      // A start in a folder that no agent becomes ready in.
      await open(page);
      await place(page, "Box api").click();
      await screen(page)
        .getByRole("button", { name: "Another folder…" })
        .click();
      const sheet = page.getByRole("dialog", {
        name: /^(Another folder|Where)$/,
      });
      await sheet.getByLabel("Folder", { exact: true }).fill("typo");
      await sheet.getByRole("button", { name: "Use ~/typo" }).click();
      await field(page).fill("Say hello");
      await page.evaluate(() => window.__mockHub!.failNextBox("init_failed"));
      await start(page).click();
      await expect(page.getByTestId("start-failed")).toBeVisible();
    }
    const other = await context.newPage();
    await ready(other);
    await open(other);
    await field(other).fill("Words from the other tab");
    // Saved, by what a reload of that tab has.
    await other.reload();
    await expect(field(other)).toHaveValue("Words from the other tab");
    await other.close();
    await open(page);
    await expect(
      screen(page).locator('.place[aria-pressed="true"]'),
    ).toHaveCount(only ? 1 : 0);
    await page.waitForTimeout(500);
    await page.reload();
    await expect(page.getByTestId("app-ready")).toBeVisible();
    if (!(await screen(page).count())) await open(page);
    await expect(field(page)).toHaveValue("Words from the other tab");
  });

test("an agent is Starting until its first message is in", async ({ page }) => {
  await newAgent(page);
  await field(page).fill("Make a start page");
  // The hub takes the message and hears nothing of it yet.
  await page.evaluate(() => window.__mockHub!.failNextBox("unacknowledged"));
  await start(page).click();
  const chat = page.getByTestId("conversation");
  await expect(chat.locator("header").first()).toContainText("Starting…");
  await expect(
    page.getByTestId("agent-row").filter({ hasText: "Starting…" }),
  ).toHaveCount(1);
});

test("Start again leaves a form that holds something else as it is", async ({
  page,
}) => {
  await newAgent(page);
  const route = await failed(page, "deploy");
  await go(page, "/new");
  await harness(page).selectOption("Codex");
  // The failed one's words are in these, and still they're other words.
  await field(page).fill("do not deploy");
  await attach(page, "mine.md");
  await expect(chips(page)).toContainText("mine.md");
  await go(page, route);
  await again(page).press("Enter");
  await expect(kept(page)).toBeVisible();
  await expect(field(page)).toHaveValue("do not deploy");
  await expect(harness(page)).toHaveValue("Codex");
  await expect(chips(page)).toHaveCount(1);

  await expect(kept(page)).toContainText("still in its conversation");

  // With nothing of its own left, the form takes the failed one, once.
  await field(page).fill("");
  await screen(page).getByRole("button", { name: "Remove mine.md" }).click();
  await expect(kept(page)).toHaveCount(0);
  for (let time = 0; time < 2; time++) {
    await go(page, route);
    await again(page).press("Enter");
    await expect(harness(page)).toHaveValue("Claude Code");
    await expect(field(page)).toHaveValue("deploy");
    await expect(kept(page)).toHaveCount(0);
  }
});

test("Start again speaks of no message where this device has none", async ({
  page,
}) => {
  await newAgent(page);
  const route = await failed(page, "deploy");
  await page.evaluate(() =>
    document
      .querySelector<HubFileView>("hub-file-view")!
      .model.boxSends.reset(),
  );
  await go(page, "/new");
  await field(page).fill("mine");
  await go(page, route);
  await again(page).press("Enter");
  await expect(field(page)).toHaveValue("mine");
  await expect(kept(page)).toHaveCount(0);
});

test("Start again changes nothing while another start waits", async ({
  page,
}) => {
  await newAgent(page);
  const route = await failed(page, "deploy");
  await go(page, "/new");
  await harness(page).selectOption("Codex");
  await page.evaluate(() => {
    const { model } = document.querySelector<HubFileView>("hub-file-view")!;
    const ask = model.askRequest.bind(model);
    model.askRequest = (message) =>
      message.t === "agent.start" ? new Promise(() => {}) : ask(message);
  });
  await field(page).fill("For Codex");
  // By key: a click where the last one was, this soon after it, is taken for a double tap.
  await field(page).press("Control+Enter");
  await expect(screen(page)).toContainText("Starting…");
  await go(page, route);
  await again(page).press("Enter");
  await expect(harness(page)).toHaveValue("Codex");
  await expect(field(page)).toHaveValue("For Codex");
  await expect(kept(page)).toBeVisible();
});

test("/model starts nothing and opens nothing where nothing can be started", async ({
  page,
}) => {
  await newAgent(page);
  await harness(page).selectOption("Claude Code");
  await place(page, "Box web").click();
  await expect(screen(page).getByTestId("model-button")).toHaveCount(0);
  await field(page).fill("/model");
  await expect(start(page)).toBeDisabled();
  await field(page).press("Control+Enter");
  await expect(page.getByRole("dialog", { name: "Model" })).toHaveCount(0);
  await expect(field(page)).toHaveValue("/model");
});
