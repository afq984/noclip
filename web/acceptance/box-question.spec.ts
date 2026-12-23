import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { BoxFailure } from "../shared/mock-box-hub.ts";

// A box or host agent's open question: answered on the card, or from the field. A plan, and
// whatever else can't be answered, is only read.

const card = (page: Page) => page.getByTestId("ask-card");
const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const hint = (page: Page) => page.locator("#composer-hint");
const receipt = (page: Page) => page.getByTestId("ask-receipt");
const answers = (page: Page) => page.getByTestId("ask-send");
const pick = (page: Page, label: string) =>
  card(page).locator("label.opt").filter({ hasText: label }).click();
const posted = (page: Page) =>
  page.evaluate(() =>
    window
      .__mockHub!.inspect()
      .sends.filter((s) => s.request.m.startsWith("box:"))
      .map((s) => ({ kind: s.request.kind, ...s.request.payload })),
  );
const fail = (page: Page, failure: BoxFailure) =>
  page.evaluate((f) => window.__mockHub!.failNextBox(f), failure);

async function open(page: Page, scenario = "box-agent-question") {
  await page.goto(`/a/box:b-scenario/a-scenario?mock=1&scenario=${scenario}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(card(page)).toBeVisible();
}
/** Picks an option of the first question and sends it, once the card takes a press. */
async function choose(page: Page, label = "One") {
  await pick(page, label);
  await expect(answers(page)).toBeEnabled();
  await page.waitForTimeout(650);
  await answers(page).click();
}

for (const [device, viewport, touch] of [
  ["a phone", { width: 390, height: 844 }, true],
  ["a desk", { width: 1280, height: 800 }, false],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport, hasTouch: touch, isMobile: touch });

    test("questions are answered one after the other", async ({ page }) => {
      await open(page);
      await expect(card(page)).toContainText("Which generator?");
      await expect(answers(page)).toBeDisabled();
      // One question: there is nothing to count.
      await expect(answers(page)).toHaveText("Send answer");
      await expect(card(page)).not.toContainText("answered");
      await choose(page);
      await expect(receipt(page)).toHaveText("You chose One");
      await expect(card(page)).toContainText("Which theme?");
      await choose(page, "Two");
      await expect(card(page)).toHaveCount(0);
      await expect(receipt(page)).toHaveText("You chose Two");
      await expect(page.locator(".conv-header .meta")).toContainText("Working");
      expect(await posted(page)).toEqual([
        { kind: "ask", answers: [{ q: 0, picks: [0] }] },
        { kind: "ask", answers: [{ q: 0, picks: [1] }] },
      ]);
    });
  });

test("what's written into an empty field answers the question", async ({
  page,
}) => {
  await open(page);
  // With nothing written there's no line, and the button is Stop.
  await expect(hint(page)).toHaveCount(0);
  await expect(page.getByTestId("composer-stop")).toBeVisible();
  await field(page).fill("Neither, use Hugo");
  await expect(hint(page)).toHaveText(
    "Answers the question, instead of the options",
  );
  await send(page).click();
  await expect(receipt(page)).toHaveText("You typed an answer");
  await expect(field(page)).toHaveValue("");
  expect(await posted(page)).toEqual([
    { kind: "ask", text: "Neither, use Hugo" },
  ]);
});

test("text begun before the question is a message, which waits", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await field(page).fill("And add tests");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      status: "blocked",
      questions: [
        {
          id: "q-new",
          kind: "ask",
          since: 0,
          parts: [{ question: "Which?", options: [{ label: "A" }] }],
        },
      ],
    }),
  );
  await expect(card(page)).toBeVisible();
  await expect(hint(page)).toHaveText("Goes in once the question is answered");
  // Emptied, what's written next answers it.
  await field(page).fill("");
  await field(page).fill("The first");
  await expect(hint(page)).toHaveText(
    "Answers the question, instead of the options",
  );
});

for (const [failure, words] of [
  ["write_unknown", "Can’t tell if your answer counted."],
  ["question_gone", "The question is gone, so your answer wasn’t used."],
  ["answered_elsewhere", "Already answered from Work laptop"],
  ["question_answered", "Already answered on another device."],
  ["agent_gone", "The agent ended, so your answer wasn’t used."],
  ["run_changed", "The agent was restarted, so your answer wasn’t used."],
] as const)
  test(`an answer that ends ${failure} says so`, async ({ page }) => {
    await open(page);
    await fail(page, failure);
    await choose(page);
    await expect(receipt(page)).toHaveText(words);
  });

test("an answer that wasn't written leaves the card open, the pick kept", async ({
  page,
}) => {
  await open(page);
  await fail(page, "not_written");
  await choose(page);
  await expect(card(page)).toContainText(
    "Your answer didn’t reach the agent. Send it again.",
  );
  await expect(card(page).getByRole("radio", { name: "One" })).toBeChecked();
  await expect(answers(page)).toBeEnabled();
  await answers(page).click();
  await expect(receipt(page)).toHaveText("You chose One");
});

test("an unused typed answer goes back into the empty field", async ({
  page,
}) => {
  await open(page);
  await fail(page, "question_gone");
  await field(page).fill("Use Hugo");
  await send(page).click();
  await expect(receipt(page)).toHaveText(
    "The question is gone, so your answer wasn’t used.",
  );
  await expect(field(page)).toHaveValue("Use Hugo");
  expect(await posted(page)).toHaveLength(1);
});

test("an answer on its way locks the card, and says when it's late", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  await fail(page, "unacknowledged");
  await pick(page, "One");
  await page.clock.runFor(700);
  await answers(page).click();
  await expect(answers(page)).toHaveText("Sending…");
  await expect(answers(page)).toBeDisabled();
  await expect(card(page).getByRole("radio", { name: "One" })).toBeChecked();
  await expect(card(page).getByRole("radio", { name: "Two" })).toBeDisabled();
  await expect(card(page)).not.toContainText("Not confirmed yet");
  await page.clock.runFor(31_000);
  await expect(card(page)).toContainText("Not confirmed yet");
});

test("an answer the hub can't take yet is tried again by itself", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  await fail(page, "busy");
  await pick(page, "One");
  await page.clock.runFor(700);
  await answers(page).click();
  await expect(answers(page)).toHaveText("Sending…");
  await page.clock.runFor(6_000);
  await expect(receipt(page)).toHaveText("You chose One");
});

test("offline, the picks stay and nothing is sent", async ({ page }) => {
  await open(page);
  await pick(page, "One");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(card(page)).toContainText(
    "Offline. You can send this when you reconnect.",
  );
  await expect(answers(page)).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(answers(page)).toBeEnabled();
  await expect(card(page).getByRole("radio", { name: "One" })).toBeChecked();
  expect(await posted(page)).toEqual([]);
});

test("a question cut to fit is filled in", async ({ page }) => {
  await open(page, "box-agent-question-long");
  await expect(card(page)).toContainText(
    "Small and fast, one binary, and nothing else to install.",
  );
  await expect(card(page)).toContainText("Which colours should it have?");
  await expect(card(page)).toContainText("0 of 2 answered");
  await expect(answers(page)).toHaveText("Send answers");
});

test.describe("what can only be read", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  const plan =
    "Plans can’t be approved here yet. Press Stop, then write “go ahead” or what to change. It can then start right away.";

  test("a plan says how to go on, and Stop stays in reach", async ({
    page,
  }) => {
    await open(page, "box-agent-plan");
    await expect(card(page)).toContainText("Add a dark theme");
    await expect(card(page)).toContainText(plan);
    await expect(card(page).locator("input")).toHaveCount(0);
    await expect(answers(page)).toHaveCount(0);
    await expect(page.locator(".conv-header .meta")).toContainText(
      "Has a plan",
    );
    await expect(page.locator(".conv-header .meta")).toContainText("Plan mode");
    await expect(hint(page)).toHaveCount(0);
    await expect(page.getByTestId("composer-stop")).toBeVisible();
    await field(page).fill("Keep it small");
    // Folded for what's written, the card is named by the plan's first line.
    await expect(card(page).locator(".title")).toHaveText("Add a dark theme");
    await expect(hint(page)).toHaveText(/Waits until you press Stop/);
    await expect(page.getByTestId("wait-stop")).toBeVisible();
    await page.getByTestId("wait-stop").click();
    await expect(card(page)).toHaveCount(0);
  });

  test("a plan without its text says that it waits", async ({ page }) => {
    await open(page, "box-agent-plan-untold");
    await expect(card(page)).toContainText(
      "The agent has a plan and waits for your approval.",
    );
  });

  test("something else that waits says to stop and write", async ({ page }) => {
    await open(page, "box-agent-waiting");
    await expect(card(page)).toContainText(
      "Press Stop, then write what to do.",
    );
  });

  const how = "Can’t be answered here yet. Press Stop, then write your answer.";
  /** A question of a hub that takes no answers: it has no kind. */
  const old = (page: Page, more: object = {}) =>
    page.evaluate(
      (more) =>
        window.__mockHub!.boxScene("a-scenario", {
          questions: [
            {
              id: "q-old",
              since: 0,
              parts: [
                {
                  header: "Theme",
                  question: "<img src=x onerror=alert(1)> Which? ".repeat(30),
                  multiple: true,
                  options: [
                    { label: "A", description: "x".repeat(300) },
                    { label: "B" },
                  ],
                },
              ],
              ...more,
            },
          ],
        }),
      more,
    );

  test("long ones scroll, the line under them stays, and what's left out is counted", async ({
    page,
  }) => {
    await open(page, "box-agent-waiting");
    await old(page, { moreParts: 2 });
    await expect(card(page)).toContainText("<img src=x");
    await expect(card(page).locator("img, input")).toHaveCount(0);
    await expect(card(page)).toContainText("and 2 more");
    await expect(card(page)).toContainText("Couldn’t load the whole question.");
    await expect(
      card(page).getByRole("button", { name: "Try again" }),
    ).toBeAttached();
    await expect(card(page).getByText(how)).toBeAttached();
    await expect(field(page)).toBeInViewport();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(390);
  });

  test("where there's no Stop, it isn't asked for", async ({ page }) => {
    await open(page, "box-agent-waiting");
    await old(page);
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-scenario", {
        driver: { state: "live", run: "j-scenario", reason: "stalled" },
      }),
    );
    await expect(card(page)).toContainText("Can’t be answered here yet.");
    await expect(card(page)).not.toContainText("Press Stop");
    // The hold is still said.
    await expect(hint(page)).toContainText("noclip can't follow this agent");
  });

  test("it goes when the question does", async ({ page }) => {
    await open(page, "box-agent-waiting");
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-scenario", {
        questions: [],
        status: "working",
      }),
    );
    await expect(card(page)).toHaveCount(0);
  });
});

/** Two questions open, the first answered from the field, and refused. */
const two = (page: Page) =>
  page.goto("/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question");

test("a typed answer that's put back isn't the next question's", async ({
  page,
}) => {
  await two(page);
  await expect(card(page)).toContainText("Which generator?");
  await fail(page, "answered_elsewhere");
  await field(page).fill("Use Hugo");
  await send(page).click();
  await expect(receipt(page)).toHaveText("Already answered from Work laptop");
  await expect(field(page)).toHaveValue("Use Hugo");
  await expect(card(page)).toContainText("Which theme?");
  // It was written for the other question: here it's a message, which waits.
  await expect(hint(page)).toHaveText("Goes in once the question is answered");
  await send(page).click();
  await expect.poll(() => posted(page)).toHaveLength(2);
  expect((await posted(page))[1]).toEqual({ kind: "text", text: "Use Hugo" });
});

test("a typed answer refused while the user is away is in the field on return", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.clock.install();
  await two(page);
  await expect(card(page)).toBeVisible();
  // The hub says nothing of it until the user has left.
  await fail(page, "unacknowledged");
  await field(page).fill("Use Hugo");
  await send(page).click();
  await expect(field(page)).toHaveValue("");
  await page.getByTestId("back-agents").click();
  await expect(card(page)).toBeHidden();
  await page.evaluate(() =>
    window.__mockHub!.refuseAnswers("question_answered"),
  );
  await page.goBack();
  await expect(field(page)).toHaveValue("Use Hugo");
});

test("an answered question that's still listed takes nothing more", async ({
  page,
}) => {
  await two(page);
  await choose(page);
  await expect(receipt(page)).toHaveText("You chose One");
  await expect(card(page)).toContainText("Which theme?");
  // As if the list were late: the first is named again.
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    const a = hub.inspect().agents.find((a) => a.term === "a-scenario")!;
    hub.boxScene("a-scenario", {
      questions: [
        {
          id: "q-scenario-0",
          kind: "ask",
          since: 0,
          parts: [{ question: "Which generator?" }],
        },
        ...a.questions!,
      ],
    });
  });
  await expect(card(page)).toContainText("Which theme?");
  await field(page).fill("Dark");
  await send(page).click();
  await expect(receipt(page)).toHaveText("You typed an answer");
});

test("a question answered elsewhere comes back if the hub goes on listing it", async ({
  page,
}) => {
  await page.clock.install();
  await two(page);
  await expect(card(page)).toContainText("Which generator?");
  await page.clock.fastForward(700);
  await fail(page, "answered_elsewhere");
  await choose(page);
  await expect(receipt(page)).toHaveText("Already answered from Work laptop");
  await expect(card(page)).toContainText("Which theme?");
  // Nothing of the other answer was written after all, so the hub lists it still.
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    const a = hub.inspect().agents.find((a) => a.term === "a-scenario")!;
    hub.boxScene("a-scenario", {
      questions: [
        {
          id: "q-scenario-0",
          kind: "ask",
          since: 0,
          parts: [{ question: "Which generator?" }],
        },
        ...a.questions!,
      ],
    });
  });
  await expect(card(page)).toContainText("Which theme?");
  await field(page).fill("The dark one");
  await expect(page.getByText("Answers the question")).toBeVisible();
  await page.clock.fastForward(5_000);
  await expect(card(page)).toContainText("Which generator?");
  // What was typed for the other question doesn't answer this one.
  await expect(field(page)).toHaveValue("The dark one");
  await expect(page.getByText("Answers the question")).toHaveCount(0);
  await expect(receipt(page)).toHaveCount(0);
});
