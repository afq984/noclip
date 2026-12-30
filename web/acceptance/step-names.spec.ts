import { test, expect } from "../shared/browser-test.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// A step is called by noclip's word for its tool, where the hub gives one (`label`).

test("a step with a label is called by it, one without by the tool's name", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate(() => {
    const call = (
      n: number,
      name: string,
      label?: string,
    ): TranscriptEvent => ({
      id: `${900000 + n}:0`,
      kind: "call",
      tool: "exec",
      callId: `c${n}`,
      name,
      ...(label ? { label } : {}),
      title: `step ${n}`,
    });
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      call(1, "exec_command", "Command"),
      call(2, "Bash"),
    ]);
  });
  const name = (n: number) =>
    page.locator(`[data-event-id="u-${900000 + n}:0"] .tool`);
  await expect(name(1)).toHaveText("Command");
  await expect(name(2)).toHaveText("Bash");
});
