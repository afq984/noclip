import { test, expect } from "../shared/browser-test.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// The hub's notes that an Interrupt ended a turn, and that a message was cut off: muted lines,
// never folded away.

test("an interrupted turn says so between its steps", async ({ page }) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("composer-input")).toBeVisible();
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
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events);
  });
  const row = page.locator('[data-event-id="u-900004:0"]');
  await expect(row).toBeVisible();
  await expect(row).toHaveText("Interrupted");
  await expect(row.locator("details")).toHaveCount(0);
  await expect(page.locator('details [data-event-id="u-900004:0"]')).toHaveCount(
    0,
  );
  // The steps on each side fold by themselves.
  await expect(page.locator(".folded-steps")).toHaveCount(2);
});

test("a message that was cut off stays, and the hub's words stand below it", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      { id: "900001:0", kind: "text", text: "The answer is n" },
      {
        id: "900001:1",
        kind: "notice",
        code: "cut-off",
        text: "Cut off. It's gone once you leave.",
      },
      {
        id: "900002:0",
        kind: "notice",
        code: "interrupted",
        text: "Interrupted",
      },
    ]),
  );
  const rows = page.locator('[data-event-id^="u-90000"]');
  await expect(rows).toHaveText([
    /^\s*The answer is n/,
    "Cut off. It's gone once you leave.",
    "Interrupted",
  ]);
  await expect(rows.nth(1).locator(".system-note")).toBeVisible();
  await expect(rows.locator("details")).toHaveCount(0);
});
