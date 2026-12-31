import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

const agent = "box:b-scenario";
/** Opens the one agent of a mock box scenario. */
async function open(page: Page, scenario: string) {
  await page.goto(
    `/a/${agent}/a-scenario?mock=1&scenario=box-agent-${scenario}`,
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
}
const field = (page: Page) => page.getByTestId("composer-input");
const button = (page: Page) => page.getByTestId("composer-send");
const pending = (page: Page) => page.getByTestId("pending-message");
const said = (page: Page) =>
  page.locator('[data-testid="transcript"] hub-event .msg-user');
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends.length);
const status = (page: Page, value: "working" | "idle") =>
  page.evaluate(
    ([m, value]) =>
      window.__mockHub!.setStatus(
        m!,
        "a-scenario",
        value as "working" | "idle",
      ),
    [agent, value],
  );
async function send(page: Page, text: string) {
  await field(page).fill(text);
  await button(page).click();
}

for (const size of [
  { name: "phone", width: 390, height: 844 },
  { name: "desktop", width: 1440, height: 900 },
])
  test.describe(size.name, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("an agent whose subagents still work takes a message at once", async ({
      page,
    }) => {
      await open(page, "background");
      await expect(button(page)).toHaveAccessibleName("Send");
      await send(page, "Check the links too.");
      await expect(said(page)).toHaveText(["Check the links too."]);
      await expect(pending(page)).toHaveCount(0);
      await expect(field(page)).toHaveValue("");
      expect(await sends(page)).toBe(1);
    });

    test("a busy agent's message is held by noclip until it can take it", async ({
      page,
    }) => {
      await open(page, "working");
      // With nothing typed, the button is Stop (box-stop.spec.ts).
      await field(page).fill("Then the README.");
      await expect(button(page)).toHaveAccessibleName("Queue");
      await expect(page.locator("#composer-hint")).toHaveText(
        "goes in at a safe point, without interrupting",
      );
      // The working row has no Stop of its own for a box's agent.
      await expect(
        page.getByText("Working", { exact: false }).last(),
      ).toBeVisible();
      await expect(page.getByTestId("stop")).toHaveCount(0);
      await send(page, "Then the README.");
      await expect(pending(page)).toContainText(
        "Waiting · goes in at a safe point",
      );
      await expect(pending(page)).toContainText("Then the README.");
      await expect(said(page)).toHaveCount(0);
      await status(page, "idle");
      await expect(said(page)).toHaveText(["Then the README."]);
      await expect(pending(page)).toHaveCount(0);
    });
  });

test("a message that waits while no turn runs is just Sending", async ({
  page,
}) => {
  await open(page, "working");
  await send(page, "Then the README.");
  await expect(pending(page)).toContainText("goes in at a safe point");
  // The turn is over and the message not yet gone.
  await page.evaluate(() => {
    const a = window
      .__mockHub!.inspect()
      .agents.find((a) => a.term === "a-scenario")!;
    delete a.turn;
    window.__mockHub!.upsert([{ ...a, status: "idle" }], []);
  });
  await expect(pending(page)).toContainText("Sending…");
  await expect(pending(page)).not.toContainText("safe point");
});

test("a message written offline goes once, when the hub is back", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(button(page)).toHaveAccessibleName("Hold");
  await send(page, "Written on the train.");
  await expect(pending(page)).toContainText("Held on this device");
  await expect(
    pending(page).getByRole("button", { name: "Cancel" }),
  ).toBeVisible();
  await expect(field(page)).toHaveValue("");
  expect(await sends(page)).toBe(0);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(said(page)).toHaveText(["Written on the train."]);
  await expect(pending(page)).toHaveCount(0);
  expect(await sends(page)).toBe(1);
});

test("a message cancelled before it was sent never goes", async ({ page }) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.online(false));
  await send(page, "Never mind.");
  await pending(page).getByRole("button", { name: "Cancel" }).click();
  await expect(pending(page)).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(button(page)).toHaveAccessibleName("Send");
  await send(page, "This one.");
  await expect(said(page)).toHaveText(["This one."]);
  expect(await sends(page)).toBe(1);
});

