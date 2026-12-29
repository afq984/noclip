import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import agents from "../shared/fixtures/agents.json" with { type: "json" };
import claude from "../shared/fixtures/claude.json" with { type: "json" };
const boot = async (page: Page, path = "/") => {
  await page.goto(`${path}${path.includes("?") ? "&" : "?"}mock=1`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
};
async function control(
  page: Page,
  action:
    | "online"
    | "advance"
    | "tick"
    | "stalePrompt"
    | "replaceAsk"
    | "raceAsk"
    | "holdAskResults",
  arg?: boolean | number,
) {
  await page.evaluate(
    ({ action, arg }) => {
      const hub = window.__mockHub!;
      if (action === "online") hub.online(arg as boolean);
      else if (action === "holdAskResults") hub.holdAskResults(arg as boolean);
      else if (action === "tick") hub.tick(arg as number);
      else hub[action]();
    },
    { action, arg },
  );
}
async function sends(page: Page) {
  return page.evaluate(() => window.__mockHub!.inspect().sends);
}
async function compose(page: Page, text = "run tests") {
  await page.getByTestId("composer-input").fill(text);
  await page.getByTestId("composer-send").click();
}
const open = (page: Page, term = "claude", m = "local") =>
  boot(page, `/a/${m}/${term}`);

test("agents keep machine and pane order; needs-you is longest-wait-first", async ({
  page,
}) => {
  await boot(page);
  await expect(page.getByTestId("machine-group")).toHaveCount(3);
  expect(
    await page
      .getByTestId("machine-group")
      .evaluateAll((nodes) => nodes.map((n) => n.getAttribute("data-machine"))),
  ).toEqual(agents.machines.map((m) => m.m));
  for (const m of agents.machines) {
    const group = page.getByTestId("machine-group").filter({
      has: page.locator(
        `[data-testid="machine-heading"][data-machine="${m.m}"]`,
      ),
    });
    expect(
      await group
        .getByTestId("agent-row")
        .evaluateAll((nodes) => nodes.map((n) => n.getAttribute("data-agent"))),
    ).toEqual(
      agents.agents
        .filter((a) => a.m === m.m && !("managed" in a))
        .map((a) => `${a.m}/${a.term}`),
    );
  }
  const needs = agents.agents
    .filter((a) => a.status === "blocked" && !("managed" in a))
    .sort((a, b) => a.since - b.since)
    .map((a) => `${a.m}/${a.term}`);
  expect(
    await page
      .getByTestId("needs-you")
      .getByTestId("agent-row")
      .evaluateAll((nodes) => nodes.map((n) => n.getAttribute("data-agent"))),
  ).toEqual(needs);
});
test("opening a conversation loads its real parser events", async ({
  page,
}) => {
  await boot(page);
  await page
    .getByTestId("machine-group")
    .getByTestId("agent-row")
    .filter({ hasText: "claude" })
    .click();
  await expect(page).toHaveURL(/\/a\/local\/claude/);
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "local/claude",
  );
  await expect(page.getByTestId("transcript")).toHaveAttribute("role", "log");
  await expect(
    page.getByTestId("event").filter({ hasText: "hello back" }),
  ).toBeVisible();
});

const away = (page: Page, state: "up" | "connecting" | "down") =>
  page.evaluate(
    (state) => window.__mockHub!.setMachine("devbox", state),
    state,
  );
const devboxRow =
  '[data-testid="machine-group"] [data-agent="devbox/question"]';

