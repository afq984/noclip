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
const again = (page: Page) =>
  page.getByRole("button", { name: "Start again…" });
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
  await page.getByRole("button", { name: "New agent" }).click();
  await place(page, "Host ·").click();
  await expect(harness(page)).toBeVisible();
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
      if (key === "agentStart") await gate;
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
