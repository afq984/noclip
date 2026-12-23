import { test, expect } from "../shared/browser-test.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// The hub's note that an Interrupt ended a turn: a muted line, never folded away.

test("an interrupted turn says so between its steps", async ({ page }) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator("[data-event-id]").first()).toBeVisible();
  await page.evaluate(() => {
    const call = (n: number): TranscriptEvent => ({
      id: `${900000 + n}:0`,
      kind: "call",
      tool: "exec",
      callId: `c${n}`,
      name: "Bash",
      title: `step ${n}`,
    });
    const events: TranscriptEvent[] = [
      ...[1, 2, 3].map(call),
      {
        id: "900004:0",
        kind: "notice",
        code: "interrupted",
        text: "Interrupted",
      },
      ...[5, 6, 7].map(call),
    ];
    window.__mockHub!.appendChatEvents(events);
  });
  const row = page.locator('[data-event-id="900004:0"]');
  await expect(row).toBeVisible();
  await expect(row).toHaveText("Interrupted");
  await expect(row.locator("details")).toHaveCount(0);
  await expect(page.locator('details [data-event-id="900004:0"]')).toHaveCount(
    0,
  );
  // The steps on each side fold by themselves.
  await expect(page.locator(".folded-steps")).toHaveCount(2);
});