test("a conversation that isn't stored says that its machine is away", async ({
  page,
}) => {
  await boot(page);
  await away(page, "connecting");
  await page.locator(devboxRow).click();
  const transcript = page.getByTestId("transcript");
  const line = transcript.getByText(
    "devbox isn't connected, so this can't be opened now.",
  );
  // The first attempt to connect is not yet a machine that is away.
  await expect(transcript.locator(".opening-page .spinner")).toBeVisible();
  await away(page, "down");
  await expect(line).toBeVisible();
  // The page says it, so no banner does as well.
  await expect(page.getByText(/cannot reach this machine/)).toHaveCount(0);
  // A retry is.
  await away(page, "connecting");
  await expect(line).toBeVisible();
  await away(page, "down");
  await expect(line).toBeVisible();
  await away(page, "up");
  await expect(transcript.getByTestId("event").first()).toBeVisible();
  await expect(line).toHaveCount(0);
});

test("a conversation read earlier shows from the phone while its machine is away", async ({
  page,
}) => {
  const transcript = page.getByTestId("transcript");
  const event = transcript.getByTestId("event").first();
  await boot(page, "/a/devbox/question");
  await expect(event).toBeVisible();
  // The app starts again, on the list.
  await boot(page);
  await away(page, "down");
  await page.locator(devboxRow).click();
  await expect(event).toBeVisible();
  const note = page.getByText("devbox is unreachable · showing a saved copy");
  await expect(note).toBeInViewport();
  // Not in the transcript, which scrolls: a long copy would leave it far above the screen.
  await expect(transcript.getByText(/saved copy/)).toHaveCount(0);
  // One line on a narrow phone, however long the machine's name: the name is what gets cut.
  await page.setViewportSize({ width: 360, height: 740 });
  const line = page.locator(".away-line");
  const height = (await line.boundingBox())!.height;
  await line
    .locator("span")
    .first()
    .evaluate((name) => {
      name.textContent =
        "a-build-machine-with-a-very-long-name.example.internal";
    });
  const fit = await line.evaluate((line) => {
    const [name, rest] = [...line.children] as HTMLElement[];
    return {
      cut: name!.scrollWidth > name!.clientWidth,
      end: rest!.getBoundingClientRect().right,
      words: rest!.scrollWidth <= rest!.clientWidth,
      height: line.getBoundingClientRect().height,
    };
  });
  expect(fit).toMatchObject({ cut: true, words: true, height });
  expect(fit.end).toBeLessThanOrEqual(360);
  await away(page, "up");
  await expect(note).toHaveCount(0);
});

test("a conversation on a machine the hub doesn't list says so", async ({
  page,
}) => {
  await boot(page, "/c/a-machine-since-removed/claude/fixture");
  const line = page.locator(".away-line");
  await expect(line).toHaveText(
    "a-machine-since-removed isn't connected to this hub",
  );
  await expect(page.getByText(/cannot reach this machine/)).toHaveCount(0);
  await page.setViewportSize({ width: 360, height: 740 });
  expect(
    await line.evaluate((line) => line.getBoundingClientRect().right),
  ).toBeLessThanOrEqual(360);
});

