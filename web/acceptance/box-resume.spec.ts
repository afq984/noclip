import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Send to an ended box agent resumes it, and the message goes in, by one box.send that asks for the
// resume (api.md §2.9). There's no Resume button.

const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const resume = (page: Page) => page.getByRole("button", { name: /^Resum/ });
/** A message of the user's that the conversation doesn't show yet, and the line under it. */
const pending = (page: Page) => page.getByTestId("pending-message");
const unsent = (page: Page) => page.getByTestId("send-refusal");
/** The user's message as the conversation has it. */
const arrived = (page: Page, words: string) =>
  page
    .getByTestId("transcript")
    .locator(".msg-user:not(.pending)", { hasText: words });
const resumesOnSend = "Send resumes the agent";
async function say(page: Page, words: string) {
  await field(page).fill(words);
  await send(page).click();
}
const hint = (page: Page) => page.locator("#composer-hint");
/** Why the hub refused a Resume, above the field. */
const refusal = (page: Page) => page.locator("#composer-refusal");
type Failure =
  | "session_held"
  | "scan_failed"
  | "scan_incomplete"
  | "mode_unknown"
  | "start_unknown"
  | "init_silent"
  | "folder";
const fail = (page: Page, how: Failure) =>
  page.evaluate((how) => window.__mockHub!.failNextBox(how), how);
const driver = (page: Page) =>
  page.evaluate(
    () =>
      window.__mockHub!.inspect().agents.find((a) => a.term === "a-scenario")!
        .driver!,
  );
type Asked = {
  t: string;
  rid?: string;
  resume?: boolean;
  acceptIncompleteScan?: boolean;
};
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
      if (message.t === "agent.resume" || message.t === "box.send")
        said.push(message);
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
    test(`Send resumes an ended agent, on ${what}`, async ({ page }) => {
      await open(page, "ended");
      await expect(hint(page)).toHaveText(resumesOnSend);
      await expect(resume(page)).toHaveCount(0);
      await expect(send(page)).toBeDisabled();
      await field(page).fill("Then the README.");
      await expect(hint(page)).toHaveText(resumesOnSend);
      const run = (await driver(page)).run;
      await (touch ? send(page).tap() : send(page).click());
      await expect(field(page)).toHaveValue("");
      await expect(arrived(page, "Then the README.")).toHaveCount(1);
      await expect(unsent(page)).toHaveCount(0);
      expect((await driver(page)).run).not.toBe(run);
      expect((await asked(page)).map((q) => [q.t, q.resume])).toEqual([
        ["box.send", true],
      ]);
    });
  });

test("the field is held where the agent can't be resumed, or the box takes nothing", async ({
  page,
}) => {
  for (const [scenario, words] of [
    ["ended-for-good", "Can't send: the agent is stopped"],
    ["ended-stopped-box", "Can't send yet: box agent-ended-stopped-box · "],
    ["stopping", "Can't send: the agent is stopping"],
  ] as const) {
    await page.goto(
      `/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-${scenario}`,
    );
    await expect(hint(page)).toContainText(words);
    await field(page).fill("Go on.");
    await expect(send(page)).toBeDisabled();
    await expect(resume(page)).toHaveCount(0);
  }
});

test("a turn that had no result says that a message goes on", async ({
  page,
}) => {
  await open(page, "outcome-unknown");
  await expect(page.getByTestId("outcome-unknown")).toHaveText(
    "Cut off while it was working. Some of the work may be done. Send a message to go on.",
  );
  await expect(hint(page)).toHaveText(resumesOnSend);
  await say(page, "Go on.");
  await expect(arrived(page, "Go on.")).toHaveCount(1);
  await expect(page.getByTestId("outcome-unknown")).toHaveCount(0);
});

test("two messages go in order, to one resumed run", async ({ page }) => {
  await open(page, "ended");
  await say(page, "First.");
  await say(page, "Second.");
  await expect(arrived(page, "First.")).toHaveCount(1);
  // The pending bubble is visible while the device is still saving the second message.
  await expect
    .poll(() => page.evaluate(() => window.__mockHub!.inspect().sends.length))
    .toBe(2);
  const run = (await driver(page)).run;
  await page.evaluate(() =>
    window.__mockHub!.setStatus("box:b-scenario", "a-scenario", "idle"),
  );
  await expect(arrived(page, "Second.")).toHaveCount(1);
  expect((await driver(page)).run).toBe(run);
  expect((await asked(page)).map((q) => q.t)).toEqual(["box.send", "box.send"]);
});

