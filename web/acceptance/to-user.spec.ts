import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

// What an agent sends the user while its turn goes on (`toUser`) stays in sight when the turn
// folds, with a time and Copy of its own, and the answer that follows is the answer by itself.

test("it stays in sight in a folded turn, and it and the answer are copied apart", async ({
  page,
}) => {
  await page.addInitScript(() =>
    Object.defineProperty(navigator, "clipboard", {
      value: {
        writeText: async (text: string) => {
          (window as unknown as { copied: string }).copied = text;
        },
      },
    }),
  );
  const step = (n: number) => [
    { kind: "call", tool: "exec", callId: `c${n}`, name: "Bash", title: "ls" },
    { kind: "result", callId: `c${n}`, status: "ok", text: "", lines: 0 },
  ];
  const events = [
    { kind: "user", source: "prompt", text: "Do it." },
    ...step(1),
    { kind: "text", text: "Which of the two?" },
    ...step(2),
    { kind: "text", text: "Tests pass so far.", toUser: true },
    ...step(3),
    { kind: "text", text: "I took the first." },
    { kind: "text", text: "Done." },
    { kind: "user", source: "prompt", text: "And the other?" },
    // Its own time isn't known: the answer's doesn't stand in for it.
    { kind: "text", text: "Which one?", toUser: true, ts: undefined },
    ...step(4),
    { kind: "text", text: "Skipped." },
  ].map((e, i) => ({ id: `${i}:0`, ts: "2026-01-02T03:04:05Z", ...e }));
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({ json: { ...claude, events } }),
  );
  await page.goto("/a/local/claude?mock=1");
  const log = page.getByRole("log");
  await expect(log.getByRole("button", { name: /^Worked/ })).toBeVisible();
  await expect(log.getByText("Tests pass so far.")).toBeVisible();
  await expect(log.getByText("Which of the two?")).toBeHidden();
  const copied = () =>
    page.evaluate(() => (window as unknown as { copied: string }).copied);
  const messages = log.getByRole("button", { name: "Copy message" }),
    answers = log.getByRole("button", { name: "Copy answer" });
  await answers.first().click();
  expect(await copied()).toBe("I took the first.\n\nDone.");
  const lines = log.locator(".said-line");
  await expect(lines).toHaveCount(4);
  await expect(lines.nth(0).locator("time")).toHaveCount(1);
  await lines.nth(0).getByRole("button", { name: "Copy message" }).click();
  expect(await copied()).toBe("Tests pass so far.");
  await expect(lines.nth(2).locator("time")).toHaveCount(0);
  await lines.nth(2).getByRole("button", { name: "Copy message" }).click();
  expect(await copied()).toBe("Which one?");
  // The user's own two, and the two that were sent.
  await expect(messages).toHaveCount(4);
  await expect(answers).toHaveCount(2);
});
