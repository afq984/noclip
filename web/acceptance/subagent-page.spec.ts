import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";
import type {
  Agent,
  BackgroundTask,
  SubagentInfo,
  TranscriptEvent,
} from "../shared/protocol.ts";

/* A subagent's own conversation, opened from the conversation of the agent that started it. */
const scenario = "?mock=1&scenario=box-host-mixed";
const term = "a-6-working",
  name = term;
const session = `claude/${term}`;
const page1 = `/c/local/${session}/a1`;
const links: BackgroundTask = {
  id: "a1",
  kind: "agent",
  type: "Explore",
  description: "Check the links",
};
const tests: BackgroundTask = {
  id: "a2",
  kind: "agent",
  type: "general-purpose",
  description: "Run the tests",
};

const task = (text: string): TranscriptEvent => ({
  id: "1:0",
  kind: "user",
  source: "prompt",
  text,
});
const asked = task("Check every link in the docs.\n\nReport the broken ones.");
const says = (id: TranscriptEvent["id"], text: string) =>
  ({ id, kind: "text", text }) as TranscriptEvent;

/** Has the agent's record say that these run. */
const runs = (
  page: Page,
  tasks: BackgroundTask[],
  change: Partial<Agent> = {},
) =>
  page.evaluate(
    ({ term, tasks, change }) => {
      const { model } = document.querySelector("hub-transcript")!;
      const w = window as unknown as { from?: number };
      const startedAt = (w.from ??= model.now) - 134_000;
      window.__mockHub!.boxScene(term, {
        background: tasks.length
          ? {
              agents: tasks.length,
              tasks: tasks.map((task) => ({ startedAt, ...task })),
            }
          : undefined,
        ...change,
      } as Partial<Agent>);
    },
    { term, tasks, change },
  );
/** Writes a subagent's file; without events it has none. */
const file = (
  page: Page,
  id: string,
  events?: TranscriptEvent[],
  subagent?: SubagentInfo,
) =>
  page.evaluate(
    ({ key, events, subagent }) =>
      window.__mockHub!.setSubagent(key, events, subagent),
    { key: `${session}/${id}`, events, subagent },
  );
const grows = (page: Page, id: string, event: TranscriptEvent) =>
  page.evaluate(
    ({ key, event }) => window.__mockHub!.appendEvents("local", key, [event]),
    { key: `${session}/${id}`, event },
  );

const pane = (page: Page) => page.getByTestId("conversation");
const title = (page: Page) => pane(page).locator("header .name");
const meta = (page: Page) => pane(page).locator("header .meta");
const transcript = (page: Page) => page.getByTestId("transcript");
const line = (page: Page) => page.getByTestId("tasks");
const agentURL = new RegExp(`/a/box:host/${term}`);

/** The agent's conversation, with two subagents at work and what they wrote. */
async function start(page: Page) {
  await page.goto(`/a/box:host/${term}${scenario}`);
  await expect(page.locator(".working-row")).toBeVisible();
  await file(page, "a1", [asked, says("2:0", "Reading the docs first.")], {
    type: "Explore",
    desc: "Check the links",
  });
  await file(page, "a2", [task("Run the tests.")], {
    type: "general-purpose",
    desc: "Run the tests",
  });
  await runs(page, [links]);
}

