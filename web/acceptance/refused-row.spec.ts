import { test, expect } from "../shared/browser-test.ts";
import type { Asked, TranscriptEvent } from "../shared/protocol.ts";

// What an agent asked and noclip couldn't pass on stands in the conversation, in full and with
// nothing to open.

test("a request that noclip refused says what was asked and what became of it", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  const add = (from: number, all: [string, Asked][], prompt = "") =>
    page.evaluate(
      ([from, all, prompt]) => {
        const events: TranscriptEvent[] = all.map(([text, asked], i) => ({
          id: `${from + i}:0`,
          kind: "notice",
          code: "refused",
          text,
          asked,
        }));
        if (prompt)
          events.push({
            id: `${from + all.length}:0`,
            kind: "user",
            source: "prompt",
            text: prompt,
          });
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events);
      },
      [from, all, prompt] as const,
    );
  const said = async (n: number) =>
    (
      await page
        .locator(`[data-event-id="u-${n}:0"]`)
        .getByTestId("refused-row")
        .innerText()
    )
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean);
  const hidden = "Not answered: noclip couldn’t pass it on.";
  const answer = `${hidden} You can answer in a message.`;
  await add(900001, [
    ["Which <b>one</b>?\n• Postgres – as in production", { what: "question" }],
    [
      "Name\nWho?\n\nWord\nAnd?",
      { what: "question", several: true, secret: true },
    ],
    ["Which one?", { what: "question", subagent: true }],
    ["Sign in.\nhttps://example.com/in", { what: "server", from: "srv" }],
    ["rm -r build", { what: "command", folder: "/w", reason: "It is old." }],
    ["To fix it.", { what: "files", subagent: true }],
    ["", { what: "access" }],
    ["attestation/generate", { what: "other" }],
  ]);
  await expect(page.getByTestId("refused-row")).toHaveCount(8);
  expect(await said(900001)).toEqual([
    "Question",
    "Which <b>one</b>?",
    "• Postgres – as in production",
    answer,
  ]);
  // Nothing comes before the words, or between them, that isn't the agent's.
  expect(
    await page
      .locator('[data-event-id="u-900001:0"] .as-written')
      .evaluate((e) => e.textContent),
  ).toBe("Which <b>one</b>?\n• Postgres – as in production");
  expect((await said(900002)).at(-1)).toBe(
    "Not answered: noclip couldn’t pass them on.",
  );
  expect(await said(900003)).toEqual([
    "Question from a subagent",
    "Which one?",
    hidden,
  ]);
  expect(await said(900004)).toEqual([
    "Question from the MCP server srv",
    "Sign in.",
    "https://example.com/in",
    hidden,
  ]);
  const refused = "Refused: noclip couldn’t ask you.";
  expect(await said(900005)).toEqual([
    "Asked to run a command",
    "rm -r build",
    "In /w",
    "It is old.",
    refused,
  ]);
  expect(await said(900006)).toEqual([
    "A subagent asked to change files",
    "To fix it.",
    refused,
  ]);
  expect(await said(900007)).toEqual(["Asked for more access", refused]);
  expect(await said(900008)).toEqual([
    "Asked noclip for something it can’t do",
    "attestation/generate",
    "Refused.",
  ]);
  await expect(page.getByTestId("refused-row").locator("a")).toHaveCount(0);
  // A long name is there in full on a small phone too, the icon on its first line.
  await page.setViewportSize({ width: 360, height: 640 });
  const from = "a_calendar_of_a_whole_company_and_its_guests";
  await add(900009, [["When?", { what: "server", from }]]);
  const head = page.locator('[data-event-id="u-900009:0"] .step');
  await expect(head).toContainText(from);
  const [row, name, icon] = await Promise.all(
    [head, head.locator(".tool"), head.locator(".step-icon")].map((l) =>
      l.boundingBox(),
    ),
  );
  expect(name!.x + name!.width).toBeLessThanOrEqual(row!.x + row!.width);
  expect(name!.height).toBeGreaterThan(30);
  expect(name!.y + name!.height).toBeLessThanOrEqual(row!.y + row!.height);
  expect(icon!.y).toBeLessThan(name!.y + 10);
  await expect(page.locator("details [data-testid=refused-row]")).toHaveCount(
    0,
  );
  // It says so only as long as the agent takes messages.
  for (const [state, last] of [
    ["stopping", hidden],
    ["live", answer],
  ] as const) {
    await page.evaluate((state) => {
      window.__mockHub!.patchAgent("box:host", "a-2-idle", {
        driver: { state, run: "j-scenario" },
      });
    }, state);
    await expect.poll(async () => (await said(900001)).at(-1)).toBe(last);
  }
  // Once the user has written, the question is over.
  await add(900010, [], "Take Postgres.");
  await expect.poll(async () => (await said(900001)).at(-1)).toBe(hidden);
});