test("until the agent is ready, the message says it goes in then, and can be cancelled", async ({
  page,
}) => {
  await open(page, "ended");
  // The process is there and doesn't say yet that it's ready.
  await fail(page, "init_silent");
  await say(page, "Then the README.");
  await expect(pending(page)).toContainText("Goes in when the agent is ready");
  await expect(page.getByText("Held on this device")).toHaveCount(0);
  await page.clock.runFor(1500);
  await expect(
    pending(page).getByRole("button", { name: "Cancel" }),
  ).toBeEnabled();
  await page.evaluate(() => {
    const run = window
      .__mockHub!.inspect()
      .agents.find((a) => a.term === "a-scenario")!.driver!.run;
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      driver: { state: "live", run },
    });
    window.__mockHub!.setStatus("box:b-scenario", "a-scenario", "idle");
  });
  await expect(arrived(page, "Then the README.")).toHaveCount(1);
});

test("a message to a running agent that arrives after a stop elsewhere doesn't resume it", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.online(false));
  await say(page, "Not for a stopped agent.");
  await expect(pending(page)).toContainText("Held on this device");
  const run = (await driver(page)).run;
  // Stopped from another device while this one was away.
  await page.evaluate((run) => {
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      driver: { state: "stopped", run, resume: true },
    });
    window.__mockHub!.online(true);
  }, run);
  await expect(unsent(page)).toContainText("Not sent: the agent ended.");
  await expect(pending(page)).toContainText("Not for a stopped agent.");
  expect(await driver(page)).toMatchObject({ state: "stopped", run });
  expect((await asked(page)).map((q) => q.resume ?? false)).toEqual([false]);
});

test("a Send to an agent taken off the list puts it back", async ({ page }) => {
  await open(page, "ended");
  const removed = () =>
    page.evaluate(
      () =>
        !!window
          .__mockHub!.inspect()
          .agents.find((a) => a.term === "a-scenario")!.removed,
    );
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      removed: true,
    }),
  );
  expect(await removed()).toBe(true);
  await say(page, "Go on.");
  await expect(arrived(page, "Go on.")).toHaveCount(1);
  expect(await removed()).toBe(false);
});

test("a record that's gone leaves the message unsent, saying why", async ({
  page,
}) => {
  await open(page, "ended");
  await page.evaluate(() => window.__mockHub!.online(false));
  await say(page, "Go on.");
  await expect(pending(page)).toContainText("Held on this device");
  await page.evaluate(() => {
    const run = window
      .__mockHub!.inspect()
      .agents.find((a) => a.term === "a-scenario")!.driver!.run;
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      driver: { state: "stopped", run, missingRecord: true },
    });
    window.__mockHub!.online(true);
  });
  await expect(unsent(page)).toContainText(
    "Not sent: the agent's own record of this conversation is gone. Start a new agent instead.",
  );
});

test("a lost answer is asked again by the same message, then it goes", async ({
  page,
}) => {
  await open(page, "ended");
  await fail(page, "start_unknown");
  await say(page, "Go on.");
  await expect.poll(async () => (await asked(page)).length).toBe(1);
  await page.clock.runFor(6000);
  await expect.poll(async () => (await asked(page)).length).toBe(2);
  const [first, second] = await asked(page);
  expect(second!.rid).toBe(first!.rid);
  await expect(arrived(page, "Go on.")).toHaveCount(1);
});

for (const [how, words] of [
  [
    "session_held",
    "Not sent: this conversation is open in another Claude Code, perhaps in a terminal. Close it there first.",
  ],
  [
    "scan_failed",
    "Not sent: noclip couldn’t check what else uses this session.",
  ],
  [
    "mode_unknown",
    "Not sent: a newer version of noclip set this agent’s permissions, and this version doesn’t know them. Update noclip first.",
  ],
  ["folder", "Not sent: no such folder in box agent-ended: ~"],
] as const)
  test(`a refused resume leaves the message unsent, saying why: ${how}`, async ({
    page,
  }) => {
    await open(page, "ended");
    await fail(page, how);
    await say(page, "Go on.");
    await expect(unsent(page)).toContainText(words);
    await expect(field(page)).toHaveValue("");
    await expect(refusal(page)).toHaveCount(0);
    await expect(hint(page)).toHaveText(resumesOnSend);
    await page.getByTestId("send-again").click();
    await expect(unsent(page)).toHaveCount(0);
    await expect(arrived(page, "Go on.")).toHaveCount(1);
    // Another message, which asks again.
    const [first, second] = await asked(page);
    expect(second!.resume).toBe(true);
    expect(second!.rid).not.toBe(first!.rid);
  });