for (const [size, viewport] of [
  ["a desk", { width: 1106, height: 723 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test.describe(`at ${size}`, () => {
    const phone = viewport.width === 390;
    test.use({ viewport, hasTouch: phone, isMobile: phone });

    test("its line opens what it was asked, what it does and its answer", async ({
      page,
    }) => {
      await start(page);
      await line(page)
        .getByRole("button", { name: /Check the links/ })
        .click();
      await expect(page).toHaveURL(new RegExp(page1));
      await expect(title(page)).toHaveText("Check the links");
      await expect(meta(page)).toHaveText(
        new RegExp(`^\\s*Working\\s*·\\s*2m( \\d+s)?\\s*· Subagent of ${name}`),
      );
      // The task is the agent's words, whole and not in the user's bubble.
      const task = page.getByTestId("agent-message");
      await expect(task.locator("summary")).toContainText(`Message← ${name}`);
      await expect(task).toContainText("Report the broken ones.");
      await expect(task).toHaveAttribute("open", "");
      await expect(page.locator(".msg-user")).toHaveCount(0);
      await expect(page.locator(".working-row")).toContainText("Working");
      await expect(page.getByTestId("composer-input")).toHaveCount(0);
      await expect(pane(page).locator(".ended")).toHaveText(
        new RegExp(
          `Read\\s+only\\. To change something, write to ${name}\\.\\s*$`,
        ),
      );
      await expect(pane(page)).not.toContainText("Continue");
      await grows(page, "a1", says("3:0", "Two links are broken."));
      await expect(transcript(page)).toContainText("Two links are broken.");
      await runs(page, []);
      await expect(meta(page)).toHaveText(
        new RegExp(`^\\s*Ended\\s*· Subagent of ${name}`),
      );
      await expect(page.locator(".working-row")).toHaveCount(0);
      await expect(transcript(page)).toContainText("Two links are broken.");
    });

    test("closing it leads back to the same place", async ({ page }) => {
      await start(page);
      await runs(page, [links, tests]);
      const composer = page.getByTestId("composer-input");
      await composer.fill("half a thou");
      await line(page).locator(".tasks-toggle").click();
      const row = line(page).getByRole("button", { name: /Run the tests/ });
      const back = [
        () =>
          phone
            ? page.getByTestId("back-agents").click()
            : pane(page).locator(".page-close").click(),
        () => page.keyboard.press("Escape"),
        () => page.goBack(),
      ];
      for (const leave of back) {
        const before = (await row.boundingBox())!;
        await row.click();
        await expect(title(page)).toHaveText("Run the tests");
        await leave();
        await expect(page).toHaveURL(agentURL);
        await expect(composer).toHaveValue("half a thou");
        await expect(row).toBeInViewport({ ratio: 1 });
        await expect
          .poll(async () => Math.abs((await row.boundingBox())!.y - before.y))
          .toBeLessThanOrEqual(2);
      }
    });

    test("an agent that waits for the user is said first", async ({ page }) => {
      await start(page);
      await line(page).getByRole("button").click();
      await runs(page, [links], {
        status: "blocked",
        questions: [
          {
            id: "q1",
            kind: "ask",
            since: 0,
            parts: [{ question: "Which one?", options: [] }],
          },
        ],
      });
      await expect(meta(page)).toHaveText(
        new RegExp(`Has a question\\s*· Subagent of ${name}`),
      );
      await expect(meta(page).locator(".mark--blocked")).toBeVisible();
      await expect(meta(page)).not.toContainText("Working");
    });
  });

for (const width of [390, 1106, 1700])
  test(`"Read only" stands under the conversation's text at ${width} px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 723 });
    await start(page);
    await line(page).getByRole("button").click();
    const said = transcript(page).getByText("Reading the docs first.");
    await expect(said).toBeVisible();
    const left = (words: Locator) =>
      words.evaluate((el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        return range.getBoundingClientRect().left;
      });
    const ended = pane(page).locator(".ended");
    await expect(ended).toContainText("Read only");
    expect(Math.abs((await left(ended)) - (await left(said)))).toBeLessThan(1);
  });

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });
  const marked = (page: Page) =>
    page.locator(`button[data-agent$="${term}"]`).first();

  test("its agent stays marked in the list, and × leads there after a reload", async ({
    page,
  }) => {
    await page.goto(`${page1}${scenario}`);
    await expect(meta(page)).toContainText(`Subagent of ${name}`);
    await expect(marked(page)).toHaveAttribute("aria-current", /./);
    await pane(page).locator(".page-close").click();
    await expect(page).toHaveURL(agentURL);
  });

  test("one with no file is said to be gone; one that runs has nothing yet", async ({
    page,
  }) => {
    await page.goto(`${page1}${scenario}`);
    await expect(transcript(page)).toContainText(
      "This subagent’s conversation isn’t there anymore.",
    );
    // Nothing tells whether it ran and ended.
    await expect(meta(page)).not.toContainText("Ended");
    await runs(page, [links]);
    await expect(transcript(page)).toContainText("Nothing written yet.");
    await expect(title(page)).toHaveText("Check the links");
  });

  test("a file still empty has nothing yet, then what is written", async ({
    page,
  }) => {
    await start(page);
    await file(page, "a1", [], { desc: "Check the links" });
    await line(page).getByRole("button").click();
    await expect(transcript(page)).toContainText("Nothing written yet.");
    // Ended, it still has a file.
    await runs(page, []);
    await expect(meta(page)).toContainText("Ended");
    await expect(transcript(page)).toContainText("Nothing written yet.");
    await grows(page, "a1", says("1:0", "On it."));
    await expect(transcript(page)).toContainText("On it.");
    await expect(transcript(page)).not.toContainText("Nothing written yet.");
  });

  test("one opened before anything is written says Ended, too, when it has", async ({
    page,
  }) => {
    await page.goto(`/a/box:host/${term}${scenario}`);
    await expect(page.locator(".working-row")).toBeVisible();
    await runs(page, [links]);
    await line(page).getByRole("button").click();
    await expect(transcript(page)).toContainText("Nothing written yet.");
    await file(page, "a1", [], { desc: "Check the links" });
    await grows(page, "a1", asked);
    await expect(transcript(page)).toContainText("Report the broken ones.");
    await runs(page, []);
    await expect(meta(page)).toContainText("Ended");
    await expect(title(page)).toHaveText("Check the links");
  });

  test("a step that started one opens it, while it runs and after; from it, one step back at a time", async ({
    page,
  }) => {
    await start(page);
    const step = (id: number, title: string) =>
      ({
        id: `${id}:0`,
        kind: "call",
        callId: `c${id}`,
        tool: "task",
        title,
        agent: { desc: title, prompt: { text: "Do it." } },
      }) as TranscriptEvent;
    await page.evaluate(
      ({ session, event }) =>
        window.__mockHub!.appendEvents("box:host", session, [event]),
      { session, event: step(900001, "Look around") },
    );
    const opens = page.getByTestId("open-subagent");
    const row = transcript(page).getByText("Look around").first();
    await row.click();
    await expect(transcript(page)).toContainText("Do it.");
    // In its row, and not again below it.
    await expect(transcript(page).getByText("Look around")).toHaveCount(1);
    // Until the hub tells which one it is, there's nothing to open.
    await expect(opens).toHaveCount(0);
    await runs(page, [{ ...links, call: "c900001" }]);
    await expect(opens).toHaveText("Show conversation");
    await runs(page, []);
    await expect(opens).toHaveCount(0);
    await page.evaluate(
      ({ session, event }) =>
        window.__mockHub!.appendEvents("box:host", session, [event]),
      {
        session,
        event: {
          id: "900002:0",
          kind: "result",
          callId: "c900001",
          status: "ok",
          lines: 1,
          text: "All fine.",
          agentId: "a1",
        } as TranscriptEvent,
      },
    );
    await opens.click();
    await expect(page).toHaveURL(new RegExp(page1));
    // One it started itself.
    await file(page, "a7", [task("Deeper.")], {
      desc: "Look deeper",
      nested: true,
    });
    await grows(page, "a1", step(3, "Look deeper"));
    await grows(page, "a1", {
      id: "4:0",
      kind: "result",
      callId: "c3",
      status: "ok",
      lines: 1,
      text: "Fine there.",
      agentId: "a7",
    } as TranscriptEvent);
    await transcript(page).getByText("Look deeper").first().click();
    await opens.click();
    await expect(title(page)).toHaveText("Look deeper");
    // Whether one of a subagent's runs isn't known.
    await expect(meta(page)).toHaveText(
      new RegExp(`^\\s*Subagent of ${name}\\s*$`),
    );
    await page.keyboard.press("Escape");
    await expect(title(page)).toHaveText("Check the links");
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(agentURL);
  });
});

test("the phone back arrow counts the other agents that need you without moving the title", async ({
  page,
}) => {
  await page.goto(`/a/box:host/${term}${scenario}`);
  const back = page.getByTestId("back-agents");
  await expect(page.locator(".working-row")).toBeVisible();
  await expect(back).toBeVisible();
  const change = async (count: number) =>
    page.evaluate(
      ({ count, term }) => {
        const m = document.querySelector("hub-transcript")!.model;
        const own = m.agents.find((a) => a.term === term)!;
        m.agents = [
          {
            ...own,
            name: "Review the changes to the checkout page and the tests",
            status: "blocked",
          },
          ...Array.from({ length: count }, (_, i): Agent => ({
            ...own,
            term: "other-" + i,
            box: { box: "host", agent: "other-" + i },
            status: "blocked",
            conv: { key: "claude/other-" + i, liveness: "live" },
          })),
        ];
      },
      { count, term },
    );
  const title = page.locator(".conv-title .name");
  await change(0);
  await expect(back).toHaveAccessibleName("Back to Agents");
  const left = async () => (await title.boundingBox())!.x;
  const x = await left();
  await change(1);
  await expect(back).toHaveAccessibleName(
    "Back to Agents, 1 other agent needs you",
  );
  await expect(back).toHaveText("1");
  expect(await left()).toBe(x);
  await change(12);
  await expect(back).toHaveText("12");
  expect(await left()).toBe(x);
  await change(0);
  await expect(back).toHaveText("");
  expect(await left()).toBe(x);
  await page.goto(page1 + scenario);
  await expect(meta(page)).toContainText(`Subagent of ${name}`);
  await expect(back).toBeVisible();
  await change(0);
  await expect(back).toHaveAccessibleName("Close subagent, 1 agent needs you");
  await expect(back).toHaveText("1");
});
