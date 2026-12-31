import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { BoxFailure } from "../shared/mock-box-hub.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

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
/** Types an answer of one's own on the card, for its `part`th question. */
const type = (page: Page, words: string, part = 0) =>
  card(page).getByTestId("ask-text").nth(part).fill(words);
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

test("a question that ended the turn is answered by the next message", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await field(page).fill("Before it asked");
  await send(page).click();
  const early = page.getByTestId("pending-message");
  await expect(early).toContainText("Waiting · goes in at a safe point");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { status: "blocked", turn: "" }),
  );
  await expect(page.locator(".conv-header .meta")).toContainText(
    "Has a question",
  );
  await expect(card(page)).toHaveCount(0);
  await expect(early).toContainText(
    "Waiting · goes in once the question is answered",
  );
  await expect(hint(page)).toHaveCount(0);
  await field(page).fill("Blue");
  await expect(hint(page)).toHaveText("Answers the question");
  await expect(send(page)).toHaveAccessibleName("Send");
});

for (const [several, parts] of [
  [false, [{ question: "Which color?", options: ["Blue", "Green"] }]],
  [
    true,
    [
      { question: "Which color?", options: ["Blue", "Green"] },
      { question: "Which sizes?\nTell me why.", options: ["S", "L"] },
    ],
  ],
] as const)
  test(`${several ? "questions" : "a question"} that ended the turn can be read before the answer`, async ({
    page,
  }) => {
    await page.goto(
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
    );
    await expect(field(page)).toHaveAttribute(
      "placeholder",
      "Message the agent…",
    );
    const row = page.getByTestId("question-row");
    const append = (event: object) =>
      page.evaluate((event) => {
        const hub = window.__mockHub!;
        const a = hub.inspect().agents.find((a) => a.term === "a-scenario")!;
        hub.appendEvents("box:b-scenario", a.conv!.key, [
          event as TranscriptEvent,
        ]);
      }, event);
    const scene = (agent: object) =>
      page.evaluate(
        (agent) => window.__mockHub!.boxScene("a-scenario", agent),
        agent,
      );
    await append({
      id: "900000001:0",
      uid: "asked-call",
      kind: "call",
      callId: "asked",
      name: "ask_question",
      tool: "question",
      title: "Which color?",
      questions: parts.map((q) => ({
        question: q.question,
        options: q.options.map((label) => ({ label })),
      })),
    });
    await scene({ status: "blocked", turn: "" });
    const says = `Your next message answers ${several ? "these" : "this"}.`;
    for (const again of [false, true]) {
      if (again) {
        // A page that comes later has it too.
        await page.getByRole("button", { name: "Back" }).first().click();
        await page.locator('[data-agent$="/a-scenario"]').first().click();
      }
      for (const q of parts) {
        await expect(row).toContainText(q.question);
        expect(await row.innerText()).toContain(q.question); // with its line ends
        await expect(row.getByRole("listitem")).toContainText(
          parts.flatMap((q) => q.options),
        );
      }
      await expect(row).toContainText(says);
      await expect(row.getByText(says)).toBeInViewport();
      // The choices are to be read: the answer is written.
      await expect(row.getByRole("button")).toHaveCount(0);
      await expect(card(page)).toHaveCount(0);
      await expect(field(page)).toHaveAttribute(
        "placeholder",
        "Answer the question…",
      );
    }
    await field(page).fill("Blue");
    // Answered from another device: nothing says any more that these words are the answer.
    await scene({ status: "working", turn: "t-next" });
    await expect(row).toContainText("Which color?");
    await expect(row).not.toContainText("Your next message");
    await expect(hint(page)).not.toContainText("Answers the question");
    await expect(field(page)).toHaveValue("Blue");
    await append({
      id: "900000002:0",
      uid: "asked-result",
      kind: "result",
      callId: "asked",
      status: "ok",
      lines: 1,
      text: "Green",
      answers: [{ question: several ? "" : "Which color?", answer: "Green" }],
    });
    await expect(row.locator(".question-answer")).toHaveText("Green");
    await expect(row.getByRole("button")).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

test("a question that the agent was stopped at takes no answer", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await expect(field(page)).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { status: "blocked", turn: "" }),
  );
  await field(page).fill("Blue");
  await expect(hint(page)).toHaveText("Answers the question");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      status: "unknown",
      driver: { run: "j-scenario", state: "stopped", resume: true },
    }),
  );
  await expect(hint(page)).toHaveText("Send resumes the agent");
  await expect(field(page)).toHaveValue("Blue");
  await expect(field(page)).toHaveAttribute(
    "placeholder",
    "Message the agent…",
  );
});

