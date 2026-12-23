import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { Agent } from "../shared/protocol.ts";

// Another program has a host agent's session, or had it: the strip, what waits, and the way out.

const term = "a-2-idle";
const scene = (page: Page, change: Partial<Agent>) =>
  page.evaluate(([term, c]) => window.__mockHub!.boxScene(term, c), [
    term,
    change,
  ] as const);
async function open(page: Page, change: Partial<Agent> = {}) {
  await page.goto(`/a/box:host/${term}?mock=1&scenario=box-host-mixed`);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await scene(page, change);
}
const strip = (page: Page) => page.getByTestId("elsewhere");
const field = (page: Page) => page.getByTestId("composer-input");
const hint = (page: Page) => page.locator("#composer-hint");
const send = (page: Page) => page.getByTestId("composer-send");
const waiting = (page: Page) => page.getByTestId("pending-message");
const stopAndResume = (page: Page) =>
  strip(page).getByRole("button", { name: "Stop and resume" });
const agent = (page: Page) =>
  page.evaluate(
    (term) =>
      window.__mockHub!.inspect().agents.find((a) => a.term === term)!.driver!,
    term,
  );
const say = async (page: Page, text: string) => {
  await field(page).fill(text);
  await send(page).click();
  await expect(field(page)).toHaveValue("");
};
/** The runs the messages with this text were aimed at, in order. */
const aimed = (page: Page, text: string) =>
  page.evaluate(
    (text) =>
      window
        .__mockHub!.inspect()
        .sends.map(
          (s) =>
            s.request as { aim: { run?: string }; payload: { text?: string } },
        )
        .filter((r) => r.payload.text === text)
        .map((r) => r.aim.run),
    text,
  );
const terminal = { state: "open", terminal: true } as const;
const written = { state: "written", terminal: true } as const;

test("a session open in a terminal too: the strip, and what waits", async ({
  page,
}) => {
  await open(page, {
    elsewhere: { ...terminal, since: Date.now() - 60_000, pid: 4711 },
  });
  await expect(strip(page)).toHaveText(
    /^\s*Also\s+open in a terminal since \d\d:\d\d · process 4711\.\s+Messages wait until it’s closed there\.\s*$/,
  );
  await expect(stopAndResume(page)).toHaveCount(0);
  await field(page).fill("and add a test");
  await expect(hint(page)).toHaveText("Goes in once the terminal is closed");
  await say(page, "and add a test");
  await expect(waiting(page)).toContainText(
    "◷ Waits until the terminal is closed",
  );
  // The program is gone and nothing was written: the strip goes.
  await scene(page, { elsewhere: undefined as never });
  await expect(strip(page)).toHaveCount(0);
});

test("another program than a terminal, with neither time nor process", async ({
  page,
}) => {
  await open(page, { elsewhere: { state: "open" } });
  await expect(strip(page)).toHaveText(
    /^\s*Also\s+in use by another Claude Code\.\s+Messages wait until it ends\.\s*$/,
  );
  await field(page).fill("later");
  await expect(hint(page)).toHaveText("Goes in once the other one ends");
});

test("after it went on there, nothing is sent until Stop and resume", async ({
  page,
}) => {
  await open(page, { elsewhere: written });
  await expect(strip(page)).toContainText(
    "This conversation went on in a terminal. The agent has to catch up first.",
  );
  await field(page).fill("what did you change?");
  await expect(hint(page)).toHaveText("Stop and resume first");
  await expect(send(page)).toBeDisabled();
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("what did you change?");
  await expect(waiting(page)).toHaveCount(0);
  const before = (await agent(page)).run;
  await stopAndResume(page).click();
  await expect(strip(page)).toHaveCount(0);
  await expect.poll(async () => (await agent(page)).run).not.toBe(before);
  await expect(send(page)).toBeEnabled();
  await expect(field(page)).toHaveValue("what did you change?");
});

test("a working agent is asked about first", async ({ page }) => {
  await open(page, { elsewhere: written, status: "working" });
  await stopAndResume(page).click();
  const sheet = page.getByRole("dialog", { name: "Stop and resume" });
  await expect(sheet).toContainText("Stop and resume a-2-idle?");
  await expect(sheet).toContainText(
    "The agent starts again and then knows what was said in the terminal.",
  );
  await expect(sheet).toContainText("Its unfinished work ends.");
  await expect(sheet).not.toContainText("still waiting");
  await expect(sheet).not.toContainText("Ends the agent");
  const before = (await agent(page)).run;
  await sheet.getByRole("button", { name: "Stop and resume" }).click();
  await expect.poll(async () => (await agent(page)).run).not.toBe(before);
  await expect(strip(page)).toHaveCount(0);
});

