import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// The first day (tasks/first-day-ux.md): how to begin, and where the cursor is after Send.

const desk = { width: 1280, height: 800 };
const phone = { width: 390, height: 844 };

/** A hub that nothing has run on yet, with a host or one box in the state named. */
async function firstDay(page: Page, box = "host") {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), agents: [] },
    });
  });
  await page.goto(`/?mock=1&scenario=box-${box}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const newAgent = (page: Page) =>
  page.getByRole("button", { name: /^New agent/ }).filter({
    hasText: "New agent",
  });

for (const [what, viewport] of [
  ["a desk", desk],
  ["a phone", phone],
] as const)
  test(`with no agents, one button says how to begin, on ${what}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await firstDay(page);
    const button = page
      .getByRole("button", { name: /^New agent/ })
      .filter({ hasText: "New agent" });
    await expect(button).toBeVisible();
    await expect(page.getByText("Pick an agent")).toHaveCount(0);
    // Said once: by the host's group, which says where; nothing about needs or History.
    await expect(page.locator("hub-agents .box-notice")).toHaveText(
      "No agents.",
    );
    await expect(page.getByText("No agents running")).toHaveCount(1);
    await expect(page.locator("hub-agents .list-none")).toHaveCount(0);
    await expect(page.getByText("Nothing needs you")).toHaveCount(0);
    await expect(page.getByText(/appear in History/)).toHaveCount(0);
    await expect(page.locator(".list-how")).toHaveCount(0);
    const box = (await button.boundingBox())!;
    const middle = box.x + box.width / 2;
    if (viewport === desk) expect(middle).toBeGreaterThan(desk.width / 2);
    else expect(middle).toBeCloseTo(phone.width / 2, -1);
    await button.click();
    await expect(page.getByTestId("new-agent")).toBeVisible();
  });

// Whether the button shows, and whether it can be pressed, by the only box's state.
for (const [box, shown] of [
  ["running", "enabled"],
  ["starting", "disabled"],
  ["recovering", "disabled"],
  ["stopped", "none"],
  ["failed", "none"],
  ["stalled", "none"],
  ["restart", "none"],
] as const)
  test(`New agent on an empty hub whose box is ${box}: ${shown}`, async ({
    page,
  }) => {
    await page.setViewportSize(desk);
    await firstDay(page, box);
    if (shown === "none") {
      // Nowhere to start one. The box says what it needs; nobody is told to make another.
      await expect(page.locator(".list-how")).toHaveCount(0);
      await expect(page.locator(".desktop-empty")).toHaveText("");
      await expect(newAgent(page)).toHaveCount(0);
    } else {
      await expect(newAgent(page)).toBeVisible();
      await expect(newAgent(page)).toBeEnabled({
        enabled: shown === "enabled",
      });
    }
  });

test("folding the group that says it leaves the list to say it", async ({
  page,
}) => {
  await page.setViewportSize(phone);
  await firstDay(page);
  const none = page.locator("hub-agents .list-none");
  await expect(none).toHaveCount(0);
  await page.locator('[data-testid="box-group"] .group-h').click();
  await expect(none).toHaveText("No agents running");
});

test("offline, New agent can't be pressed", async ({ page }) => {
  await page.setViewportSize(desk);
  await firstDay(page);
  await expect(newAgent(page)).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(newAgent(page)).toBeDisabled();
});

test("the empty pane says nothing before the list has arrived", async ({
  page,
}) => {
  await page.setViewportSize(desk);
  await firstDay(page);
  await page.evaluate(() => {
    const app = document.querySelector("hub-app") as unknown as {
      hub: { ready: boolean };
    };
    app.hub.ready = false;
  });
  await expect(page.locator(".desktop-empty")).toHaveText("");
});

test("with agents, the empty screen is as before", async ({ page }) => {
  await page.setViewportSize(desk);
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByText("Pick an agent")).toBeVisible();
  await expect(page.locator(".empty-first")).toHaveCount(0);
});