test("the line above the field goes once the question's row shows the answer", async ({
  page,
}) => {
  await open(page);
  const agent = await page.evaluate(() => {
    const a = window
      .__mockHub!.inspect()
      .agents.find((a) => a.term === "a-scenario")!;
    return { key: a.conv!.key, words: a.questions![0]!.parts[0]!.question };
  });
  const append = (events: object[]) =>
    page.evaluate(
      ([key, events]) =>
        window.__mockHub!.appendEvents(
          "box:b-scenario",
          key as string,
          events as TranscriptEvent[],
        ),
      [agent.key, events] as const,
    );
  await append([
    {
      id: "900000001:0",
      uid: "asked-call",
      kind: "call",
      callId: "asked",
      name: "AskUserQuestion",
      tool: "question",
      title: agent.words,
      questions: [{ question: agent.words, options: [{ label: "One" }] }],
    },
  ]);
  await choose(page);
  await expect(receipt(page)).toHaveText("You chose One");
  await append([
    {
      id: "900000002:0",
      uid: "asked-result",
      kind: "result",
      callId: "asked",
      status: "ok",
      lines: 1,
      text: "",
      answers: [{ question: agent.words, answer: "One" }],
    },
  ]);
  await expect(page.locator(".question-answer")).toHaveText("One");
  await expect(receipt(page)).toHaveCount(0);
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

test("a typed answer on the card goes into the empty field once the agent has ended", async ({
  page,
}) => {
  await open(page);
  await type(page, "Hugo");
  await expect(field(page)).toHaveValue("");
  await page.evaluate(() => {
    const a = window
      .__mockHub!.inspect()
      .agents.find((a) => a.term === "a-scenario")!;
    window.__mockHub!.patchAgent(a.m, a.term, {
      driver: { state: "stopped", run: a.driver!.run, resume: true },
      questions: [],
    });
  });
  await expect(field(page)).toHaveValue(/Which generator\? Hugo$/);
  await expect(hint(page)).toHaveText("Send resumes the agent");
});

/** The agent's open questions change, as the harness asks or takes back. */
const asks = (page: Page, ...questions: string[]) =>
  page.evaluate((questions) => {
    window.__mockHub!.boxScene("a-scenario", {
      status: questions.length ? "blocked" : "working",
      questions: questions.map((question) => ({
        id: question,
        kind: "ask",
        since: 0,
        parts: [{ question, options: [{ label: "A" }] }],
      })),
    });
  }, questions);

test("words typed for a question that goes are put below what's in the field", async ({
  page,
}) => {
  await open(page);
  await type(page, "Hugo");
  await field(page).fill("And another thing");
  await asks(page);
  await expect(card(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue(
    "And another thing\n\nWhich generator? Hugo",
  );
  expect(await posted(page)).toEqual([]);
});

test("words for another agent's question go into its own field, not the open one's", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-6-working", {
      status: "blocked",
      turn: "t-ask",
      questions: [
        {
          id: "q-ask",
          kind: "ask",
          since: 0,
          parts: [
            { question: "Which generator?", options: [{ label: "Astro" }] },
          ],
        },
      ],
    }),
  );
  await type(page, "Hugo");
  const switchTo = async (term: string) => {
    await page.getByTestId("back-agents").click();
    await page
      .getByTestId("box-group")
      .locator(`[data-agent="box:host/${term}"]`)
      .click();
    await expect(page.getByTestId("conversation")).toHaveAttribute(
      "data-agent",
      "box:host/" + term,
    );
  };
  await switchTo("a-2-idle");
  await field(page).fill("For this one");
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-6-working", {
      status: "working",
      questions: [],
    }),
  );
  await expect(field(page)).toHaveValue("For this one");
  await switchTo("a-6-working");
  await expect(field(page)).toHaveValue("Which generator? Hugo");
});