test("the sheet goes once there's nothing to catch up on", async ({ page }) => {
  await open(page, { elsewhere: written, status: "working" });
  await stopAndResume(page).click();
  const sheet = page.getByRole("dialog", { name: "Stop and resume" });
  await expect(sheet).toBeVisible();
  await scene(page, { elsewhere: terminal });
  await expect(sheet).toHaveCount(0);
});

test("messages that wait are said to stay here, and do", async ({ page }) => {
  await open(page, { elsewhere: terminal });
  await say(page, "first");
  await say(page, "second");
  await expect(waiting(page)).toHaveCount(2);
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name: "Stop agent…" }).click();
  const sheet = page.getByRole("dialog", { name: "Stop agent" });
  await expect(sheet).toContainText(
    "Messages still waiting won’t be sent. Yours stay here to send again.",
  );
  await sheet.getByRole("button", { name: "Stop agent" }).click();
  for (const row of [0, 1])
    await expect(waiting(page).nth(row)).toContainText(
      "Not sent: the agent ended. Your text is kept.",
    );
  // Once resumed, "Send again" goes to the new run.
  await page.getByTestId("resume").click();
  await expect.poll(async () => (await agent(page)).state).toBe("live");
  await waiting(page).first().getByTestId("send-again").click();
  await expect(page.getByTestId("send-refusal")).toHaveCount(1);
  const { run } = await agent(page);
  await expect.poll(() => aimed(page, "first")).toContain(run);
  // What isn't sent again is kept. Its words after a reload would be the mock's, which forgets.
  await page.reload();
  await expect(waiting(page).filter({ hasText: "second" })).toHaveCount(1);
});

test("a Stop agent is never followed by a Resume", async ({ page }) => {
  await open(page, { elsewhere: written });
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("button", { name: "Stop agent…" }).click();
  await page
    .getByRole("dialog", { name: "Stop agent" })
    .getByRole("button", { name: "Stop agent" })
    .click();
  await expect.poll(async () => (await agent(page)).state).toBe("stopped");
  await expect(page.getByTestId("resume")).toHaveText("Resume");
  await expect(strip(page)).toHaveCount(0);
});

test("offline, Stop and resume is off", async ({ page }) => {
  await open(page, { elsewhere: written });
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(stopAndResume(page)).toBeDisabled();
});

test("an open question can still be answered", async ({ page }) => {
  await open(page, {
    elsewhere: written,
    status: "blocked",
    questions: [
      {
        id: "q",
        kind: "ask",
        since: 0,
        parts: [{ question: "Which one?" }],
      },
    ],
  });
  await field(page).fill("the second");
  await expect(hint(page)).toHaveText(
    "Answers the question, instead of the options",
  );
  await expect(send(page)).toBeEnabled();
});

for (const [device, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("the list says where an agent's session is", async ({ page }) => {
      await open(page, { elsewhere: terminal });
      if (viewport.width < 800)
        await page.getByRole("button", { name: "Back" }).click();
      const needs = page.getByTestId("needs-you");
      const row = page
        .getByTestId("agents-list")
        .locator(`[data-agent="box:host/${term}"]`);
      await expect(row.last()).toContainText("Open in a terminal");
      await expect(
        needs.locator(`[data-agent="box:host/${term}"]`),
      ).toHaveCount(0);
      await scene(page, { elsewhere: { state: "open" } });
      await expect(row.last()).toContainText("In use elsewhere");
      await scene(page, { elsewhere: written });
      await expect(
        needs.locator(`[data-agent="box:host/${term}"]`),
      ).toContainText("Has to catch up");
    });
  });

test("a message that wasn't delivered is a quiet row in the sender's", async ({
  page,
}) => {
  await open(page);
  await page.evaluate((term) => {
    window.__mockHub!.appendEvents("box:host", `claude/${term}`, [
      {
        id: "900000000:0",
        kind: "user",
        source: "system",
        text: "please look at the parser",
        from: { agent: "a-9", name: "helper", event: "undelivered" },
      },
    ]);
  }, term);
  const notice = page.getByTestId("agent-notice");
  await expect(notice).toContainText(/Message to\s+helper\s+not delivered/);
  await expect(notice).not.toContainText("parser");
  await notice.getByRole("button", { name: /what it said/ }).click();
  await expect(notice).toContainText("please look at the parser");
});