for (const [what, query, how] of [
  ["a hub with no box yet says how to begin", "", true],
  [
    "a hub without box support says only that no agent runs",
    "&scenario=box-old-hub",
    false,
  ],
] as const)
  test(what, async ({ page }) => {
    await page.setViewportSize(desk);
    await emptyHub(page, "up");
    await page.goto(`/?mock=1${query}`);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await expect(page.locator("hub-agents .list-none")).toBeVisible();
    await expect(page.getByText("Pick an agent")).toHaveCount(0);
    await expect(page.locator(".desktop-empty")).toHaveText("");
    await expect(page.locator(".list-how")).toHaveCount(how ? 1 : 0);
    // Making a box stays, last.
    if (how) {
      const line = (await page.locator(".list-how").boundingBox())!;
      const box = (await page
        .getByRole("button", { name: "New box" })
        .boundingBox())!;
      expect(box.y).toBeGreaterThan(line.y);
    }
  });

/** The mock hub's clock, which ages are told by. */
const hubNow = 1794016800000;
/** The mock's hub with no agents, and `local` in the state named. */
async function emptyHub(page: Page, state: "up" | "down", keep = false) {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        agents: keep ? json.agents : [],
        machines: json.machines.map((machine: { m: string }) =>
          machine.m === "local" ? { ...machine, state } : machine,
        ),
        history: keep
          ? json.history
          : [
              {
                m: "local",
                key: "codex/old",
                kind: "codex",
                term: "t1",
                title: "Fix the sendq retry",
                cwd: "~/s",
                firstSeenAt: hubNow - 4 * 86_400_000,
                lastSeenAt: hubNow - 3 * 86_400_000,
                live: false,
                open: false,
              },
              {
                m: "local",
                key: "claude/older",
                kind: "claude",
                term: "t2",
                label: "Docs site",
                cwd: "~/src/a-folder-with-a-very-long-name/and-another-below-it/site",
                firstSeenAt: hubNow - 9 * 86_400_000,
                lastSeenAt: hubNow - 8 * 86_400_000,
                live: false,
                open: false,
              },
            ],
      },
    });
  });
}

test("a machine that isn't there and lists nothing has no heading", async ({
  page,
}) => {
  await page.setViewportSize(phone);
  await emptyHub(page, "down");
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(
    page.locator('[data-testid="machine-heading"][data-machine="local"]'),
  ).toHaveCount(0);
  await expect(page.getByText(/unreachable|not connected/i)).toHaveCount(0);
  // It comes back with its heading once it's there.
  await page.evaluate(() => window.__mockHub!.setMachine("local", "up"));
  await expect(
    page.locator('[data-testid="machine-heading"][data-machine="local"]'),
  ).toBeVisible();
  await page.evaluate(() => window.__mockHub!.setMachine("local", "down"));
  await page.getByRole("button", { name: "Settings" }).click();
  // Nor in Settings, to someone who doesn't use herdr; other computers stay.
  await expect(
    page.locator(".setting-row").filter({ hasText: "devbox" }),
  ).toBeVisible();
  await expect(
    page.locator(".setting-row").filter({ hasText: "Local" }),
  ).toHaveCount(0);
  await expect(page.getByText(/⚠|Unreachable/)).toHaveCount(0);
});

test("a machine of another version keeps its heading, with no agents", async ({
  page,
}) => {
  await emptyHub(page, "up");
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.setMachine("local", "incompatible" as "down"),
  );
  await expect(
    page.locator('[data-testid="machine-heading"][data-machine="local"]'),
  ).toContainText("version doesn't match");
});

test("an empty host that can start no agent says so", async ({ page }) => {
  await page.setViewportSize(phone);
  await firstDay(page);
  await page.evaluate(() =>
    window.__mockHub!.upsert(
      [],
      [
        {
          box: "host",
          label: "Host",
          kind: "host",
          harnesses: [],
          phase: "running",
        },
      ],
    ),
  );
  await expect(page.locator("hub-agents .box-notice")).toHaveText(
    "Agents can't be started here.",
  );
  await expect(page.locator("hub-agents .list-none")).toBeVisible();
  await expect(page.locator(".list-how")).toHaveCount(0);
});

test("a machine that isn't there but has agents listed says so", async ({
  page,
}) => {
  await emptyHub(page, "down", true);
  await page.goto("/?mock=1");
  await expect(
    page.locator('[data-testid="machine-heading"][data-machine="local"]'),
  ).toContainText("not connected");
});