for (const kind of ["agy", "claude", "codex"] as const) {
  test(`a fresh ${kind} agent shows an empty transcript while running`, async ({
    page,
  }) => {
    const route = `/a/local/fresh-${kind}`;
    await page.setViewportSize({ width: 390, height: 844 });
    await boot(page, `${route}?scenario=fresh-agent`);
    const transcript = page.getByTestId("transcript");
    const empty = transcript.getByText(
      kind === "agy"
        ? "Transcript unavailable for this agent. Use Screen to see its output."
        : "No conversation yet.",
    );
    await expect(page.locator(".conv-title")).toContainText("Idle");
    await expect(empty).toBeVisible();
    await expect(transcript.locator(".opening-page .spinner")).toHaveCount(0);
    await expect(page.getByText("This agent ended.")).toHaveCount(0);
    if (kind === "agy") {
      await page.getByTestId("view-screen").click();
      await expect(page.locator("hub-screen")).toBeVisible();
      await boot(page, `${route}?scenario=fresh-agent-transcript`);
      await expect(transcript.getByText("No conversation yet.")).toBeVisible();
      await expect(page.locator("#composer-hint")).toContainText(
        "waiting for the agent's session",
      );
      return;
    }
    const prompt = "First prompt after starting the agent";
    await page.evaluate(
      ({ kind, prompt }) =>
        window.__mockHub!.startFreshConversation(kind, prompt),
      { kind, prompt },
    );
    await expect(transcript.getByText(prompt)).toBeVisible();
    await expect(empty).toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(route));
  });
}
/** Turns on "Show unsupported records" in Settings, and comes back. */
async function showRecords(page: Page) {
  const here = page.url();
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { navigate(route: string): void };
    };
    hub.navigate("/settings");
  });
  await page
    .getByRole("checkbox", { name: "Show unsupported records" })
    .check();
  await page.goBack();
  await expect(page).toHaveURL(here);
}
test("each event kind has a display surface, including non-speech records", async ({
  page,
}) => {
  await open(page);
  // Unsupported records are left out until Settings asks for them.
  const unsupported = page
    .getByTestId("event")
    .filter({ hasText: "Unsupported record" });
  await expect(unsupported).toHaveCount(0);
  await showRecords(page);
  for (const kind of new Set(claude.events.map((e) => e.kind)))
    await expect(
      page.locator(`[data-testid="event"][data-kind="${kind}"]`).first(),
    ).toBeAttached();
  await expect(
    page.getByTestId("event").filter({ hasText: "Unsupported record" }).first(),
  ).toBeAttached();
  await expect(page.getByTestId("diff").first()).toBeAttached();
  await expect(page.getByTestId("subagent").first()).toBeAttached();
  await expect(page.getByTestId("thinking").first()).toBeAttached();
});
test("tool disclosure expands and collapses without losing content", async ({
  page,
}) => {
  await open(page);
  const event = page.locator("[data-testid=event][data-kind=call]").first();
  const button = event.getByTestId("tool-toggle");
  await expect(button).toHaveAttribute("aria-expanded", "false");
  await expect(event.getByTestId("tool-body")).toBeHidden();
  const folded = event.locator(
    "xpath=ancestor::details[contains(@class,'folded-steps')]",
  );
  if (await folded.count()) await folded.locator(":scope > summary").click();
  await button.click();
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await expect(event.getByTestId("tool-body")).toBeVisible();
  await button.click();
  await expect(event.getByTestId("tool-body")).toBeHidden();
});
test("jump to latest resumes following the long transcript", async ({
  page,
}) => {
  await boot(page, "/a/local/claude?scenario=long");
  const log = page.getByTestId("transcript");
  await expect(log).toHaveAttribute("data-event-count", "2000");
  await log.evaluate((el) => {
    el.scrollTop = 0;
    el.dispatchEvent(new Event("scroll"));
  });
  await expect(page.getByTestId("jump-latest")).toBeVisible();
  await page.getByTestId("jump-latest").click();
  await expect
    .poll(() =>
      log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop),
    )
    .toBeLessThanOrEqual(48);
});
test("composer echoes locally and reconciles a single delivered prompt", async ({
  page,
}) => {
  await open(page);
  await compose(page, "unique local echo");
  await expect(page.getByTestId("composer-input")).toHaveValue("");
  await expect(page.getByTestId("pending-message")).toHaveCount(0);
  await expect(
    page.getByTestId("event").filter({ hasText: "unique local echo" }),
  ).toHaveCount(1);
  await expect
    .poll(async () => {
      const rows = await sends(page);
      return rows[0]?.state.state === "done" && rows[0].state.outcome;
    })
    .toBe("delivered");
});
test("working agent queues the send until the turn settles", async ({
  page,
}) => {
  await open(page, "live");
  await expect(page.getByTestId("composer-send")).toHaveText("Queue");
  await compose(page);
  await expect(page.getByTestId("pending-message")).toHaveAttribute(
    "data-state",
    "queued",
  );
  await control(page, "advance");
  await control(page, "advance");
  await control(page, "advance");
  await expect
    .poll(async () => {
      const row = (await sends(page))[0];
      return row?.state.state === "done" && row.state.outcome;
    })
    .toBe("delivered");
});
test("stale aim refuses, keeps text, and only a fresh tap recovers", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("composer-input").fill("keep this text");
  await control(page, "stalePrompt");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("send-refusal")).toContainText("Not sent");
  await expect(page.getByTestId("send-refusal")).toHaveAttribute(
    "data-reason",
    "conversation_moved",
  );
  await expect(page.getByTestId("pending-message")).toContainText(
    "keep this text",
  );
  await control(page, "stalePrompt");
  await page.getByTestId("send-anyway").click();
  await expect
    .poll(async () => {
      const rows = await sends(page);
      return rows[1]?.state.state === "done" && rows[1].state.outcome;
    })
    .toBe("delivered");
  expect((await sends(page)).length).toBe(2);
});
test("permission-widening choice selects then Send confirms", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  const option = page
    .getByTestId("ask-option")
    .filter({ hasText: "don't ask again" });
  await option.click();
  expect((await sends(page)).length).toBe(0);
  await expect(option).toHaveAttribute("aria-checked", "true");
  await page.getByTestId("ask-send").click();
  await expect
    .poll(async () => {
      const row = (await sends(page))[0];
      return row?.state.state === "done" && row.state.outcome;
    })
    .toBe("delivered");
  await expect(page.getByTestId("ask-receipt")).toContainText(
    "don't ask again",
  );
});
for (const [term, label] of [
  ["question", "Astro"],
  ["approval", "Approve once"],
] as const) {
  test(`${term} Ask selects an ordinary option then sends`, async ({
    page,
  }) => {
    await open(page, term, "devbox");
    await page.getByTestId("ask-option").filter({ hasText: label }).click();
    expect(await sends(page)).toHaveLength(0);
    await page.getByTestId("ask-send").click();
    await expect(page.getByTestId("ask-receipt")).toContainText(label);
    expect((await sends(page)).length).toBe(1);
  });
}

