import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

// A question and its answer stay to be read in the conversation (tasks/first-day-ux-5.md, 6).

const asked = {
  question: "Which page should I fix first?",
  options: [
    { label: "Getting started", description: "Most visitors land there" },
    { label: "Reference", description: "It has the most broken links" },
  ],
};
const call = (n: number, callId: string, more: object = {}) =>
  ({
    id: `${900000000 + n}:${0}` as const,
    kind: "call",
    uid: `${callId}-call`,
    callId,
    name: "AskUserQuestion",
    tool: "question",
    title: asked.question,
    questions: [asked],
    ...more,
  }) as TranscriptEvent;
const result = (n: number, callId: string, more: object = {}) =>
  ({
    id: `${900000000 + n}:${0}` as const,
    kind: "result",
    uid: `${callId}-result`,
    callId,
    status: "ok",
    lines: 1,
    text: "Your questions have been answered.",
    ...more,
  }) as TranscriptEvent;
const append = (page: Page, events: TranscriptEvent[]) =>
  page.evaluate(
    (events) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events),
    events,
  );
const rows = (page: Page) => page.getByTestId("question-row");

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test.beforeEach(async ({ page }) => {
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("composer-input")).toBeVisible();
  });

  test("an answered question is a row with its answer, and opens on the choices", async ({
    page,
  }) => {
    await append(page, [
      call(1, "q1"),
      result(2, "q1", {
        answers: [{ question: asked.question, answer: "Reference" }],
      }),
    ]);
    const row = rows(page);
    await expect(row.getByRole("button")).toHaveText(
      /Question\s*Which page should I fix first\?/,
    );
    await expect(row.locator(".question-answer")).toHaveText("Reference");
    await expect(page.locator("hub-transcript")).not.toContainText(
      "AskUserQuestion",
    );
    await row.getByRole("button").click();
    // Marked among the choices, it isn't said a second time.
    await expect(row.locator(".question-answer")).toHaveCount(0);
    const options = row.getByRole("listitem");
    await expect(options).toHaveCount(2);
    await expect(row.locator(".chosen")).toHaveText(/Chosen: Reference/);
    // The tool's own text says it all again.
    await expect(row).not.toContainText("have been answered");
  });

  test("several choices are each marked, and a typed answer is shown", async ({
    page,
  }) => {
    const second = { question: "And which style?", options: asked.options };
    await append(page, [
      call(1, "q2", {
        questions: [{ ...asked, multiple: true }, second],
      }),
      result(2, "q2", {
        answers: [
          { question: asked.question, answer: "Getting started, Reference" },
          { question: second.question, answer: "Neither, keep it" },
        ],
      }),
    ]);
    const row = rows(page);
    await expect(row.locator(".question-answer")).toHaveText(
      "Getting started, Reference · Neither, keep it",
    );
    await expect(row.getByRole("button")).toContainText("1 more");
    await row.getByRole("button").click();
    await expect(row.locator(".chosen")).toHaveText([
      /Getting started/,
      /Reference/,
      /Your answer: Neither, keep it/,
    ]);
  });

  test("words typed beside a choice are shown with it", async ({ page }) => {
    await append(page, [
      call(1, "q4", { questions: [{ ...asked, multiple: true }] }),
      result(2, "q4", {
        answers: [
          { question: asked.question, answer: "Reference, and the FAQ" },
        ],
      }),
    ]);
    await rows(page).getByRole("button").click();
    await expect(rows(page).locator(".chosen")).toHaveText([
      /Chosen: Reference/,
      /Your answer: and the FAQ/,
    ]);
  });

  test("an answer that belongs to no one question stays in its line", async ({
    page,
  }) => {
    const second = { question: "And which style?", options: asked.options };
    await append(page, [
      call(1, "q5", { questions: [asked, second] }),
      result(2, "q5", { answers: [{ question: "", answer: "Ask me later" }] }),
    ]);
    await rows(page).getByRole("button").click();
    await expect(rows(page).locator(".question-answer")).toHaveText(
      "Ask me later",
    );
    await expect(rows(page).locator(".chosen")).toHaveCount(0);
  });

  test("a reply to no one question has no colon before it", async ({
    page,
  }) => {
    // What's written under a tool's result, for one that isn't drawn as a question.
    await append(page, [
      call(1, "q6", { name: "Ask", tool: "other", questions: undefined }),
      result(2, "q6", { answers: [{ question: "", answer: "Neither." }] }),
    ]);
    const step = page.locator("hub-transcript").getByTestId("tool-toggle");
    await step.click();
    await expect(
      page.locator(".tool-result p", { hasText: "Neither." }),
    ).toHaveText("Neither.");
  });

  for (const status of ["denied", "stopped"])
    test(`an unanswered one (${status}) says so, and turning to planning is said in words`, async ({
      page,
    }) => {
      await append(page, [
        call(1, "q3"),
        result(2, "q3", { status, text: "The user said no." }),
        {
          id: `${900000003}:${0}` as const,
          kind: "call",
          uid: "p",
          callId: "p",
          name: "EnterPlanMode",
          tool: "other",
          title: "EnterPlanMode",
        } as TranscriptEvent,
      ]);
      const line = rows(page).locator(".question-answer");
      await expect(line).toHaveText("Not answered");
      await expect(page.locator("hub-transcript")).toContainText(
        "Started planning",
      );
      await expect(page.locator("hub-transcript")).not.toContainText(
        "EnterPlanMode",
      );
      await rows(page).getByRole("button").click();
      await expect(rows(page)).toContainText("The user said no.");
      await expect(line).toHaveText("Not answered");
    });
});

test("while the card asks it, the conversation has no row for it", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  await expect(page.getByTestId("ask-card")).toBeVisible();
  const key = await page.evaluate(
    () =>
      window.__mockHub!.inspect().agents.find((a) => a.term === "a-scenario")!
        .conv!.key,
  );
  await page.evaluate(
    ({ key, events }) =>
      window.__mockHub!.appendEvents("box:b-scenario", key, events),
    {
      key,
      events: [
        {
          id: `${900000000}:${0}` as const,
          kind: "text",
          text: "I need to know one thing.",
        } as TranscriptEvent,
        call(1, "open"),
      ],
    },
  );
  await expect(page.locator("hub-transcript")).toContainText(
    "I need to know one thing.",
  );
  await expect(rows(page)).toHaveCount(0);
});