test("a question that follows at once isn't answered by the last one's words", async ({
  page,
}) => {
  await open(page);
  await type(page, "Hugo");
  await asks(page, "Which colour?");
  await expect(card(page)).toContainText("Which colour?");
  await expect(field(page)).toHaveValue("Which generator? Hugo");
  await expect(
    card(page).getByRole("radio", { name: "A", exact: true }),
  ).not.toBeChecked();
  // In the field before this question came: a message, which waits.
  await expect(hint(page)).toHaveText("Goes in once the question is answered");
  await send(page).click();
  await expect
    .poll(() => posted(page))
    .toEqual([{ kind: "text", text: "Which generator? Hugo" }]);
});

test("words of a question behind the card don't answer the one on it", async ({
  page,
}) => {
  await open(page);
  await asks(page, "Which colour?");
  await type(page, "Teal");
  // An older one takes the card, and then the one typed for goes.
  await asks(page, "Which font?", "Which colour?");
  await expect(card(page)).toContainText("Which font?");
  await asks(page, "Which font?");
  await expect(field(page)).toHaveValue("Which colour? Teal");
  await expect(hint(page)).toHaveText("Goes in once the question is answered");
});

test("a pick alone, sent or not, puts nothing in the field", async ({
  page,
}) => {
  await open(page);
  await fail(page, "answered_elsewhere");
  await choose(page);
  await expect(receipt(page)).toHaveText("Already answered from Work laptop");
  await expect(field(page)).toHaveValue("");
  await asks(page, "Which colour?");
  await pick(page, "A");
  await asks(page);
  await expect(card(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("");
});

test("a question typed for goes with its picks, one only picked is left out", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", {
      questions: [
        {
          id: "q-two",
          kind: "ask",
          since: 0,
          parts: [
            { question: "Which generator?", options: [{ label: "Hugo" }] },
            {
              question: "Which colours?",
              multiple: true,
              options: [{ label: "Blue" }],
            },
          ],
        },
      ],
    }),
  );
  await expect(card(page)).toContainText("Which colours?");
  await pick(page, "Hugo");
  await pick(page, "Blue");
  await type(page, "and teal for the border", 1);
  await asks(page);
  await expect(field(page)).toHaveValue(
    "Which colours? Blue, and teal for the border",
  );
});

test("typed words of an answer that isn't used are put back once", async ({
  page,
}) => {
  await open(page);
  await fail(page, "answered_elsewhere");
  await type(page, "Hugo");
  await expect(answers(page)).toBeEnabled();
  await page.waitForTimeout(650);
  await answers(page).click();
  await expect(receipt(page)).toHaveText("Already answered from Work laptop");
  await expect(card(page)).toContainText("Which theme?");
  await expect(field(page)).toHaveValue("Which generator? Hugo");
  // Whatever the hub says next of the agent: the card wrote nothing behind it.
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { status: "blocked" }),
  );
  await expect(page.locator(".conv-header .meta")).toContainText(
    "Has a question",
  );
  await expect(field(page)).toHaveValue("Which generator? Hugo");
});