test("while the hub's refusal is delayed, another device's answer is not shown as ours", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  await control(page, "online", false);
  await control(page, "raceAsk");
  await page
    .getByTestId("ask-option")
    .filter({ hasText: "Yes", hasNotText: "don't" })
    .first()
    .click();
  await page.getByTestId("ask-send").click();
  // The hub has our request only as accepted: its refusal is held back.
  await control(page, "holdAskResults", true);
  await control(page, "online", true);
  const receipt = page.getByTestId("ask-receipt");
  await expect
    .poll(async () => (await sends(page)).some((r) => r.device === "dev_phone"))
    .toBe(true);
  // Give the accepted state time to reach the page before looking.
  await page.waitForTimeout(300);
  await expect(receipt).toHaveText(/^✓Work laptop chose .+ · \d\d:\d\d$/);
  await expect(receipt).not.toContainText("You");
  await control(page, "holdAskResults", false);
  await expect
    .poll(async () => {
      const row = (await sends(page)).find((r) => r.device === "dev_phone");
      return row?.state.state === "done" && row.state.reason;
    })
    .toBe("dialog_gone");
  await expect(receipt).toHaveText(/^✓Work laptop chose .+ · \d\d:\d\d$/);
});

test("stale Ask loses to another device and cannot answer twice", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  await page.getByTestId("composer-input").fill("draft survives");
  await control(page, "online", false);
  await control(page, "raceAsk");
  await page
    .getByTestId("ask-option")
    .filter({ hasText: "Yes", hasNotText: "don't" })
    .first()
    .click();
  await page.getByTestId("ask-send").click();
  await control(page, "online", true);
  await expect
    .poll(async () => {
      const rows = await sends(page);
      return (
        rows.find((r) => r.device === "dev_phone")?.state.state === "done" &&
        (
          rows.find((r) => r.device === "dev_phone")!.state as {
            reason?: string;
          }
        ).reason
      );
    })
    .toBe("dialog_gone");
  // The other device answered: its name appears once, and it is not "You".
  await expect(page.getByTestId("ask-receipt")).toHaveText(
    /^✓Work laptop chose .+ · \d\d:\d\d$/,
  );
  await expect(page.getByTestId("ask-receipt")).not.toContainText("You");
  await expect(page.getByTestId("composer-input")).toHaveValue(
    "draft survives",
  );
});
test("offline text is held locally then resent once with its original rid", async ({
  page,
}) => {
  await open(page);
  await control(page, "online", false);
  await expect(page.getByTestId("connection-state")).toContainText("Offline");
  await compose(page, "held offline");
  await expect(page.getByTestId("pending-message")).toHaveAttribute(
    "data-state",
    "held",
  );
  expect((await sends(page)).length).toBe(0);
  const rid = await page
    .getByTestId("pending-message")
    .getAttribute("data-rid");
  await control(page, "online", true);
  await expect
    .poll(async () => {
      const rows = await sends(page);
      return rows[0]?.state.state === "done" && rows[0].state.outcome;
    })
    .toBe("delivered");
  expect((await sends(page))[0]!.request.rid).toBe(rid);
});
test("screen toggle renders styled runs and stops viewing when hidden", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  await page.getByTestId("view-screen").click();
  await expect(page.getByTestId("screen")).toBeVisible();
  await expect(page.getByTestId("screen-run").first()).toContainText("Bash");
  await expect(page.getByTestId("screen")).toHaveAttribute(
    "data-hash",
    /^[0-9a-f]{32}$/,
  );
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().viewingScreens),
  ).toContainEqual({ device: "dev_phone", agent: "devbox/permission" });
  await page.getByTestId("view-screen").click();
  await expect(page.getByTestId("screen")).toBeHidden();
  await expect(page.getByTestId("transcript")).toBeVisible();
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().viewingScreens),
  ).toEqual([]);
});
test("notification URL lands on the agent and Back returns to Agents", async ({
  page,
}) => {
  await boot(page, "/a/devbox/permission?s=fixture&turn=42");
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "devbox/permission",
  );
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await page.getByTestId("back-agents").click();
  await expect(page.getByTestId("agents-list")).toBeVisible();
  await expect(page).toHaveURL(/\/\?mock=1$/);
});

