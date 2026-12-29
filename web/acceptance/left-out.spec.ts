import { test, expect } from "../shared/browser-test.ts";

test("an old folder warning leaves the conversation readable", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    const old = {
      id: "900001:0" as const,
      uid: "u:0",
      kind: "notice" as const,
      code: "left-out" as const,
      text: "Project-local config is disabled.",
      leftOut: {
        folders: ["~/w/.codex"],
        command: ["codex"],
        answer: "Trust and continue",
      },
    };
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      old,
      { id: "900002:0", kind: "text", text: "After it." },
    ]);
  });
  await expect(page.getByText("After it.")).toBeVisible();
  await expect(page.locator(".left-out")).toHaveCount(0);
  await expect(page.getByTestId("transcript")).not.toContainText(
    "Project-local config is disabled.",
  );
});