test("another tab doesn't put the words in again", async ({
  page,
  context,
}) => {
  await open(page);
  await type(page, "Hugo");
  const other = await context.newPage();
  await open(other);
  await expect(card(other).getByTestId("ask-text")).toHaveValue("Hugo");
  // The other hears of it only once the first has put the words in.
  await other.evaluate(() => window.__mockHub!.online(false));
  await asks(page);
  await expect(field(page)).toHaveValue("Which generator? Hugo");
  await expect(field(other)).toHaveValue("Which generator? Hugo");
  // Its card is drawn again, on reconnecting, before it hears that the question has gone.
  await other.evaluate(() => window.__mockHub!.online(true));
  await expect(card(other).getByTestId("ask-text")).toBeEnabled();
  await asks(other);
  await expect(card(other)).toHaveCount(0);
  await expect(field(other)).toHaveValue("Which generator? Hugo");
  await expect(field(page)).toHaveValue("Which generator? Hugo");
});

test("a typed answer that isn't used goes below newer words", async ({
  page,
}) => {
  await open(page);
  await fail(page, "unacknowledged");
  await field(page).fill("Use Hugo");
  await send(page).click();
  await expect(field(page)).toHaveValue("");
  await field(page).fill("And later");
  await page.evaluate(() =>
    window.__mockHub!.refuseAnswers("question_answered"),
  );
  await expect(field(page)).toHaveValue("And later\n\nUse Hugo");
});

test("words an answer used aren't put back", async ({ page }) => {
  await open(page);
  await type(page, "Hugo");
  await expect(answers(page)).toBeEnabled();
  await page.waitForTimeout(650);
  await answers(page).click();
  await expect(receipt(page)).toHaveText("You typed an answer");
  await expect(card(page)).toContainText("Which theme?");
  await expect(field(page)).toHaveValue("");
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
  test("a plan folded for what's written is named by its first line", async ({
    page,
  }) => {
    await open(page, "box-agent-plan");
    await expect(card(page)).toContainText("Add a dark theme");
    await expect(card(page).locator("input")).toHaveCount(0);
    await expect(answers(page)).toHaveCount(0);
    await expect(page.locator(".conv-header .meta")).toContainText(
      "Has a plan",
    );
    await expect(page.locator(".conv-header .meta")).toContainText("Plan mode");
    await expect(hint(page)).toHaveCount(0);
    await expect(page.getByTestId("composer-stop")).toBeVisible();
    await page.getByTestId("ask-toggle").click();
    await expect(card(page).locator(".title")).toHaveText("Add a dark theme");
  });

  test("a plan without its text says so, and can be approved", async ({
    page,
  }) => {
    await open(page, "box-agent-plan-untold");
    await expect(card(page)).toContainText(
      "The agent has a plan, but its text didn’t come. Ask to see it, or approve it as it is.",
    );
    await expect(page.getByTestId("ask-approve")).toBeEnabled();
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
    // Its since is 0, not known: the head times nothing.
    await expect(card(page).locator(".ask-head")).not.toContainText("waiting");
    await expect(card(page).locator("hub-age")).toHaveCount(0);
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
    // One that isn't ready yet takes no Interrupt.
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-scenario", {
        driver: { state: "initializing", run: "j-scenario" },
      }),
    );
    await expect(card(page)).toContainText("Can’t be answered here yet.");
    await expect(card(page)).not.toContainText("Press Stop");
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

// Approving a plan.

const plan = (page: Page, scenario = "box-agent-plan") =>
  page.goto(`/a/box:b-scenario/a-scenario?mock=1&scenario=${scenario}`);
const approve = (page: Page) => page.getByTestId("ask-approve");

test("Approve plan lets the agent go on, and ends plan mode", async ({
  page,
}) => {
  await plan(page);
  await expect(card(page).locator(".ask-plan .md-heading")).toHaveText(
    "Add a dark theme",
  );
  await expect(card(page).locator(".ask-plan li")).toHaveCount(3);
  // No note: the button and the field say it.
  await expect(card(page)).not.toContainText(/Press Stop|approved here/);
  await expect(page.locator(".conv-header .meta")).toContainText("Plan mode");
  await expect(page.getByTestId("composer-stop")).toBeVisible();
  await approve(page).click();
  await expect(receipt(page)).toHaveText("You approved the plan");
  await expect(card(page)).toHaveCount(0);
  expect(await posted(page)).toEqual([{ kind: "ask", approve: true }]);
  await expect(page.locator(".conv-header .meta")).not.toContainText(
    "Plan mode",
  );
});

test("Approve plan takes no tap at first", async ({ page }) => {
  await page.clock.install();
  await plan(page, "box-agent-working");
  await expect(field(page)).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.boxScene("a-scenario", {
      status: "blocked",
      questions: [
        {
          id: "q-new",
          kind: "plan",
          since: 0,
          parts: [{ question: "# A plan" }],
        },
      ],
    });
  });
  await expect(approve(page)).toBeDisabled();
  await page.clock.fastForward(700);
  await expect(approve(page)).toBeEnabled();
});