test("a message the box never got says so and can be sent again", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.failNextBox("not_written"));
  await send(page, "Are you there?");
  await expect(pending(page)).toContainText("never reached the agent");
  await expect(said(page)).toHaveCount(0);
  await pending(page).getByRole("button", { name: "Send again" }).click();
  await expect(said(page)).toHaveText(["Are you there?"]);
  await expect(pending(page)).toHaveCount(0);
  expect(await sends(page)).toBe(2);
});

test("a message that may have arrived is sent again only after a yes", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.failNextBox("write_unknown"));
  await send(page, "Delete the old branch.");
  await expect(pending(page)).toContainText("could deliver it twice");
  const refusal = page.getByTestId("send-refusal");
  for (const width of [320, 390]) {
    await page.setViewportSize({ width, height: 844 });
    const actions = await refusal
      .getByRole("button")
      .evaluateAll((buttons) =>
        buttons.map((b) => b.getBoundingClientRect().top),
      );
    expect(actions).toHaveLength(3);
    expect(new Set(actions).size).toBe(1);
    await expect(refusal.locator("span").nth(1)).toBeHidden();
  }
  page.once("dialog", (dialog) => void dialog.dismiss());
  await pending(page).getByRole("button", { name: "Send again" }).click();
  await page.waitForTimeout(200);
  expect(await sends(page)).toBe(1);
  page.once("dialog", (dialog) => void dialog.accept());
  await pending(page).getByRole("button", { name: "Send again" }).click();
  await expect(said(page)).toHaveText(["Delete the old branch."]);
  expect(await sends(page)).toBe(2);
});

test("a refused message's text goes back to the field, or away", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.failNextBox("harness_refused"));
  await send(page, "First.");
  await expect(pending(page)).toContainText("The agent dropped it");
  await field(page).fill("Typed since.");
  await pending(page).getByRole("button", { name: "Edit" }).click();
  await expect(pending(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("Typed since.\nFirst.");
  await page.evaluate(() => window.__mockHub!.failNextBox("harness_refused"));
  await button(page).click();
  await pending(page).getByRole("button", { name: "Dismiss" }).click();
  await expect(pending(page)).toHaveCount(0);
});

test("a starting agent's message is held until the agent is ready, and can be cancelled", async ({
  page,
}) => {
  await open(page, "starting");
  await expect(button(page)).toHaveAccessibleName("Queue");
  await expect(page.locator("#composer-hint")).toHaveText(
    "goes in when the agent is ready",
  );
  await send(page, "When you're up.");
  await expect(pending(page)).toContainText("Goes in when the agent is ready");
  expect(await sends(page)).toBe(1);
  await pending(page).getByRole("button", { name: "Cancel" }).click();
  await expect(pending(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("When you're up.");
});

// The receipts come before the transcript catches up.
const receipt = (page: Page, last: "acknowledged" | "started" | "discarded") =>
  page.evaluate((last) => {
    const model = document.querySelector("hub-transcript")!.model;
    const { rid, state } = model.boxSends.all[0]!;
    model.boxSends.receive(model, {
      t: "box.send.state",
      rid,
      version: (state?.version ?? 0) + 1,
      at: Date.now(),
      state: "done",
      outcome: "delivered",
      promptUid: state?.promptUid ?? "not-shown",
      receipt: last === "acknowledged" ? [last] : ["acknowledged", last],
    });
  }, last);
async function stopped(page: Page) {
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:b-scenario", "a-scenario", {
      status: "unknown",
      driver: {
        run: "j-scenario",
        state: "stopped",
        userStopped: true,
        resume: true,
      },
    }),
  );
  await page.waitForFunction(
    () =>
      document.querySelector("hub-transcript")!.model.agent?.driver
        ?.userStopped,
  );
}
test("Stop before the started receipt never offers a message already in the conversation again", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.failNextBox("waiting"));
  await send(page, "Only once.");
  await expect(said(page)).toHaveText(["Only once."]);
  await stopped(page);
  await expect(pending(page)).toHaveCount(0);
  await receipt(page, "started");
  await expect(said(page)).toHaveText(["Only once."]);
  await expect(pending(page)).toHaveCount(0);
});