test("Edit puts a refused message back in the field", async ({ page }) => {
  await open(page, "ended");
  await fail(page, "session_held");
  await say(page, "Go on.");
  await unsent(page).getByRole("button", { name: "Edit" }).click();
  await expect(field(page)).toHaveValue("Go on.");
  await expect(pending(page)).toHaveCount(0);
});

test("a check that ran in part is accepted with Send anyway", async ({
  page,
}) => {
  await open(page, "ended");
  await fail(page, "scan_incomplete");
  await say(page, "Go on.");
  await expect(unsent(page)).toContainText(
    "Not sent yet: noclip couldn’t check every program. If this conversation is still open somewhere, messages can get lost.",
  );
  await expect(
    unsent(page).getByRole("button", { name: "Send again" }),
  ).toHaveCount(0);
  await unsent(page).getByRole("button", { name: "Send anyway" }).click();
  await expect(arrived(page, "Go on.")).toHaveCount(1);
  expect((await asked(page)).map((q) => !!q.acceptIncompleteScan)).toEqual([
    false,
    true,
  ]);
});

/** The next message gets no answer, ever. */
const unanswered = (page: Page) =>
  page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: Asked): unknown };
    };
    const ask = hub.askRequest.bind(hub);
    let lost = false;
    hub.askRequest = (message) => {
      if (message.t !== "box.send" || lost) return ask(message);
      lost = true;
      return new Promise(() => {});
    };
  });

// The message is saved: a phone that closed the app resumes and sends when it's next open.
for (const after of [5_000, 130_000])
  test(`a Send without an answer, the app opened again after ${after} ms`, async ({
    page,
  }) => {
    await open(page, "ended");
    await unanswered(page);
    await say(page, "Go on.");
    await expect(pending(page)).toContainText("Sending…");
    await page.clock.fastForward(after);
    await page.reload();
    await expect(field(page)).toBeVisible();
    await page.clock.runFor(10_000);
    await expect(arrived(page, "Go on.")).toHaveCount(1);
    await expect(unsent(page)).toHaveCount(0);
  });

test("an agent that may be on another session is named as the cause", async ({
  page,
}) => {
  await open(page, "ended");
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: Asked): unknown };
    };
    hub.askRequest = () =>
      Promise.resolve({
        t: "err",
        code: "agent_state",
        msg: "agent_state",
        detail: { reason: "session_move" },
      });
  });
  await say(page, "Go on.");
  await expect(unsent(page)).toContainText(
    "Not sent: another agent may have moved to another session. Stop it first.",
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
  await expect(hint(page)).toHaveText(resumesOnSend);
  await expect(page.getByText("Failed")).toHaveCount(0);
  await expect(page.locator(".where")).not.toContainText("(");
  await say(page, "Go on.");
  await expect(arrived(page, "Go on.")).toHaveCount(1);
  // The host runs again: the other agent is as any that has ended.
  await page.getByTestId("back-agents").click();
  // All had ended, so the fold of stopped agents is open and stays so.
  await page
    .getByTestId("agents-list")
    .locator('[data-agent="box:host/a-second"]')
    .click();
  await expect(hint(page)).toHaveText(resumesOnSend);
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

test("a stopped box is started from there, and then a message resumes", async ({
  page,
}) => {
  await open(page, "ended-stopped-box");
  await expect(hint(page)).toContainText("Can't send yet: box");
  await page.getByRole("button", { name: "Start box…" }).click();
  // The sheet takes no press for its first 600 ms.
  await page.clock.runFor(700);
  await page.getByRole("button", { name: "Start", exact: true }).click();
  await expect(hint(page)).toHaveText(resumesOnSend);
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
      await say(page, "Go on.");
      await expect(arrived(page, "Go on.")).toHaveCount(1);
      await expect.poll(height).toBe(ended);
    });
  });

test("beside a hub from before Send resumes, nothing says that a message resumes", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(field(page)).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.offerSendResumes(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page
    .getByRole("button", { name: "Stop agent…" })
    .click({ position: { x: 8, y: 8 } });
  const sheet = page.getByRole("dialog", { name: "Stop agent" });
  await expect(sheet).toContainText("Ends the agent. The conversation stays.");
  await expect(sheet).not.toContainText("resumes");

  // One that noclip stopped by itself.
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-models",
  );
  await expect(field(page)).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.offerSendResumes(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
    window.__mockHub!.boxScene("a-scenario", {
      status: "unknown",
      driver: {
        run: "j-scenario",
        state: "stopped",
        resume: true,
        cutOff: "limit",
      },
    });
  });
  const cut = page.getByTestId("cut-off");
  await expect(cut).toContainText("Stopped by noclip");
  await expect(cut).not.toContainText("A message starts it again");
});