for (const [what, viewport] of [
  ["a desk", desk],
  ["a phone", phone],
] as const)
  test(`History starts at the top, in the list's rows, on ${what}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await emptyHub(page, "down");
    await page.goto("/history?mock=1&scenario=box-host");
    const rows = page.locator(".history-row");
    await expect(rows).toHaveCount(2);
    // This computer isn't named; nothing says an ended one is ended.
    await expect(rows.first()).toContainText("Fix the sendq retry");
    await expect(rows.first()).toContainText("~/s · 3d");
    await expect(rows.first()).not.toContainText(/Ended|Live|codex/);
    await expect(rows.first()).toHaveClass(/stale/);
    await expect(page.getByText("These can't be opened now.")).toBeVisible();
    const title = (await page
      .getByRole("heading", { name: "History" })
      .boundingBox())!;
    expect(title.y).toBeLessThan(60);
    const row = (await rows.first().boundingBox())!;
    if (viewport === phone) expect(row.width).toBeGreaterThan(phone.width - 40);
    else {
      expect(row.width).toBeGreaterThan(600);
      // The words keep to 736 px; the row under the pointer reaches 10 px past them.
      expect(row.width).toBeLessThanOrEqual(756);
    }
    // A long folder is cut before the age.
    const age = rows.nth(1).locator(".history-line > span").last();
    await expect(age).toBeInViewport({ ratio: 1 });
    await expect(age).toHaveText("8d");
    await rows.first().click();
    await expect(
      page.getByText("This conversation can't be opened now."),
    ).toBeVisible();
    // Nothing stands before the name in an old conversation's header, so no dot does.
    await expect(page.locator(".where")).toHaveText(/^\s*Terminal\s+· History/);
  });

for (const [what, viewport, touch] of [
  ["a desk", desk, false],
  ["a phone", phone, true],
] as const)
  test.describe(what, () => {
    test.use({ viewport, hasTouch: touch, isMobile: touch });
    test(`the cursor ${touch ? "leaves the field" : "stays in the field"} after Send on ${what}`, async ({
      page,
    }) => {
      await page.goto("/a/local/claude?mock=1");
      await expect(page.getByTestId("app-ready")).toBeVisible();
      const field = page.getByTestId("composer-input");
      await field.fill("first words");
      const send = page.getByTestId("composer-send");
      await (touch ? send.tap() : send.click());
      await expect(field).toHaveValue("");
      if (touch) await expect(field).not.toBeFocused();
      else {
        await expect(field).toBeFocused();
        await page.keyboard.type("and the next");
        await expect(field).toHaveValue("and the next");
      }
    });
  });

/** The list with its first agent changed. */
async function listOf(page: Page, change: object) {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const list = await response.json();
    Object.assign(list.agents[0], change);
    await route.fulfill({ response, json: list });
  });
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
}

for (const [completionSeq, words] of [
  [0, ""],
  [3, "No recent output"],
] as const)
  test(`a row with no output line, after ${completionSeq} results`, async ({
    page,
  }) => {
    await listOf(page, {
      label: "quiet",
      status: "working",
      line2: undefined,
      ask: undefined,
      completionSeq,
    });
    const row = page.getByTestId("agent-row").filter({ hasText: "quiet" });
    await expect(row.first()).toContainText("Working");
    await expect(row.getByText("No recent output")).toHaveCount(words ? 1 : 0);
  });

test("the width cuts a long name, and the marks after it stay", async ({
  page,
}) => {
  const label = `Fix the build ${"before the release ".repeat(4)}`.trim();
  await page.setViewportSize(phone);
  await listOf(page, { label, unreadChat: 2 });
  const name = page.locator(".row-name").filter({ hasText: label }).first();
  const cut = await name.evaluate((line) => {
    const text = line.querySelector("bdi")!;
    const badge = line.querySelector(".badge")!.getBoundingClientRect();
    return {
      name: text.scrollWidth - text.clientWidth,
      badge: badge.right - line.getBoundingClientRect().right,
      width: badge.width,
    };
  });
  expect(cut.name).toBeGreaterThan(0);
  expect(cut.badge).toBeLessThanOrEqual(0);
  expect(cut.width).toBeGreaterThanOrEqual(20);
});

test("“Needs you” is there only while something does", async ({ page }) => {
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const heading = page.getByTestId("needs-you").getByRole("heading");
  await expect(heading).toContainText("Needs you");
  await expect(heading).toHaveClass(/group-h--attention/);
  // Agents that ask for nothing: with none at all, the heading isn't there.
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        agents: json.agents.filter(
          (a: { status: string }) => a.status === "idle",
        ),
      },
    });
  });
  await page.reload();
  await expect(page.getByTestId("agent-row").first()).toBeVisible();
  await expect(heading).toHaveCount(0);
});

// A part that has nothing to say leaves no separator behind.
for (const url of [
  "/?mock=1&scenario=box-agent-outcome-unknown",
  "/?mock=1&scenario=box-agent-stopping",
  "/?mock=1&scenario=box-agent-working",
  "/?mock=1",
])
  test(`no row's line ends in a separator: ${url}`, async ({ page }) => {
    await page.goto(url);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const lines = page.getByTestId("agents-list").locator(".row-line2");
    await expect(lines.first()).toBeAttached();
    for (const line of await lines.allTextContents())
      expect(line.replace(/\s+/g, " ").trim()).not.toMatch(/^·|·$|· ·/);
  });

