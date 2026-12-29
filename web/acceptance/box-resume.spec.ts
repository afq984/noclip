import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Resume of an ended box agent, offered where its composer said only that it had ended
// (api.md §2.9, agent.resume).

const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const resume = (page: Page) => page.getByTestId("resume");
const hint = (page: Page) => page.locator("#composer-hint");
/** Why the hub refused a Resume, above the field. */
const refusal = (page: Page) => page.locator("#composer-refusal");
type Failure =
  | "session_held"
  | "scan_failed"
  | "scan_incomplete"
  | "mode_unknown"
  | "start_unknown"
  | "folder";
const fail = (page: Page, how: Failure) =>
  page.evaluate((how) => window.__mockHub!.failNextBox(how), how);
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends.length);
const driver = (page: Page) =>
  page.evaluate(
    () =>
      window.__mockHub!.inspect().agents.find((a) => a.term === "a-scenario")!
        .driver!,
  );
type Asked = { t: string; key?: string; acceptIncompleteScan?: boolean };
const asked = (page: Page) =>
  page.evaluate(() => (window as unknown as { asked: Asked[] }).asked);

/** Opens the one agent of a mock box scenario, and notes what the app asks of the hub. */
async function open(page: Page, scenario: string) {
  await page.clock.install();
  await page.goto(
    `/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-${scenario}`,
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: Asked): unknown };
    };
    const said: Asked[] = ((window as unknown as { asked: Asked[] }).asked =
      []);
    const ask = hub.askRequest.bind(hub);
    hub.askRequest = (message) => {
      if (message.t === "agent.resume") said.push(message);
      return ask(message);
    };
  });
}

for (const [what, viewport, touch] of [
  ["a phone", { width: 390, height: 844 }, true],
  ["a desk", { width: 1280, height: 800 }, false],
] as const)
  test.describe(what, () => {
    test.use({ viewport, hasTouch: touch, isMobile: touch });
    test(`an ended agent is resumed from its composer, on ${what}`, async ({
      page,
    }) => {
      await open(page, "ended");
      await expect(hint(page)).toHaveText("Resume the agent to send");
      await field(page).fill("Then the README.");
      await expect(send(page)).toBeDisabled();
      const run = (await driver(page)).run;
      await (touch ? resume(page).tap() : resume(page).click());
      await expect(resume(page)).toHaveCount(0);
      expect((await driver(page)).run).not.toBe(run);
      // What was typed waits for the user.
      await expect(field(page)).toHaveValue("Then the README.");
      await expect(send(page)).toBeEnabled();
      expect(await sends(page)).toBe(0);
      expect((await asked(page)).length).toBe(1);
      if (touch) await expect(field(page)).not.toBeFocused();
      else await expect(field(page)).toBeFocused();
    });
  });

test("no Resume where the hub offers none, or the box takes nothing", async ({
  page,
}) => {
  for (const scenario of [
    "ended-for-good",
    "ended-stopped-box",
    "stopping",
    "working",
  ]) {
    await page.goto(
      `/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-${scenario}`,
    );
    await expect(field(page)).toBeVisible();
    await expect(resume(page)).toHaveCount(0);
  }
});

test("an ended agent whose turn had no result is offered Resume too", async ({
  page,
}) => {
  await open(page, "outcome-unknown");
  await expect(hint(page)).toHaveText("Resume the agent to send");
  await resume(page).click();
  await expect(resume(page)).toHaveCount(0);
});

test("a lost answer is asked again with the same key", async ({ page }) => {
  await open(page, "ended");
  await fail(page, "start_unknown");
  await resume(page).click();
  await page.clock.runFor(3000);
  await expect.poll(async () => (await asked(page)).length).toBe(2);
  const [first, second] = await asked(page);
  expect(second!.key).toBe(first!.key);
  await expect(resume(page)).toHaveCount(0);
});

