import { test, expect } from "../shared/browser-test.ts";

// An agent that a later version of the hub left, of a harness that this one can't start. This
// one only lists and ends it, and its page says so.
test("an agent of a harness this version can't start says what it can't do, and is ended", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-later",
  );
  const hint = page.locator("#composer-hint");
  await expect(page.getByTestId("transcript")).toContainText(
    "This version of noclip can't show conversations with Codex. This one is kept, and shows again after an update.",
  );
  await expect(hint).toHaveText(
    "Can't send to Codex with this version of noclip",
  );
  await page.getByTestId("composer-input").fill("Hello?");
  await expect(page.getByTestId("composer-send")).toBeDisabled();
  await page.getByRole("button", { name: "More", exact: true }).click();
  // At its start: the button that answers comes under its middle, and a second press there at once
  // is taken for a double tap (press-guard.ts).
  await page
    .getByRole("button", { name: "Stop agent…" })
    .click({ position: { x: 8, y: 8 } });
  const dialog = page.getByRole("dialog", { name: "Stop agent" });
  await expect(dialog).toContainText(
    "Ends the agent and its unfinished work. The conversation stays, and a message resumes it after an update.",
  );
  await expect(dialog).not.toContainText("press Stop");
  await dialog.getByRole("button", { name: "Stop agent" }).click();
  await expect(page.locator(".conv-header .meta")).toContainText("Stopped");
  await expect(hint).toHaveText(
    "Can't resume Codex with this version of noclip",
  );
  await expect(page.getByTestId("resume")).toHaveCount(0);
  await expect(page.getByTestId("transcript")).toContainText(
    "This one is kept",
  );
});

test("what waits for such an agent says when it goes out", async ({ page }) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await page.getByTestId("composer-input").fill("/clear");
  await page.getByTestId("composer-send").click();
  const waits = page.getByTestId("pending-message");
  await expect(waits).toContainText("Waiting · clears after this turn");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      harnessName: "Codex",
      transcript: false,
    }),
  );
  await expect(waits).toContainText("Waiting · goes out after an update");
  await expect(page.locator("#composer-hint")).toHaveText(
    "Can't send to Codex with this version of noclip. What's waiting goes out after an update.",
  );
});