test("text written for a plan says what to change, and never approves", async ({
  page,
}) => {
  await plan(page);
  await expect(card(page)).toBeVisible();
  await field(page).fill("Keep the light theme as the default");
  await expect(hint(page)).toHaveText("Asks for changes to the plan");
  await send(page).click();
  await expect(receipt(page)).toHaveText("You asked for changes");
  expect(await posted(page)).toEqual([
    { kind: "ask", text: "Keep the light theme as the default" },
  ]);
  // It stays in plan mode: only Approve ends it.
  await expect(page.locator(".conv-header .meta")).toContainText("Plan mode");
});

test("text that was there before the plan waits as a message", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await field(page).fill("And add a changelog");
  await page.evaluate(() => {
    window.__mockHub!.boxScene("a-scenario", {
      status: "blocked",
      questions: [
        {
          id: "q-late",
          kind: "plan",
          since: 0,
          parts: [{ question: "# A plan" }],
        },
      ],
    });
  });
  await expect(card(page)).toBeVisible();
  await expect(hint(page)).toHaveText("Goes in once the plan is answered");
});

test("a plan that can't be approved offline says so", async ({ page }) => {
  await plan(page);
  await expect(approve(page)).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(approve(page)).toBeDisabled();
  await expect(card(page)).toContainText(
    "Offline. You can send this when you reconnect.",
  );
});

test("Stop leaves a plan unapproved, in plan mode", async ({ page }) => {
  await page.clock.install();
  await plan(page);
  await expect(card(page)).toBeVisible();
  // Stop takes no tap that was meant for what stood there before.
  await page.clock.fastForward(700);
  await page.getByTestId("composer-stop").click();
  await expect(card(page)).toHaveCount(0);
  await expect(page.locator(".conv-header .meta")).toContainText("Plan mode");
});

// The plan in the conversation.