for (const [how, words] of [
  [
    "session_held",
    "Can’t resume: this conversation is open in another Claude Code, perhaps in a terminal. Close it there first.",
  ],
  [
    "scan_failed",
    "Can’t resume: noclip couldn’t check what else uses this session.",
  ],
  [
    "mode_unknown",
    "Can’t resume: a newer version of noclip set this agent’s permissions, and this version doesn’t know them. Update noclip first.",
  ],
  ["folder", "Can’t resume: no such folder in box agent-ended: ~"],
] as const)
  test(`a refused Resume says why, and can be tried again: ${how}`, async ({
    page,
  }) => {
    await open(page, "ended");
    await fail(page, how);
    await resume(page).click();
    await expect(refusal(page)).toHaveText(words);
    await expect(resume(page)).toHaveText("Resume");
    await resume(page).click();
    await expect(resume(page)).toHaveCount(0);
    // Nothing was saved, and the run is the same: so is the key.
    const [first, second] = await asked(page);
    expect(second!.key).toBe(first!.key);
  });

test("a scan that ran in part can be accepted", async ({ page }) => {
  await open(page, "ended");
  await fail(page, "scan_incomplete");
  await resume(page).click();
  await expect(refusal(page)).toHaveText(
    "noclip couldn’t check every program. If it’s still open somewhere, messages can get lost.",
  );
  await expect(hint(page)).toHaveText("");
  await expect(resume(page)).toHaveText("Resume anyway");
  await resume(page).click();
  await expect(resume(page)).toHaveCount(0);
  expect((await asked(page)).map((q) => !!q.acceptIncompleteScan)).toEqual([
    false,
    true,
  ]);
});

/** The next Resume gets no answer, ever. */
const unanswered = (page: Page) =>
  page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: Asked): unknown };
    };
    const ask = hub.askRequest;
    hub.askRequest = () => {
      hub.askRequest = ask;
      return new Promise(() => {});
    };
  });

// The tap is saved: a phone that closed the app asks again, but not for ever.
for (const [after, sent] of [
  [5_000, true],
  [130_000, false],
] as const)
  test(`a Resume without an answer, the app opened again after ${after} ms`, async ({
    page,
  }) => {
    await open(page, "ended");
    await unanswered(page);
    await resume(page).click();
    await expect(resume(page)).toHaveText("Resuming…");
    await page.clock.fastForward(after);
    await page.reload();
    await expect(field(page)).toBeVisible();
    if (sent) await expect(resume(page)).toHaveCount(0);
    else {
      await expect(hint(page)).toHaveText("Resume isn’t confirmed. Try again.");
      expect((await driver(page)).run).toBe("j-scenario");
      await resume(page).click();
      await expect(resume(page)).toHaveCount(0);
    }
  });

/** The next Resume is answered `agent_state`, and the list stays as it is. */
const overtaken = (page: Page, reason: string) =>
  page.evaluate((reason) => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: Asked): unknown };
    };
    const ask = hub.askRequest;
    hub.askRequest = (message) => {
      hub.askRequest = ask;
      return Promise.resolve({
        t: "err",
        code: "agent_state",
        msg: "agent_state",
        detail: { reason },
      });
    };
  }, reason);

test("agent_state is no error: the app waits for the list", async ({
  page,
}) => {
  await open(page, "ended");
  await overtaken(page, "live");
  await resume(page).click();
  await expect(resume(page)).toHaveText("Resuming…");
  await expect(resume(page)).toHaveAttribute("aria-disabled", "true");
  // The button says it's under way: nothing asks for it to be pressed.
  await expect(hint(page)).toHaveText("");
  await resume(page).click({ force: true });
  expect(await asked(page)).toEqual([]);
  // The list never changed: it's offered again, with nothing said.
  await page.clock.runFor(31_000);
  await expect(resume(page)).toHaveText("Resume");
  await expect(hint(page)).toHaveText("Resume the agent to send");
});

test("an agent that may be on another session is named as the cause", async ({
  page,
}) => {
  await open(page, "ended");
  await overtaken(page, "session_move");
  await resume(page).click();
  await expect(refusal(page)).toHaveText(
    "Can’t resume: another agent may have moved to another session. Stop it first.",
  );
});

