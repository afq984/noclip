import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What stands at the end of a box agent's conversation about how it ended
// (tasks/first-day-ux-2.md, choice 5).

const failure = (page: Page) => page.getByTestId("start-failed");
const transcript = (page: Page) => page.getByTestId("transcript");
const again = (page: Page) =>
  page.getByRole("button", { name: "Start again…" });

async function open(page: Page, scenario: string) {
  await page.goto(`/a/box:b-scenario/a-scenario?mock=1&scenario=${scenario}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const scene = (page: Page, change: object) =>
  page.evaluate((c) => window.__mockHub!.boxScene("a-scenario", c), change);

test.use({
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  isMobile: true,
});

test("a failed start says why, in the harness's own words", async ({
  page,
}) => {
  await open(page, "box-agent-failed");
  await expect(failure(page)).toContainText("Claude Code didn't start");
  await expect(failure(page)).not.toContainText("gave no reason");
  await expect(failure(page).locator("pre")).toHaveText(
    "Error: no API key found\n    at Session.start",
  );
  await expect(transcript(page)).not.toContainText("No conversation yet");
});

test("its words are text, and wrap", async ({ page }) => {
  await open(page, "box-agent-failed");
  await scene(page, {
    driver: {
      state: "failed",
      run: "j-scenario",
      reason: "init_failed",
      error: `<img src=x onerror=alert(1)> ${"x".repeat(400)}`,
    },
  });
  await expect(failure(page).locator("pre")).toContainText("<img src=x");
  await expect(failure(page).locator("img")).toHaveCount(0);
  expect(
    await failure(page)
      .locator("pre")
      .evaluate((el) => el.scrollWidth <= el.clientWidth),
  ).toBe(true);
});

test("where the hub knows the reason it says so, and shows the harness's words on demand", async ({
  page,
}) => {
  await open(page, "box-agent-open-elsewhere");
  await expect(failure(page)).toContainText("Codex didn't start");
  await expect(failure(page)).toContainText(
    "Codex still has this conversation open. If you've closed its terminal, try again in a minute.",
  );
  const words = failure(page).locator("pre");
  await expect(words).toBeHidden();
  await failure(page).getByText("Show original").click();
  await expect(words).toContainText("already has an active writer");
  await failure(page).getByText("Hide original").click();
  await expect(words).toBeHidden();
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
});

test("Start again… starts where the message above it does", async ({
  page,
}) => {
  await open(page, "box-agent-init-failed");
  const [message, words] = await Promise.all(
    [failure(page).locator(".start-failed-head"), again(page)].map((one) =>
      one.evaluate((element) => {
        const range = document.createRange();
        range.selectNodeContents(element);
        return Math.round(range.getClientRects()[0]!.x);
      }),
    ),
  );
  expect(words).toBe(message);
});

test("Start again opens New agent with the same place", async ({ page }) => {
  await open(page, "box-agent-init-failed");
  await expect(failure(page)).toContainText(
    "Claude Code didn't start and gave no reason.",
  );
  await again(page).click();
  await expect(page.getByTestId("new-agent")).toBeVisible();
  await expect(
    page.getByTestId("new-agent").locator(".place[aria-pressed=true]"),
  ).toContainText("Box agent-init-failed");
});

/** Starts an agent from New agent with a first message, and it doesn't become ready: the
 * message never reaches it. */
async function startFailing(page: Page) {
  await page.goto("/new?mock=1&scenario=box-running");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.locator(".new-agent .place").first().click();
  await page.evaluate(() => window.__mockHub!.failNextBox("init_failed"));
  await page.locator(".new-agent textarea").fill("Fix the flaky test.");
  await page.locator(".new-agent textarea").press("Control+Enter");
  await expect(page).toHaveURL(/\/a\/box:/);
}

test("and with the message this device sent", async ({ page }) => {
  await startFailing(page);
  await again(page).click();
  await expect(page.locator(".new-agent textarea")).toHaveValue(
    "Fix the flaky test.",
  );
});

test("a failed start's message stands with no card of its own", async ({
  page,
}) => {
  await startFailing(page);
  const message = page.getByTestId("pending-message");
  await expect(failure(page)).toBeVisible();
  await expect(message).toContainText("Fix the flaky test.");
  await expect(message.getByTestId("send-refusal")).toHaveCount(0);
  await expect(message.getByRole("button")).toHaveCount(0);
});

test("a failed Resume is resumed, not started again", async ({ page }) => {
  await open(page, "box-agent-resume-failed");
  await expect(failure(page)).toContainText("Claude Code didn't start");
  await expect(again(page)).toHaveCount(0);
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
});

const lost = "Part of its output may be missing.";
const moved =
  "It switched to another conversation, which noclip doesn't show. A message returns to this one.";

for (const [reason, sentence] of [
  ["output_lost", lost],
  ["session_moved", moved],
] as const)
  test(`a stopped agent with ${reason} says so at the end, in grey`, async ({
    page,
  }) => {
    await open(page, "box-agent-ended");
    await scene(page, {
      driver: { state: "stopped", run: "j-scenario", reason, resume: true },
    });
    const note = transcript(page).locator(".system-note", {
      hasText: sentence,
    });
    await expect(note).toHaveText(sentence);
    await expect(
      page.getByTestId("conversation").locator("header"),
    ).toContainText("Stopped");
  });

test("noclip cuts off an agent and checks the record before a resume", async ({
  page,
}) => {
  await open(page, "box-agent-models");
  const d = {
    run: "j-scenario",
    cutOff: "protocol",
    badLine: {
      kind: "invalid",
      prefix: "\x1b<img>" + "x".repeat(500),
      bytes: 700,
      more: true,
    },
  };
  const cut = page.getByTestId("cut-off");
  const resume = page.getByText("Send resumes the agent");
  await scene(page, { status: "unknown", driver: { ...d, state: "stopping" } });
  await expect(cut).toContainText("noclip is stopping this agent");
  await expect(resume).toHaveCount(0);
  await scene(page, {
    driver: {
      ...d,
      state: "stopped",
      checkingResume: true,
      closedQuestions: [
        {
          id: "q",
          kind: "ask",
          parts: [
            {
              question: "Build?",
              options: [{ label: "Yes", description: "Now" }, { label: "No" }],
            },
          ],
        },
      ],
    },
  });
  await expect(cut).toContainText("Checking if it can be resumed…");
  const question = page.getByTestId("closed-question");
  await expect(question.locator(".tool")).toHaveText("Question");
  await expect(question.locator("li")).toHaveText(["Yes · Now", "No"]);
  await expect(question).toContainText("Not answered: the agent was stopped.");
  await expect(again(page)).toHaveCount(0);
  await expect(resume).toHaveCount(0);
  await scene(page, { driver: { ...d, state: "stopped", resume: true } });
  await expect(resume).toBeVisible();
  await expect(page.getByTestId("outcome-unknown")).toHaveCount(0);
  await cut.getByText("Show the line").click();
  await expect(cut.locator("pre")).toContainText("\\u001b<img>");
  await expect(cut.locator("img")).toHaveCount(0);
  expect(
    await cut.locator("pre").evaluate((el) => el.scrollWidth <= el.clientWidth),
  ).toBe(true);
  await scene(page, {
    driver: { ...d, state: "stopped", missingRecord: true },
  });
  await expect(resume).toHaveCount(0);
  await expect(again(page)).toBeVisible();
  await scene(page, { driver: { run: "second", state: "live" } });
  await expect(cut).toHaveCount(0);
});

test("a box login rejection follows the agent report, never the error text", async ({
  page,
}) => {
  await open(page, "box-agent-models");
  const line = page.getByTestId("login-rejected");
  await page.evaluate(() => {
    window.__mockHub!.patchBox("b-scenario", { label: "work" });
    window.__mockHub!.appendEvents("box:b-scenario", "claude/a-scenario", [
      {
        id: "900:0",
        kind: "text",
        text: "Failed to authenticate. API Error: 401",
      },
    ]);
  });
  await expect(transcript(page)).toContainText("API Error: 401");
  await expect(line).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 123,
      loginRejectedSince: 123,
    }),
  );
  await expect(line).toHaveText("Box work's Claude Code login was rejected.");
  await expect(transcript(page)).toContainText("API Error: 401");
  await expect(line.locator(".start-failed-head")).toBeVisible();
  for (const status of ["working", "blocked", "idle"] as const) {
    await page.evaluate(
      (status) =>
        window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
          status,
        }),
      status,
    );
    await expect(line).toHaveCount(status === "idle" ? 1 : 0);
  }
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      kind: "other",
      harnessName: "",
    }),
  );
  await expect(line).toHaveText("Box work's login was rejected.");
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 0,
      loginRejectedSince: 0,
    }),
  );
  await expect(line).toHaveCount(0);
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:host", "a-2-idle", {
      loginRejectedAt: 123,
      loginRejectedSince: 123,
    }),
  );
  await expect(line).toHaveCount(0);
});

test("a box login rejection waits for the newer send and turn", async ({
  page,
}) => {
  await open(page, "box-agent-models");
  const line = page.getByTestId("login-rejected");
  await page.evaluate(() => {
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      loginRejectedAt: 123,
    });
    window.__mockHub!.holdSendRequests(true);
  });
  await expect(line).toBeVisible();
  await page.getByTestId("composer-input").fill("Try again");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toContainText("Sending");
  await expect(line).toHaveCount(0);
  // The mock's delivery sets the agent to work. The post may still be on its
  // way here, so the test doesn't set that itself: it would queue the message.
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect(page.getByTestId("pending-message")).toHaveCount(0);
  await expect(page.locator(".working-text")).toBeVisible();
  await expect(line).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      status: "idle",
      loginRejectedAt: 456,
    }),
  );
  await expect(line).toBeVisible();
});
