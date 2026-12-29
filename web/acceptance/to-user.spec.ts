import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };

// What an agent sends the user while its turn goes on (`toUser`) stays in sight when the turn
// folds, and the answer that follows is the answer by itself.

test("it stays in sight in a folded turn, and Copy of the answer leaves it", async ({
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
  ].map((e, i) => ({ id: `${i}:0`, ts: "2026-01-02T03:04:05Z", ...e }));
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({ json: { ...claude, events } }),
  );
  await page.goto("/a/local/claude?mock=1");
  const log = page.getByRole("log");
  await expect(log.getByRole("button", { name: /^Worked/ })).toBeVisible();
  await expect(log.getByText("Tests pass so far.")).toBeVisible();
  await expect(log.getByText("Which of the two?")).toBeHidden();
  await log.getByRole("button", { name: "Copy answer" }).click();
  expect(
    await page.evaluate(() => (window as unknown as { copied: string }).copied),
  ).toBe("I took the first.\n\nDone.");
});
