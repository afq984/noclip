import { test, expect } from "../shared/browser-test.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// A turn that failed has no message of the agent's: a row at its end says why.

test("a failed turn says why between its steps", async ({ page }) => {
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
    const failed = (n: number, text: string): TranscriptEvent => ({
      id: `${900000 + n}:0`,
      kind: "notice",
      code: "failed",
      text,
    });
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      ...[1, 2, 3].map(call),
      failed(4, "The model <b>*Big 1.0*</b> is not allowed.\nAsk for it."),
      ...[5, 6, 7].map(call),
      failed(8, ""),
      failed(9, '{"error":{"message":"Not <b>allowed</b>."}}'),
    ]);
  });
  const row = page.locator('[data-event-id="u-900004:0"]');
  // The reason is text, whatever is in it, with its line ends, and there's nothing to open.
  await expect(row.locator(".start-failed-head")).toHaveText(
    "Stopped by an error",
  );
  const why = row.locator(".as-written");
  await expect(why).toBeVisible();
  expect(await why.innerText()).toBe(
    "The model <b>*Big 1.0*</b> is not allowed.\nAsk for it.",
  );
  await expect(row.locator("details")).toHaveCount(0);
  await expect(page.locator('details [data-event-id="u-900004:0"]')).toHaveCount(
    0,
  );
  // The steps on each side fold by themselves.
  await expect(page.locator(".folded-steps")).toHaveCount(2);
  await expect(page.locator('[data-event-id="u-900008:0"]')).toContainText(
    "gave no reason.",
  );
  // Of an error in JSON the message is shown first, and all of it is a tap away.
  const json = page.locator('[data-event-id="u-900009:0"]');
  await expect(json.locator(".as-written")).toHaveText("Not <b>allowed</b>.");
  await json.getByRole("button", { name: "Show original" }).click();
  await expect(json.locator(".as-written")).toHaveText(
    '{"error":{"message":"Not <b>allowed</b>."}}',
  );
  await expect(row.getByRole("button")).toHaveCount(0);
});

test("a turn's error keeps its distance from the answer's line above it", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.evaluate(() =>
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      { id: "900:0", kind: "user", source: "prompt", text: "Go on." },
      { id: "901:0", kind: "text", text: "Done." },
      { id: "902:0", kind: "notice", code: "failed", text: "Overloaded." },
    ]),
  );
  const line = page.locator(".said-line").last();
  const failed = page.locator(".turn-failed");
  await expect(line).toBeVisible();
  await expect(failed).toBeVisible();
  const [above, below] = [await line.boundingBox(), await failed.boundingBox()];
  expect(below!.y - above!.y - above!.height).toBeCloseTo(16, 0);
});