test("an acknowledged message missing from the conversation is shown once the run ends", async ({
  page,
}) => {
  await open(page, "working");
  await send(page, "After this, the index.");
  await expect.poll(() => sends(page)).toBe(1);
  await receipt(page, "acknowledged");
  await page.evaluate(() => {
    const [a] = window
      .__mockHub!.inspect()
      .agents.filter((a) => a.term === "a-scenario");
    window.__mockHub!.upsert(
      [{ ...a, driver: { state: "stopped", run: "j-scenario" } }],
      [],
    );
  });
  await expect(pending(page)).toContainText("may not have worked on it");
  // Not offered while the agent can't take it.
  await expect(
    pending(page).getByRole("button", { name: "Edit" }),
  ).toBeVisible();
  await expect(
    pending(page).getByRole("button", { name: "Send again" }),
  ).toHaveCount(0);
  await expect(page.locator("#composer-hint")).toHaveText(
    "Can't send: the agent is stopped",
  );
});

test("a send with no result yet is called unconfirmed after 30 s", async ({
  page,
}) => {
  await page.clock.install();
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.failNextBox("unacknowledged"));
  await send(page, "Are you there?");
  await expect(pending(page)).toContainText("Sending…");
  // The 30 s count from the hub's answer, so let that arrive first.
  await expect.poll(() => sends(page)).toBe(1);
  await page.clock.runFor(500);
  await page.clock.fastForward(29_000);
  await expect(pending(page)).toContainText("Sending…");
  await page.clock.fastForward(2_000);
  await expect(pending(page)).toContainText("Not confirmed yet");
});

test("an agent noclip can't follow takes nothing", async ({ page }) => {
  await open(page, "stalled");
  await field(page).fill("Hello?");
  await expect(button(page)).toBeDisabled();
  await expect(page.locator("#composer-hint")).toHaveText(
    "Can't send: stop the agent first",
  );
});

for (const started of [false, true])
  test(`Stop agent after Claude Code ${started ? "started on" : "only queued"} a message`, async ({
    page,
  }) => {
    await open(page, "working");
    await send(page, "After this, the index.");
    await expect.poll(() => sends(page)).toBe(1);
    await receipt(page, "acknowledged");
    // The harness holds it: it says when it goes in, and there's nothing to take back.
    await expect(pending(page).locator(".msg-meta")).toHaveText(
      "Waiting · goes in at a safe point",
    );
    await expect(
      pending(page).getByRole("button", { name: "Cancel" }),
    ).toHaveCount(0);
    if (started) {
      await receipt(page, "started");
      await expect(pending(page)).toContainText("Taken by the agent");
    } else await receipt(page, "discarded");
    await stopped(page);
    await expect(pending(page)).toContainText(
      started ? "Taken by the agent" : "Not sent",
    );
    await expect(
      pending(page).getByRole("button", { name: "Send again" }),
    ).toHaveCount(started ? 0 : 1);
  });

// Claude Code gets /clear only between turns, and says it has started on a message a little after
// the turn that the message itself opens.
for (const [what, scenario, text] of [
  ["a /clear sent with no turn open", "background", "/clear"],
  ["a message sent with no turn open", "background", "Check the links too."],
  [
    "a message sent during the turn before",
    "working",
    "After this, the index.",
  ],
] as const)
  test(`of ${what} no place is claimed in the turn that opens`, async ({
    page,
  }) => {
    await open(page, scenario);
    await page.evaluate(() => window.__mockHub!.failNextBox("unacknowledged"));
    await send(page, text);
    await expect.poll(() => sends(page)).toBe(1);
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-scenario", {
        status: "working",
        turn: "t-next",
      }),
    );
    await receipt(page, "acknowledged");
    await expect(pending(page).locator(".msg-meta")).toHaveText("Waiting");
  });

test("a queued message the agent then refuses comes back with Send again", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.failNextBox("waiting"));
  await send(page, "After this, the index.");
  await expect(said(page)).toHaveText(["After this, the index."]);
  await expect(pending(page)).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.refuseWaiting());
  await expect(pending(page)).toContainText(
    "The agent dropped it before starting on it.",
  );
  await pending(page).getByRole("button", { name: "Send again" }).click();
  await status(page, "idle"); // the mock's agent still works on the first turn
  await expect(said(page)).toHaveText([
    "After this, the index.",
    "After this, the index.",
  ]);
  await expect(pending(page)).toHaveCount(0);
  expect(await sends(page)).toBe(2);
});