const sum = "s1";
const call = (callId: string, text = "# Add a dark theme\n\n- Read them.") => ({
  id: `${callId}000:0`,
  kind: "call" as const,
  callId,
  name: "ExitPlanMode",
  tool: "proposal" as const,
  title: text.split("\n")[0]!.replace(/^#+\s*/, ""),
  proposal: { sum, text },
});
const result = (callId: string, more: object) => ({
  id: `${callId}001:0`,
  kind: "result" as const,
  callId,
  status: "ok" as const,
  lines: 0,
  text: "",
  ...more,
});
const append = (page: Page, events: object[]) =>
  page.evaluate((events) => {
    window.__mockHub!.appendEvents(
      "box:b-scenario",
      "claude/a-scenario",
      events as never,
    );
  }, events);
const rows = (page: Page) => page.getByTestId("plan-row");

test("a plan's rows say how each ended, never in red", async ({ page }) => {
  await plan(page, "box-agent-working");
  await expect(field(page)).toBeVisible();
  await append(page, [
    call("1"),
    result("1", { status: "denied", said: { text: "Keep light as default" } }),
    call("2"),
    result("2", { status: "denied", text: "[Request interrupted]" }),
    call("3"),
    result("3", { approved: { sum, text: "# Add a dark theme" } }),
  ]);
  await expect(rows(page)).toHaveCount(3);
  await expect(rows(page).locator(".chip")).toHaveText([
    "changes asked",
    "not approved",
    "approved",
  ]);
  await expect(page.locator(".chip--danger")).toHaveCount(0);
  await expect(page.getByText("ExitPlanMode")).toHaveCount(0);
  // The user's words stand below as their own message.
  await expect(rows(page).first().locator(".msg-user")).toHaveText(
    "Keep light as default",
  );
  await rows(page).nth(1).getByTestId("tool-toggle").click();
  await expect(rows(page).nth(1).locator(".prose .md-heading")).toHaveText(
    "Add a dark theme",
  );
  await expect(page.getByText("[Request interrupted]")).toHaveCount(0);
});

test("there's no row while the card has the plan", async ({ page }) => {
  await plan(page);
  await expect(card(page)).toBeVisible();
  await append(page, [call("1")]);
  await expect(rows(page)).toHaveCount(0);
  await approve(page).click();
  await append(page, [
    result("1", { approved: { sum, text: "# Add a dark theme" } }),
  ]);
  await expect(rows(page).locator(".chip")).toHaveText("approved");
  await expect(page.locator(".plan-changed")).toHaveCount(0);
});

test("a plan that changed before it was approved says so", async ({ page }) => {
  await plan(page, "box-agent-working");
  await expect(field(page)).toBeVisible();
  await append(page, [
    call("1"),
    result("1", { approved: { sum: "s2", text: "# Another plan" } }),
  ]);
  await expect(page.locator(".plan-changed")).toHaveText(
    "The plan changed after you saw it. This is the version the agent got.",
  );
  await rows(page).getByTestId("tool-toggle").click();
  await expect(rows(page).locator(".prose .md-heading")).toHaveText(
    "Another plan",
  );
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

// A plan is never approved before all that can come of it has.

test("a cut plan is filled in before it can be approved", async ({ page }) => {
  await plan(page, "box-agent-plan-long");
  await expect(card(page).locator(".ask-plan li")).toHaveCount(41);
  await expect(approve(page)).toBeEnabled();
  await expect(card(page)).not.toContainText(/Shortened|too long/);
});

test("a cut plan that's still on its way can't be approved", async ({
  page,
}) => {
  await plan(page, "box-agent-working");
  await expect(field(page)).toBeVisible();
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    hub.holdBoxRequests(true);
    hub.boxScene("a-scenario", {
      status: "blocked",
      questions: [
        {
          id: "q-cut",
          kind: "plan",
          since: 0,
          clipped: true,
          moreParts: 1,
          parts: [{ question: "# A plan\n\nThe start of it…" }],
        },
      ],
    });
  });
  await expect(card(page)).toContainText("The start of it");
  await expect(approve(page)).toBeDisabled();
});

test("a plan that can't be had whole says so, and stays unapproved", async ({
  page,
}) => {
  await plan(page, "box-agent-working");
  await expect(field(page)).toBeVisible();
  // The mock has no whole of one with parts left out.
  await page.evaluate(() => {
    window.__mockHub!.boxScene("a-scenario", {
      status: "blocked",
      questions: [
        {
          id: "q-cut",
          kind: "plan",
          since: 0,
          clipped: true,
          moreParts: 1,
          parts: [{ question: "# A plan\n\nThe start of it…" }],
        },
      ],
    });
  });
  await expect(card(page)).toContainText("Couldn’t load the whole plan.");
  await expect(
    card(page).getByRole("button", { name: "Try again" }),
  ).toBeVisible();
  await expect(approve(page)).toBeDisabled();
});

test("a plan too long even to fetch says so, and can be approved", async ({
  page,
}) => {
  await plan(page, "box-agent-plan-endless");
  await expect(card(page)).toContainText("The rest is too long to show.");
  await expect(approve(page)).toBeEnabled();
});

test("the empty field asks for changes while a plan is open", async ({
  page,
}) => {
  await plan(page);
  await expect(field(page)).toHaveAttribute("placeholder", "Ask for changes…");
  await approve(page).click();
  await expect(field(page)).toHaveAttribute("placeholder", /^Message /);
});

// Text answers only what was on the card while it was typed.

const listed = (page: Page, kind: "ask" | "plan", ids: string[]) =>
  page.evaluate(
    ([kind, ids]) => {
      window.__mockHub!.boxScene("a-scenario", {
        status: "blocked",
        questions: ids.map((id) => ({
          id,
          kind,
          since: 0,
          parts: [{ question: `Question ${id}` }],
        })),
      });
    },
    [kind, ids] as const,
  );

for (const [kind, answers, waits] of [
  [
    "ask",
    "Answers the question, instead of the options",
    "Goes in once the question is answered",
  ],
  ["plan", "Asks for changes to the plan", "Goes in once the plan is answered"],
] as const)
  test(`text typed for a question that goes doesn't answer the next: ${kind}`, async ({
    page,
  }) => {
    await plan(page, "box-agent-working");
    await expect(field(page)).toBeVisible();
    // The second is seen first, with nothing in the field.
    await listed(page, kind, ["q1"]);
    await expect(card(page)).toContainText("Question q1");
    await listed(page, kind, ["q0", "q1"]);
    await expect(card(page)).toContainText("Question q0");
    await field(page).fill("Use Hugo");
    await expect(hint(page)).toHaveText(answers);
    // The same question listed again changes nothing.
    await listed(page, kind, ["q0", "q1"]);
    await expect(hint(page)).toHaveText(answers);
    await listed(page, kind, ["q1"]);
    await expect(card(page)).toContainText("Question q1");
    await expect(hint(page)).toHaveText(waits);
    await expect(field(page)).toHaveValue("Use Hugo");
  });

test("an old plan that was never answered keeps its row while a later turn works", async ({
  page,
}) => {
  await plan(page, "box-agent-working");
  await expect(field(page)).toBeVisible();
  await append(page, [call("1")]);
  // Its own turn: the card may come any moment.
  await expect(rows(page)).toHaveCount(0);
  await append(page, [
    { id: "2000:0", kind: "user", source: "prompt", text: "Something else" },
  ]);
  await expect(rows(page)).toHaveCount(1);
});

for (const [box, agent, scenario, width] of [
  ["b-scenario", "a-scenario", "box-agent-working", 390],
  ["host", "a-6-working", "box-host-mixed", 1280],
] as const)
  test(`${box} shows the selected option's preview and sends indexed choices`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.goto(`/a/box:${box}/${agent}?mock=1&scenario=${scenario}`);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(
      (term) =>
        window.__mockHub!.boxScene(term, {
          status: "blocked",
          turn: "t-preview",
          questions: [
            {
              id: "q-preview",
              kind: "ask",
              clipped: true,
              since: 0,
              parts: [
                {
                  question: "Which generator?",
                  options: [{ label: "Astro" }, { label: "Hugo" }],
                },
                {
                  question: "Which features?",
                  multiple: true,
                  options: [{ label: "Search" }, { label: "Dark mode" }],
                },
              ],
            },
          ],
        }),
      agent,
    );
    const preview = card(page).getByTestId("ask-preview");
    await expect(preview).toContainText("astro.config.mjs");
    await expect(preview).toBeVisible();
    await pick(page, "Hugo");
    await expect(preview).toContainText("hugo.toml");
    await expect(card(page)).toContainText("1 of 2 answered");
    await pick(page, "Search");
    await pick(page, "Dark mode");
    await card(page).getByTestId("ask-text").last().fill("Feeds");
    await page.waitForTimeout(650);
    await answers(page).click();
    await expect
      .poll(() => posted(page))
      .toEqual([
        {
          kind: "ask",
          answers: [
            { q: 0, picks: [1] },
            { q: 1, picks: [0, 1], text: "Feeds" },
          ],
        },
      ]);
  });