// The host's program died: its phase says failed, and the hub starts it for the next start or
// resume.
const hostAgent = (term: string) =>
  `/a/box:host/${term}?mock=1&scenario=box-host-failed`;

test("an agent of a failed host is resumed, and that starts the host", async ({
  page,
}) => {
  await page.goto(hostAgent("a-scenario"));
  await expect(hint(page)).toHaveText("Host stopped. Resume starts it again.");
  await expect(page.getByText("Failed")).toHaveCount(0);
  await expect(page.locator(".where")).not.toContainText("(");
  await field(page).fill("Go on.");
  await expect(send(page)).toBeDisabled();
  await resume(page).click();
  await expect(resume(page)).toHaveCount(0);
  await expect(send(page)).toBeEnabled();
  // The host runs again: the other agent's Resume is as for any.
  await page.getByTestId("back-agents").click();
  // All had ended, so the fold of stopped agents is open and stays so.
  await page
    .getByTestId("agents-list")
    .locator('[data-agent="box:host/a-second"]')
    .click();
  await expect(hint(page)).toHaveText("Resume the agent to send");
  await expect(resume(page)).toBeVisible();
});

test("New agent starts on a failed host, and says so once", async ({
  page,
}) => {
  await page.goto("/new?mock=1&scenario=box-host-failed");
  const screen = page.getByTestId("new-agent");
  await screen.locator(".place", { hasText: "Home" }).click();
  await expect(
    screen.getByText("Host stopped. It starts again with the next agent."),
  ).toHaveCount(1);
  await expect(screen.getByText("Failed")).toHaveCount(0);
  await screen.getByRole("textbox", { name: "Message" }).fill("Look around");
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(page).toHaveURL(/\/a\/box:host\//);
});

test("a stopped box is started from there, and then Resume is offered", async ({
  page,
}) => {
  await open(page, "ended-stopped-box");
  await expect(hint(page)).toContainText("Can't send yet: box");
  await page.getByRole("button", { name: "Start box…" }).click();
  // The sheet takes no press for its first 600 ms.
  await page.clock.runFor(700);
  await page.getByRole("button", { name: "Start", exact: true }).click();
  await expect(resume(page)).toBeVisible();
  await expect(page.getByRole("button", { name: "Start box…" })).toHaveCount(0);
});

for (const [what, viewport, touch] of [
  ["a phone", { width: 390, height: 844 }, true],
  ["a desk", { width: 1280, height: 800 }, false],
] as const)
  test.describe(what, () => {
    test.use({ viewport, hasTouch: touch, isMobile: touch });
    test(`the composer keeps its height as an agent is resumed, on ${what}`, async ({
      page,
    }) => {
      await open(page, "ended");
      const height = async () =>
        (await page.locator(".composer").boundingBox())!.height;
      const ended = await height();
      await resume(page).click();
      await expect(resume(page)).toHaveCount(0);
      expect(await height()).toBe(ended);
    });
  });

/** Every Resume from now on gets no answer in time. */
const silent = (page: Page) =>
  page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: Asked): unknown };
    };
    const said = (window as unknown as { asked: Asked[] }).asked;
    hub.askRequest = (message) => {
      said.push(message);
      return new Promise((resolve) => setTimeout(resolve, 35_000));
    };
  });

test("new connections add no retry loops", async ({ page }) => {
  await open(page, "ended");
  await silent(page);
  await resume(page).click();
  for (let i = 0; i < 3; i++) {
    await page.evaluate(() => window.__mockHub!.online(false));
    await page.clock.runFor(1000);
    await page.evaluate(() => window.__mockHub!.online(true));
    await page.clock.runFor(1000);
  }
  const before = (await asked(page)).length;
  // One loop: an answer's wait of 35 s, then 2 s, so two more in 80 s.
  await page.clock.runFor(80_000);
  expect((await asked(page)).length - before).toBe(2);
});