for (const label of [
  "Yes, allow all edits during this session (shift+tab)",
  "Yes, allow reading from Downloads/ during this session",
  "Yes, and auto-accept edits",
  "Yes, and bypass permissions",
])
  test(`widening role uses select then Send: ${label}`, async ({ page }) => {
    const snapshot = structuredClone(agents);
    const ask = snapshot.agents.find(
      (a) => a.term === "permission" && a.m === "devbox",
    )!.ask!;
    ask.options.find((o) => o.role === "approve_always")!.label = label;
    await page.route("**/fixtures/agents.json", (route) =>
      route.fulfill({ json: snapshot }),
    );
    await open(page, "permission", "devbox");
    const option = page.getByTestId("ask-option").filter({ hasText: label });
    await option.click();
    expect((await sends(page)).length).toBe(0);
    await expect(option).toHaveAttribute("aria-checked", "true");
    await page.getByTestId("ask-send").click();
    await expect.poll(async () => (await sends(page)).length).toBe(1);
  });

test("Ask change notice never flashes on first render, navigation or reload", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  const notice = page.getByText("The prompt changed. Nothing was pressed.", {
    exact: true,
  });
  await expect(notice).toHaveCount(0);
  await page.getByTestId("back-agents").click();
  await page
    .locator('[data-testid="machine-group"] [data-agent="devbox/question"]')
    .click();
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await expect(notice).toHaveCount(0);
  await page.reload();
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await expect(notice).toHaveCount(0);
});