test("a message just sent reads Sending from its first frame, at one height", async ({
  page,
}) => {
  await open(page, "background");
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  // Every state the row's line goes through, with its height.
  await page.evaluate(() => {
    const seen: string[] = ((window as unknown as { lines: string[] }).lines =
      []);
    new MutationObserver(() => {
      for (const line of document.querySelectorAll<HTMLElement>(
        '[data-testid="pending-message"] .msg-meta',
      ))
        seen.push(
          `${line.innerText.trim()} ${line.getBoundingClientRect().height}`,
        );
    }).observe(document.body, {
      childList: true,
      subtree: true,
      characterData: true,
      attributes: true,
    });
  });
  await send(page, "Check the links too.");
  await expect(pending(page)).toContainText("Sending…");
  await page.waitForTimeout(300); // for the save, and the post after it
  const lines = await page.evaluate(
    () => (window as unknown as { lines: string[] }).lines,
  );
  expect([...new Set(lines)]).toEqual([expect.stringMatching(/^Sending… /)]);
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect(pending(page)).toHaveCount(0);
});

test("an agent's message is shown as that agent's, never in the user's bubble", async ({
  page,
}) => {
  await open(page, "working");
  const name = `\u202e${"long ".repeat(10)}`;
  const quote = `[noclip] Not from the user. From another agent, a-1.\n\nmine`;
  await page.evaluate(
    ([m, name, quote]) => {
      const add = (
        text: string,
        from?: { agent?: string; name?: string; mixed?: true },
      ) => window.__mockHub!.append(m!, "claude/a-scenario", text, from);
      add("Done.\nAll green.", { agent: "a-2", name: name! });
      add("an agent's and mine", { mixed: true });
      add(quote!);
    },
    [agent, name, quote],
  );
  // What the user typed that only reads like an agent's is still theirs.
  await expect(said(page).last()).toHaveText(quote);
  await expect(said(page).filter({ hasText: "Done." })).toHaveCount(0);
  await expect(
    said(page).filter({ hasText: "an agent's and mine" }),
  ).toHaveCount(0);
  const [one, mixed] = await page.getByTestId("agent-message").all();
  await expect(one!.locator("bdi")).toHaveText(
    `${[...name].slice(0, 32).join("")}…`,
  );
  // An agent's is one line until it's opened.
  await expect(one!.locator(".msg-quote")).toBeHidden();
  await one!.locator("summary").click();
  await expect(one!.locator(".msg-quote")).toHaveText("Done.\nAll green.");
  // One that may hold the user's words shows them unasked.
  await expect(mixed!.locator("bdi")).toHaveText("several senders");
  await expect(mixed!.locator(".msg-quote")).toBeVisible();
});

test("a message that the harness joined with notices shows once, in its place among them", async ({
  page,
}) => {
  await open(page, "working");
  await send(page, "Check the links too.");
  await expect(pending(page)).toContainText("Check the links too.");
  await expect.poll(() => sends(page)).toBe(1); // it is saved first
  await page.evaluate((m) => {
    const hub = window.__mockHub!;
    const uid = `u${hub.inspect().sends[0]!.request.rid.slice(1, 17)}`;
    const done = (name: string) => ({
      uid: `${name}:0`,
      text: `${name} is done.`,
      from: { agent: name, name, event: "ended" as const },
    });
    hub.appendJoined(m!, "claude/a-scenario", [
      done("one"),
      { uid, text: "Check the links too." },
      done("two"),
    ]);
  }, agent);
  await expect(pending(page)).toHaveCount(0);
  await expect(said(page).filter({ hasText: "Check the links" })).toHaveCount(
    1,
  );
  await expect(page.getByTestId("agent-notice")).toHaveCount(2);
  const last = page.locator('[data-testid="transcript"] hub-event');
  await expect(last.nth(-3)).toContainText("one finished");
  await expect(last.nth(-2)).toHaveText("Check the links too.");
  await expect(last.nth(-1)).toContainText("two finished");
});

