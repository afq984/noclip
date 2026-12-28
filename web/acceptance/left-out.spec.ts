import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";
import type { LeftOut, TranscriptEvent } from "../shared/protocol.ts";

// A harness that doesn't use the settings of the folder it works in, until the user trusts it: one
// line above the conversation, once for each folder.

const warning =
  "Project-local config is <b>disabled</b>.\n    1. /home/u/w/.codex";
const command = ["codex"];
const answer = "Trust and continue";
const line = (page: Page) => page.locator(".left-out");
const open = async (page: Page, agent: string) => {
  await page.goto(`/a/box:host/${agent}?mock=1&scenario=box-host-mixed`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
};
const add = (page: Page, agent: string, folders: string[]) =>
  page.evaluate(
    ([agent, text, leftOut]) => {
      const events: TranscriptEvent[] = [
        {
          id: "900001:0",
          uid: "u:0",
          kind: "notice",
          code: "left-out",
          text,
          leftOut,
        },
        { id: "900002:0", kind: "text", text: "After it." },
      ];
      window.__mockHub!.appendEvents("box:host", `claude/${agent}`, events);
    },
    [agent, warning, { folders, command, answer } satisfies LeftOut] as const,
  );

test("the line says how to trust the folder", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await open(page, "a-2-idle");
  const at = (cwd: string) =>
    page.evaluate(
      (cwd) => window.__mockHub!.boxScene("a-2-idle", { cwd }),
      cwd,
    );
  await at("~/w x/sub");
  await add(page, "a-2-idle", ["~/w x/.codex", "~/w x/sub/.codex"]);
  const summary = line(page).locator("summary");
  await expect(summary).toHaveText(
    /^\s*Claude Code doesn’t use this folder’s own settings until you trust it\.\s+Details\s*$/,
  );
  const more = line(page).locator(".left-out-more");
  await expect(more).toBeHidden();
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(more).toBeVisible();
  const said = (await more.innerText()).split("\n").filter((s) => s.trim());
  expect(said.slice(0, 2)).toEqual([
    "Settings in ~/w x/.codex and ~/w x/sub/.codex can start programs without asking, so Claude Code wants you to trust the folder first. If you want them, run this on the computer noclip runs on, and choose “Trust and continue”:",
    "cd ~/'w x/sub' && codex",
  ]);
  expect(said).toContain(
    "New agents here then load them, this one after Stop and Resume.",
  );
  // The word stands at the end of its box, though the button has room for a longer one.
  const end = async (part: Locator) => {
    const box = (await part.boundingBox())!;
    return box.x + box.width;
  };
  const box = more.locator(".terminal-command");
  const gap =
    (await end(box)) - (await end(box.getByText("Copy", { exact: true })));
  expect(gap).toBeGreaterThan(0);
  expect(gap).toBeLessThan(40);
  await more.getByRole("button", { name: "Copy" }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    "cd ~/'w x/sub' && codex",
  );
  // The harness's own words are text, whatever is in them.
  await expect(more.locator(".as-written")).toHaveCount(0);
  await more.getByRole("button", { name: "Show original" }).click();
  expect(await more.locator(".as-written").innerText()).toBe(warning);
  // Nor for a name that would show another command than the one that's copied.
  for (const cwd of ["~/w\nx", "~/w\u202ex"]) {
    await at("~/w");
    await expect(more.locator(".terminal-command")).toHaveCount(1);
    await at(cwd);
    await expect(more.locator(".terminal-command")).toHaveCount(0);
    await expect(more).toContainText(
      "noclip can’t write a command for this folder’s name.",
    );
  }
  // While the agent's folder isn't known, no other is named: the user would trust that one.
  await at("");
  await expect(more).toContainText("wants you to trust the folder first.");
  await expect(more).not.toContainText("choose");
  await expect(more).not.toContainText("noclip can’t");
  await expect(more.locator(".terminal-command")).toHaveCount(0);
});

test("the line comes once for a folder, and stays where it came", async ({
  page,
}) => {
  await open(page, "a-2-idle");
  await add(page, "a-2-idle", ["~/w/.codex"]);
  await expect(line(page)).toBeVisible();
  // Another agent of that folder goes without it, also after a reload.
  for (const agent of ["a-6-working", "a-6-working"]) {
    await open(page, agent);
    await add(page, agent, ["~/w/.codex"]);
    await expect(page.getByText("After it.")).toBeVisible();
    await expect(line(page)).toHaveCount(0);
  }
  await open(page, "a-2-idle");
  await add(page, "a-2-idle", ["~/w/.codex"]);
  await expect(line(page)).toBeVisible();
  // A folder that hasn't been named yet has the line, whatever else is named with it.
  await open(page, "a-6-working");
  await add(page, "a-6-working", ["~/w/.codex", "~/w/sub/.codex"]);
  await expect(line(page)).toBeVisible();
});