test("a dialog replaced while shown flashes the prompt changed notice", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  const before = await page.getByTestId("ask-card").getAttribute("data-dialog");
  await control(page, "replaceAsk");
  await expect(page.getByTestId("ask-card")).not.toHaveAttribute(
    "data-dialog",
    before!,
  );
  await expect(
    page.getByText("The prompt changed. Nothing was pressed.", { exact: true }),
  ).toBeVisible();
  expect(await sends(page)).toHaveLength(0);
});

test("Ask keyboard selects only within the card; Enter on an option never sends", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  await page.getByTestId("composer-input").press("1");
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  await page.getByTestId("ask-option").first().focus();
  await page.keyboard.press("2");
  await expect(page.getByTestId("ask-option").nth(1)).toHaveAttribute(
    "aria-checked",
    "true",
  );
  expect(await sends(page)).toHaveLength(0);
  await page.keyboard.press("Enter");
  await page.waitForTimeout(200);
  expect(await sends(page)).toHaveLength(0);
  // Activating Send sends.
  await page.getByTestId("ask-send").press("Enter");
  await expect.poll(async () => (await sends(page)).length).toBe(1);
});

test("a changed dialog clears the selection and disables Send", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  await page.getByTestId("ask-option").first().click();
  await control(page, "replaceAsk");
  await expect(page.getByTestId("ask-option").first()).toHaveAttribute(
    "aria-checked",
    "false",
  );
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  expect(await sends(page)).toHaveLength(0);
});

for (const wizard of [false, true]) {
  test(`typed Ask sends text with phone action key, wizard=${wizard}`, async ({
    page,
  }) => {
    if (wizard) {
      const snapshot = structuredClone(agents);
      (
        snapshot.agents.find((a) => a.term === "question")!.ask! as unknown as {
          multi: number[];
        }
      ).multi = [1, 2];
      await page.route("**/fixtures/agents.json", (route) =>
        route.fulfill({ json: snapshot }),
      );
    }
    await open(page, "question", "devbox");
    await page
      .getByTestId("ask-option")
      .filter({ hasText: "Type an answer" })
      .click();
    const field = page.getByTestId("ask-text");
    await expect(field).toHaveAttribute("enterkeyhint", "send");
    await expect(page.getByTestId("ask-send")).toBeDisabled();
    await field.fill("My own answer 2");
    await field.press("Enter");
    await expect(page.getByTestId("ask-receipt")).toContainText(
      "You typed an answer",
    );
    const rows = await sends(page);
    expect(rows).toHaveLength(1);
    expect(rows[0]!.request.payload).toEqual({
      option: "3",
      text: "My own answer 2",
    });
  });
}

for (const reason of [
  "answer_field_busy",
  "answer_not_focused",
  "answer_not_cleared",
  "answer_not_echoed",
  "answer_not_visible",
] as const) {
  test(`typed Ask retains text and offers Screen after ${reason}`, async ({
    page,
  }) => {
    await open(page, "question", "devbox");
    await page.evaluate(
      (reason) => window.__mockHub!.typedAnswerFailure(reason),
      reason,
    );
    await page
      .getByTestId("ask-option")
      .filter({ hasText: "Type an answer" })
      .click();
    await page.getByTestId("ask-text").fill("Keep these words");
    await page.getByTestId("ask-send").click();
    await expect(page.locator("hub-ask [role=alert]")).toBeVisible();
    await expect(page.getByTestId("ask-text")).toHaveValue("Keep these words");
    await page
      .getByTestId("ask-card")
      .getByRole("button", { name: "Show screen" })
      .click();
    await expect(page.getByTestId("screen")).toBeVisible();
  });
}