for (const [what, viewport] of [
  ["a desk", desk],
  ["a phone", phone],
] as const)
  test(`Settings' switches are small, in low rows, on ${what}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await page.goto("/settings?mock=1");
    // It opens at its top: the title isn't cut.
    const row = page.locator("label.setting-row", { hasText: "Finished" });
    await expect(
      page.getByRole("heading", { name: "Settings" }),
    ).toBeInViewport({ ratio: 1 });
    const box = row.getByRole("checkbox");
    await expect(box).toBeEnabled();
    const was = await box.isChecked();
    // The name is in the middle between the line above, the last row's, and its own.
    const middle = await row.evaluate((row) => {
      const above = row.previousElementSibling!.getBoundingClientRect().bottom;
      const own = row.getBoundingClientRect().bottom;
      const name = row.firstElementChild!.getBoundingClientRect();
      return [
        name.top + name.height / 2 - above,
        own - name.top - name.height / 2,
      ];
    });
    expect(Math.abs(middle[0]! - middle[1]!)).toBeLessThanOrEqual(1);
    const track = (await row.locator(".switch").boundingBox())!;
    expect([track.width, track.height]).toEqual([40, 24]);
    expect((await row.boundingBox())!.height).toBeLessThanOrEqual(46);
    const knob = () =>
      row
        .locator(".switch")
        .evaluate((e) => getComputedStyle(e, "::after").transform);
    const before = await knob();
    // The whole row is the switch.
    await row.getByText("Finished").click();
    await expect(box).toBeChecked({ checked: !was });
    await expect.poll(knob).not.toBe(before);
    await box.press("Space");
    await expect(box).toBeChecked({ checked: was });
    await expect(page.getByText("Make yourself at home")).toHaveCount(0);
  });

test("a conversation says its records in the reader's words", async ({
  page,
}) => {
  const notice = (i: number, code: string, target?: string) => ({
    id: `${i}:0`,
    kind: "notice",
    code,
    target,
    text: `the ${code} text`,
  });
  await page.route("**/fixtures/claude.json", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: {
        ...(await response.json()),
        events: [
          notice(0, "command-output"),
          notice(1, "summary"),
          notice(2, "background"),
          notice(3, "task-notification"),
          notice(4, "hook-prompt"),
          notice(5, "non-human-origin", "some-origin"),
          {
            id: "6:0",
            kind: "call",
            callId: "c1",
            tool: "exec",
            name: "Bash",
            title: "echo ok",
            command: { text: "echo ok" },
          },
          {
            id: "7:0",
            kind: "result",
            callId: "c1",
            status: "ok",
            lines: 1,
            text: "ok",
          },
        ],
      },
    });
  });
  await page.goto("/a/local/claude?mock=1");
  // A reply of one line is no count at its step's row.
  await expect(page.getByRole("button", { name: /^Bash/ })).not.toContainText(
    "line",
  );
  await expect(page.getByText("1 lines")).toHaveCount(0);
  const rows = page.locator("summary.step");
  for (const heading of [
    "Command output",
    "Summary of the conversation so far",
    "Background task",
    "Added by a hook",
    "Automatic message",
  ])
    await expect(rows.filter({ hasText: heading }).first()).toBeVisible();
  await expect(rows.filter({ hasText: "Background task" })).toHaveCount(2);
  await expect(page.getByText("System", { exact: true })).toHaveCount(0);
  // Folded; the raw origin is inside, not in the heading.
  await expect(page.getByText("the command-output text")).toBeHidden();
  const origin = rows.filter({ hasText: "Automatic message" });
  await expect(origin).not.toContainText("some-origin");
  await origin.click();
  await expect(page.getByText("some-origin")).toBeVisible();
});