test("a message a hub with boxes off refuses is kept, and the app says why", async ({
  page,
}) => {
  await open(page, "working");
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await send(page, "Check the links too.");
  await expect(pending(page)).toContainText("Sending…");
  await page.evaluate(() => {
    window.__mockHub!.boxesOff("The hub listens on TCP.");
    window.__mockHub!.holdSendRequests(false);
    // The mock's restart drops the connection and leaves it down.
    window.__mockHub!.online(true);
  });
  // The list says it too, out of sight.
  await expect(page.locator("#composer-hint")).toContainText(
    "Boxes are off: The hub listens on TCP.",
  );
  await expect(pending(page)).toContainText("Check the links too.");
  await expect(pending(page)).toContainText("Held on this device");
  await expect(said(page).filter({ hasText: "Check the links" })).toHaveCount(
    0,
  );
});

test("a message whose sender nobody knows is open, but folded while the app's copy of it stands", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, "background");
  const row = (id: number, text: string, more: { uid?: string } = {}) =>
    page.evaluate(
      ([m, id, text, more]) =>
        window.__mockHub!.appendEvents(m, "claude/a-scenario", [
          {
            id: `${id}:0`,
            kind: "user",
            source: "prompt",
            text,
            ...(more.uid ? more : { from: {} }),
          },
        ]),
      [agent, 900000000 + id, text, more] as const,
    );
  const rows = page.getByTestId("agent-message");
  const words = "Check the links in the README and in every page under docs.";
  await row(1, "typed before");
  await expect(rows.locator("summary")).toHaveText(
    /^\s*Message\s*sender unknown\s*typed before\s*$/,
  );
  await page.evaluate(() => window.__mockHub!.failNextBox("unacknowledged"));
  await send(page, words);
  await expect.poll(() => sends(page)).toBe(1);
  await row(2, words);
  await row(3, "typed after");
  await expect(rows).toHaveCount(3);
  await expect(pending(page)).toContainText(words);
  const shown = () =>
    rows.evaluateAll((all) => all.map((d) => (d as HTMLDetailsElement).open));
  expect(await shown()).toEqual([true, false, true]);
  // The message's words give way, and never what is said of its sender.
  const label = rows.nth(1).locator(".msg-dir");
  expect(await label.evaluate((e) => e.scrollWidth <= e.clientWidth)).toBe(
    true,
  );
  const target = (await rows.nth(1).locator(".target").boundingBox())!;
  expect(target.width).toBeGreaterThan(80);
  expect(target.x + target.width).toBeLessThanOrEqual(390);
  // The hub finds out that it's the user's.
  const rid = await page.evaluate(
    () => window.__mockHub!.inspect().sends.at(-1)!.request.rid,
  );
  await row(2, words, { uid: `u${rid.slice(1, 17)}` });
  await expect(said(page)).toHaveText([words]);
  await expect(pending(page)).toHaveCount(0);
  expect(await shown()).toEqual([true, true]);
  // One that nobody confirms opens once the user lets the copy go.
  await page.evaluate(() => window.__mockHub!.failNextBox("write_unknown"));
  await send(page, "and the images");
  await expect(pending(page)).toContainText("Dismiss");
  await row(4, "and the images");
  await expect(rows).toHaveCount(3);
  expect(await shown()).toEqual([true, true, false]);
  await page.getByRole("button", { name: "Dismiss" }).click();
  await expect.poll(shown).toEqual([true, true, true]);
  await page.getByRole("button", { name: "More" }).click();
  await expect(
    page.locator(".prompt-row", { hasText: "and the images" }),
  ).toHaveText("Sender unknown: and the images");
});

test("a long sender's name gives way to the message's words", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await open(page, "working");
  await page.evaluate(
    ([m]) =>
      window.__mockHub!.append(
        m!,
        "claude/a-scenario",
        "The tests pass on both.",
        { agent: "a-2", name: "\u5be9".repeat(32) },
      ),
    [agent],
  );
  const row = page.getByTestId("agent-message").locator("summary");
  const name = (await row.locator(".msg-dir").boundingBox())!;
  const words = (await row.locator(".target").boundingBox())!;
  expect(words.width).toBeGreaterThan(80);
  expect(name.x + name.width).toBeLessThanOrEqual(words.x);
  expect(words.x + words.width).toBeLessThanOrEqual(390);
});