test("reload reconciles an old cached Ask without a changed-prompt flash", async ({
  page,
}) => {
  await open(page, "permission", "devbox");
  await control(page, "replaceAsk");
  await expect(page.getByTestId("ask-card")).toHaveAttribute(
    "data-dialog",
    /_next$/,
  );
  await expect
    .poll(() =>
      page.evaluate(async () => {
        const db = await new Promise<IDBDatabase>((resolve, reject) => {
          const request = indexedDB.open("hub-lit-v1", 1);
          request.onsuccess = () => resolve(request.result);
          request.onerror = () => reject(request.error);
        });
        try {
          const cached = await new Promise<{
            agents: { term: string; ask?: { id: string } }[];
          }>((resolve, reject) => {
            const request = db
              .transaction("data")
              .objectStore("data")
              .get("agents");
            request.onsuccess = () => resolve(request.result);
            request.onerror = () => reject(request.error);
          });
          return cached?.agents.find((a) => a.term === "permission")?.ask?.id;
        } finally {
          db.close();
        }
      }),
    )
    .toMatch(/_next$/);
  await page.reload();
  await expect(page.getByTestId("ask-card")).toHaveAttribute(
    "data-dialog",
    "dlg_permission",
  );
  await expect(
    page.getByText("The prompt changed. Nothing was pressed.", { exact: true }),
  ).toHaveCount(0);
});

test("typed Ask is held with text intact and one original rid until reconnect", async ({
  page,
}) => {
  await open(page, "question", "devbox");
  await control(page, "online", false);
  await page
    .getByTestId("ask-option")
    .filter({ hasText: "Type an answer" })
    .click();
  await page.getByTestId("ask-text").fill("held answer");
  await page.getByTestId("ask-send").click();
  await expect(page.getByTestId("ask-send")).toContainText("Held");
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  await expect(page.getByTestId("ask-text")).toHaveValue("held answer");
  expect(await sends(page)).toHaveLength(0);
  await control(page, "online", true);
  await expect(page.getByTestId("ask-receipt")).toContainText(
    "You typed an answer",
  );
  expect(await sends(page)).toHaveLength(1);
});

for (const state of ["exited", "none"] as const)
  test(`a past conversation whose liveness is ${state} says what's known`, async ({
    page,
  }) => {
    await page.route("**/fixtures/claude.json", async (route) => {
      const response = await route.fetch();
      await route.fulfill({
        response,
        json: { ...(await response.json()), liveness: { state } },
      });
    });
    await page.goto("/?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const { key, events } = await page.evaluate(
      async () => await (await fetch("/fixtures/claude.json")).json(),
    );
    await page.goto(`/c/local/${key}?mock=1`);
    // Its page is in, so the footer says what the page says.
    await expect(
      page.getByText(
        (events as { kind: string; text: string }[]).find(
          (e) => e.kind === "user",
        )!.text,
        { exact: true },
      ),
    ).toBeVisible();
    const footer = page.locator(".ended");
    await expect(footer).toContainText("Read only");
    if (state === "exited")
      await expect(footer).toContainText("Ended conversation");
    else await expect(footer).not.toContainText("Ended");
  });

test("opening a working agent delays the spinner and terminal Stop together", async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await boot(page);
  await page.evaluate(() => {
    window.__mockHub!.holdPageReplies("conv.page", true);
    window.__mockHub!.setStatus("local", "claude", "working");
  });
  await page
    .locator('[data-testid="machine-group"] [data-agent="local/claude"]')
    .first()
    .click();
  const transcript = page.getByTestId("transcript");
  await expect(transcript).toBeVisible();
  await expect(transcript).not.toContainText("Loading conversation");
  const row = transcript.locator(".working-row");
  const opening = transcript.locator(".opening-page");
  await expect(opening).toHaveCSS("animation-name", "wait-for-page");
  await expect(opening).toHaveCSS("animation-duration", "0.3s");
  await expect(opening.getByTestId("stop")).toBeVisible();
  const spinner = opening.locator(".spinner");
  await expect(spinner).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", false),
  );
  await expect(row).toBeVisible();
  await expect(spinner).toHaveCount(0);
});
