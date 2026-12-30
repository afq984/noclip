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
    "Waits until the terminal is closed",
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
  await expect(sheet).toContainText("Stop and resume this agent?");
  await expect(sheet).toContainText("a-2-idle");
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

test("a refused Stop and resume says why above the field", async ({ page }) => {
  await open(page, { elsewhere: written, status: "working" });
  await page.evaluate(() => window.__mockHub!.failNextBox("session_held"));
  await stopAndResume(page).click();
  await page
    .getByRole("dialog", { name: "Stop and resume" })
    .getByRole("button", { name: "Stop and resume" })
    .click();
  await expect(page.locator("#composer-refusal")).toContainText(
    "Can’t resume: this conversation is open in another",
  );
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
  // At its start: the button that answers comes under its middle, and a second press there at once
  // is taken for a double tap (press-guard.ts).
  await page
    .getByRole("button", { name: "Stop agent…" })
    .click({ position: { x: 8, y: 8 } });
  const sheet = page.getByRole("dialog", { name: "Stop agent" });
  await expect(sheet).toContainText(
    "Messages still waiting won’t be sent. Yours stay here to send again.",
  );
  await sheet.getByRole("button", { name: "Stop agent" }).click();
  for (const row of [0, 1])
    await expect(waiting(page).nth(row)).toContainText(
      /Not sent\s*·\s*Send again\s*·\s*Edit/,
    );
  // "Send again" resumes the agent, and goes to the new run.
  const again = waiting(page).first().getByTestId("send-again");
  await expect(again).toBeEnabled();
  // Without a connection it stays, and looks it.
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(again).toBeDisabled();
  await expect(again).toHaveCSS("font-weight", "400");
  await page.evaluate(() => window.__mockHub!.online(true));
  await waiting(page).first().getByTestId("send-again").click();
  await expect.poll(async () => (await agent(page)).state).toBe("live");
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
  await page
    .getByRole("button", { name: "Stop agent…" })
    .click({ position: { x: 8, y: 8 } });
  await page
    .getByRole("dialog", { name: "Stop agent" })
    .getByRole("button", { name: "Stop agent" })
    .click();
  await expect.poll(async () => (await agent(page)).state).toBe("stopped");
  await expect(page.locator("#composer-hint")).toHaveText(
    "Send resumes the agent",
  );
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

const both = {
  state: "both",
  said: "s1",
  terminal: true,
} as const;
const inField =
  "Said in a terminal meanwhile:\n\nMe: also handle an empty list\n\nAnswer: Done: an empty list now returns early.";
const saved = (page: Page, key: string) =>
  page.evaluate(
    (key) =>
      new Promise<unknown>((resolve, reject) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onerror = () => reject(open.error);
        open.onsuccess = () => {
          const r = open.result
            .transaction("data")
            .objectStore("data")
            .get(key);
          r.onsuccess = () => resolve(r.result);
        };
      }),
    key,
  );
/** Past what counts as a double tap. */
const apart = (page: Page) => page.waitForTimeout(700);
const put = (page: Page) =>
  strip(page).getByRole("button", { name: "Put it in the field" });
const dismiss = (page: Page) =>
  strip(page).getByRole("button", { name: "Dismiss" });

test("a terminal open while the agent works: said before it's lost", async ({
  page,
}) => {
  await open(page, {
    elsewhere: { ...terminal, both: true, since: Date.now(), pid: 4711 },
  });
  await expect(strip(page)).toHaveText(
    /^\s*Also\s+open in a terminal since \d\d:\d\d · process 4711\.\s+The agent was working meanwhile, so it won’t learn what’s written there\. Close it, and open it again to go on there\.\s*$/,
  );
  await scene(page, { status: "working" });
  await expect(strip(page)).toContainText(
    "Close it, and open it again when the agent has finished.",
  );
  await expect(strip(page).getByRole("button")).toHaveCount(0);
  await say(page, "go on");
  await expect(waiting(page)).toContainText(
    "Waits until the terminal is closed",
  );
});

test("both went on: the words go into the field, and the strip goes once they're sent", async ({
  page,
}) => {
  await open(page, { elsewhere: both });
  await expect(strip(page)).toContainText(
    "The agent and the terminal both went on. The agent doesn’t know what was said in the terminal.",
  );
  await expect(strip(page)).not.toContainText("Tell it again");
  await field(page).fill("and then:");
  await expect(send(page)).toBeEnabled();
  await put(page).click();
  await expect(field(page)).toHaveValue(`and then:\n\n${inField}`);
  // Never sent by itself, and put only once.
  await apart(page);
  await put(page).click();
  await expect(field(page)).toHaveValue(`and then:\n\n${inField}`);
  await expect(waiting(page)).toHaveCount(0);
  await expect(strip(page)).toBeVisible();
  await send(page).click();
  await expect(strip(page)).toHaveCount(0);
});

test("messages aren't held once both went on, and other words leave the strip", async ({
  page,
}) => {
  await open(page, { elsewhere: both });
  await put(page).click();
  await say(page, "never mind that, run the tests");
  await expect(waiting(page).filter({ hasText: "Waits" })).toHaveCount(0);
  await expect(strip(page)).toBeVisible();
});

test("words sent earlier don't end the strip for what was said since", async ({
  page,
}) => {
  await open(page, { elsewhere: both, status: "working" });
  await put(page).click();
  await send(page).click();
  await expect(waiting(page)).toHaveCount(1);
  // The terminal is opened again and more is said, while the message still waits.
  await scene(page, { elsewhere: { ...both, said: "s2" } });
  await apart(page);
  await put(page).click();
  await expect(field(page)).toHaveValue(inField);
  const rest = () =>
    page.evaluate(
      (term) => window.__mockHub!.setStatus("box:host", term, "idle"),
      term,
    );
  await rest();
  await expect(waiting(page)).toHaveCount(0);
  await apart(page);
  await expect(strip(page)).toContainText("both went on");
  // The one that carries the newer words does end it.
  await send(page).click();
  await expect(field(page)).toHaveValue("");
  await rest();
  await expect(strip(page)).toHaveCount(0);
});

/** The words as the answer to an open question: the field answers it. */
async function answering(page: Page) {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await page.evaluate(
    (both) =>
      window.__mockHub!.boxScene("a-scenario", { elsewhere: { ...both } }),
    both,
  );
  await put(page).click();
  await expect(field(page)).toHaveValue(inField);
}

test("sent as an answer, the words end the strip once it's delivered", async ({
  page,
}) => {
  await answering(page);
  await send(page).click();
  await expect(strip(page)).toHaveCount(0);
});

test("a refused answer leaves the strip, and the words in the field", async ({
  page,
}) => {
  await answering(page);
  await page.evaluate(() => window.__mockHub!.failNextBox("unacknowledged"));
  await send(page).click();
  await expect(field(page)).toHaveValue("");
  await apart(page);
  await expect(strip(page)).toContainText("both went on");
  await page.evaluate(() =>
    window.__mockHub!.refuseAnswers("question_answered"),
  );
  await expect(field(page)).toHaveValue(inField);
  await expect(strip(page)).toContainText("both went on");
});

test("× ends it", async ({ page }) => {
  await open(page, { elsewhere: both });
  await dismiss(page).click();
  await expect(strip(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("");
});

test("where the hub can't give the words, only × is left", async ({ page }) => {
  await open(page, { elsewhere: both });
  await page.evaluate(() => window.__mockHub!.terminalSaid(null));
  await put(page).click();
  await expect(strip(page)).toContainText("Tell it again if it matters.");
  await expect(put(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("");
  // More said since: asked again.
  await page.evaluate(() =>
    window.__mockHub!.terminalSaid({
      words: [{ by: "user", text: "one more thing" }],
      cut: true,
    }),
  );
  await scene(page, { elsewhere: { ...both, said: "s2" } });
  await apart(page);
  await put(page).click();
  await expect(field(page)).toHaveValue(
    "Said in a terminal meanwhile:\n\nMe: one more thing…",
  );
});

test("it stays over Stop and Resume, and offline it can't be used", async ({
  page,
}) => {
  await open(page, { elsewhere: both });
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page
    .getByRole("button", { name: "Stop agent…" })
    .click({ position: { x: 8, y: 8 } });
  const sheet = page.getByRole("dialog", { name: "Stop agent" });
  await expect(sheet).not.toContainText("terminal");
  await sheet.getByRole("button", { name: "Stop agent" }).click();
  await expect.poll(async () => (await agent(page)).state).toBe("stopped");
  await expect(strip(page)).toContainText("both went on");
  await say(page, "Go on.");
  await expect.poll(async () => (await agent(page)).state).toBe("live");
  await expect(strip(page)).toContainText("both went on");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(put(page)).toBeDisabled();
  await expect(dismiss(page)).toBeDisabled();
});

test("words put in the field before a reload still end the strip when sent", async ({
  page,
}) => {
  await open(page, { elsewhere: both });
  await put(page).click();
  await expect(field(page)).toHaveValue(inField);
  // The words' `said` is saved a moment after the field's text.
  await expect.poll(() => saved(page, "terminalWords")).toBeTruthy();
  // The mock forgets the scene with the page; the app keeps its field.
  await page.reload();
  await expect(field(page)).toHaveValue(inField);
  await scene(page, { elsewhere: both });
  await send(page).click();
  await expect(strip(page)).toHaveCount(0);
});

test("stopping the agent beside an open terminal is warned of", async ({
  page,
}) => {
  const since = new Date(2026, 0, 2, 14, 3).getTime();
  await open(page, {
    elsewhere: { ...terminal, both: true, since },
    sessionId: "0199c2f4-5e1a-7c33-9b2d-4a6f8e1c9d07",
  });
  const warning =
    "Close the terminal first, or the agent can forget what it did since 14:03.";
  const more = page.getByRole("button", { name: "More", exact: true });
  await more.click();
  await page.getByRole("button", { name: "Stop agent…" }).click();
  const stop = page.getByRole("dialog", { name: "Stop agent" });
  await expect(stop).toContainText(warning);
  await expect(stop.getByRole("button", { name: "Stop agent" })).toBeEnabled();
  await page.keyboard.press("Escape");
  await more.click();
  await page.getByRole("button", { name: "Continue in a terminal…" }).click();
  const move = page.getByRole("dialog", { name: "Continue in a terminal" });
  await expect(move).toContainText(warning);
  await scene(page, { elsewhere: { ...terminal, both: true } });
  await expect(move).toContainText("forget what it did meanwhile.");
  await scene(page, { elsewhere: terminal });
  await expect(move).not.toContainText("forget");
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
        text: "One more thing.\n\nplease look at the parser",
        from: { agent: "a-9", name: "helper", event: "undelivered" },
      },
    ]);
  }, term);
  const notice = page.getByTestId("agent-notice");
  await expect(notice).toContainText(/Message to\s+helper\s+not delivered/);
  await expect(notice).not.toContainText("parser");
  await notice
    .getByRole("button", { name: /not delivered: One more thing/ })
    .click();
  await expect(notice).toContainText("please look at the parser");
});
