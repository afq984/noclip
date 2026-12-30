import { readFileSync } from "node:fs";
import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Agent } from "../shared/protocol.ts";

// "Continue in a terminal…": the way out of noclip for a host agent's conversation.

const session = "0199c2f4-5e1a-7c33-9b2d-4a6f8e1c9d07";
const scene = (page: Page, change: Partial<Agent>) =>
  page.evaluate((c) => window.__mockHub!.boxScene("a-2-idle", c), change);
/** A host agent with a session, at rest. */
async function open(page: Page, change: Partial<Agent> = {}) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await scene(page, { sessionId: session, cwd: "~/s", ...change });
}
const menu = async (page: Page) => {
  await page.getByRole("button", { name: "More", exact: true }).click();
};
const item = (page: Page) =>
  page.getByRole("button", { name: "Continue in a terminal…" });
const sheet = (page: Page) =>
  page.getByRole("dialog", { name: "Continue in a terminal" });
const command = (page: Page) => sheet(page).locator("code");
const stop = (page: Page) =>
  sheet(page).getByRole("button", { name: "Stop agent" });
const ask = async (page: Page) => {
  await menu(page);
  await item(page).click();
};
const ended = {
  state: "stopped",
  run: "j-scenario",
  resume: true,
} as const;

for (const [device, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("the Stop comes first, then the command, in the same sheet", async ({
      page,
      context,
    }) => {
      await context.grantPermissions(["clipboard-read", "clipboard-write"]);
      await open(page);
      await ask(page);
      await expect(sheet(page)).toContainText(
        "Stop the agent first. With both open, messages get lost.",
      );
      await expect(sheet(page)).not.toContainText("unfinished");
      await expect(command(page)).toHaveCount(0);
      await stop(page).click();
      await expect(command(page)).toHaveText(
        `cd ~/s && claude --resume ${session}`,
      );
      await expect(sheet(page)).toContainText(
        "To come back, end it in the terminal, then send a message here. Never use both at once: messages get lost.",
      );
      await sheet(page).getByRole("button", { name: "Copy" }).click();
      await expect(
        sheet(page).getByRole("status").getByText("Copied"),
      ).toHaveCount(1);
      expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
        `cd ~/s && claude --resume ${session}`,
      );
    });
  });

test("a working agent is said to lose its unfinished work", async ({
  page,
}) => {
  await open(page, { status: "working" });
  await ask(page);
  await expect(sheet(page)).toContainText(
    "Stop the agent first; its unfinished work ends. With both open, messages get lost.",
  );
});

// The hub's tests run the same lines in a shell, and one with Claude Code (boxes/bothways_test.go).
const lines = JSON.parse(
  readFileSync(
    new URL("../lit/testdata/terminal-lines.json", import.meta.url),
    "utf8",
  ),
) as { cwd: string; command: string }[];
for (const { cwd, command: line } of lines)
  test(`the folder is written so that the shell takes it: ${cwd}`, async ({
    page,
  }) => {
    await open(page, { cwd, driver: ended });
    await ask(page);
    await expect(command(page)).toHaveText(line.replace("SESSION", session));
  });

test("where the browser refuses the clipboard, the command is selected", async ({
  page,
}) => {
  await open(page, { driver: ended });
  await page.evaluate(() =>
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: () => Promise.reject(new Error("refused")) },
    }),
  );
  await ask(page);
  await sheet(page).getByRole("button", { name: "Copy" }).click();
  await expect
    .poll(() => page.evaluate(() => getSelection()!.toString()))
    .toBe(`cd ~/s && claude --resume ${session}`);
  await expect(sheet(page).getByRole("button", { name: "Copy" })).toBeVisible();
});

test("a failed start that had a conversation gives the command", async ({
  page,
}) => {
  await open(page, {
    driver: { state: "failed", run: "j-scenario", reason: "init_failed" },
  });
  await ask(page);
  await expect(command(page)).toBeVisible();
});

test("an end that isn't known gives no command", async ({ page }) => {
  await open(page, {
    driver: {
      state: "unconfirmed",
      run: "j-scenario",
      reason: "exit_unknown",
    },
  });
  await ask(page);
  await expect(sheet(page)).toContainText(
    "noclip can’t tell whether the agent has ended. Stop the host to be sure.",
  );
  await expect(command(page)).toHaveCount(0);
  await expect(stop(page)).toHaveCount(0);
});

test("a Resume elsewhere takes the sheet away", async ({ page }) => {
  await open(page, { driver: ended });
  await ask(page);
  await expect(command(page)).toBeVisible();
  await scene(page, { driver: { state: "live", run: "j-next" } });
  await expect(sheet(page)).toHaveCount(0);
});

test("without a session there's no such item", async ({ page }) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await scene(page, { sessionId: "" });
  await menu(page);
  await expect(page.getByRole("button", { name: "Stop agent…" })).toBeVisible();
  await expect(item(page)).toHaveCount(0);
});

test("a box's agent has none", async ({ page }) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-waiting",
  );
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate(
    (sessionId) => window.__mockHub!.boxScene("a-scenario", { sessionId }),
    session,
  );
  await menu(page);
  await expect(item(page)).toHaveCount(0);
});

test("offline the command of an ended agent stays, with what that risks", async ({
  page,
}) => {
  await open(page, { driver: ended });
  await ask(page);
  await expect(command(page)).toBeVisible();
  await expect(sheet(page)).not.toContainText("isn’t connected");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(sheet(page)).toContainText(
    "noclip isn’t connected, so the agent may be running again. With both open, messages get lost.",
  );
  await expect(command(page)).toBeVisible();
});

test("offline a running agent gets no command and no Stop", async ({
  page,
}) => {
  await open(page);
  await ask(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(sheet(page)).toContainText("Needs a live connection");
  await expect(stop(page)).toBeDisabled();
  await expect(command(page)).toHaveCount(0);
});

for (const [what, cwd] of [
  ["a control character", "~/a\u001b[201~b"],
  ["one that turns the text's direction", "~/a\u202eb"],
] as const)
  test(`a folder name with ${what} gets no command`, async ({ page }) => {
    await open(page, { cwd, driver: ended });
    await ask(page);
    await expect(sheet(page)).toContainText(
      "noclip can’t write a command for this folder’s name.",
    );
    await expect(command(page)).toHaveCount(0);
  });
