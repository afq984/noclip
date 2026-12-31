import { test, expect } from "../shared/browser-test.ts";
import type { Driver } from "../shared/protocol.ts";
import type { Page } from "@playwright/test";

// History reads local conversations from their files and opens Host agents directly.

const day = 86_400_000;
const now = 1794016800000;
const row = (more: object) => ({
  m: "local",
  kind: "claude",
  term: "t-old",
  firstSeenAt: now - 4 * day,
  lastSeenAt: now - 3 * day,
  live: false,
  open: true,
  ...more,
});

async function withHistory(page: Page, history: object[]) {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        agents: [],
        history,
      },
    });
  });
}
const files = () => [
  row({ key: "claude/fixture", title: "From a terminal", cwd: "~/s" }),
  row({
    m: "box:host",
    term: "a-1-stopped",
    key: "claude/a-1-stopped",
    title: "A host agent's",
    cwd: "~",
    lastSeenAt: now - 3 * day - 1,
  }),
];
const rows = (page: Page) => page.locator(".history-row");
/** The host agent is in the list of agents, so only a search shows its row. */
const openHistory = async (page: Page, search = "") => {
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  if (search) await page.getByRole("searchbox").fill(search);
  await expect(rows(page)).toHaveCount(search ? 2 : 1);
};

for (const [device, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("every row begins with its place, with the program at a desk", async ({
      page,
    }) => {
      await withHistory(page, files());
      await openHistory(page, "claude");
      const line = (n: number) => rows(page).nth(n).locator(".history-line");
      await expect(line(0)).toHaveText("Host · Claude Code · ~/s · 3d");
      await expect(line(1)).toHaveText(/^Host · Claude Code · ~\s·\s/);
      const program = line(0).getByText("Claude Code");
      if (viewport.width >= 900) await expect(program).toBeVisible();
      else await expect(program).toBeHidden();
      await expect(page.locator(".history-page")).not.toContainText(
        /box:|Local/,
      );
    });

    test("an old terminal conversation is only read only", async ({ page }) => {
      await withHistory(page, files());
      await openHistory(page);
      await rows(page).first().click();
      await expect(page.locator(".conv-header .meta")).toHaveText(
        /^\s*Terminal\s+· History\s*$/,
      );
      await expect(page.getByTestId("event").first()).toBeVisible();
      // Named as its row was, and with no screen: nothing runs there.
      await expect(page.locator(".conv-title .name")).toHaveText(
        "From a terminal",
      );
      await expect(page.locator(".away-note")).toHaveCount(0);
      await expect(page.getByText(/unreachable|connected/)).toHaveCount(0);
      await expect(page.getByText("Read only")).toBeVisible();
    });

    test("a host agent's row opens the agent, ready for a message", async ({
      page,
    }) => {
      await withHistory(page, files());
      await openHistory(page, "claude");
      await rows(page).nth(1).click();
      await expect(page).toHaveURL(/\/a\/box:host\/a-1-stopped/);
      await expect(page.locator("#composer-hint")).toHaveText(
        "Send resumes the agent",
      );
      await expect(page.locator(".conv-header .meta")).toContainText("Host");
      await expect(page.locator(".conv-header .meta")).not.toContainText(
        "box:",
      );
    });
  });

test("a stopped box's row says so, also with no agent of it listed", async ({
  page,
}) => {
  await withHistory(page, [
    row({ m: "box:b-shop", term: "a-gone", key: "claude/gone", title: "Gone" }),
  ]);
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  await expect(rows(page)).toHaveCount(1);
  await page.evaluate(() =>
    window.__mockHub!.upsert(
      [],
      [
        {
          box: "b-shop",
          label: "shop",
          harnesses: ["claude"],
          phase: "stopped",
        },
      ],
    ),
  );
  await expect(rows(page).locator(".history-line")).toContainText(
    "Box shop (Stopped)",
  );
});

test("what's in the list of agents is left out, but for a search", async ({
  page,
}) => {
  await withHistory(page, [
    ...files(),
    row({
      m: "box:host",
      term: "a-6-working",
      key: "claude/a-6-working",
      title: "At work now",
      live: true,
    }),
    // Running, and of no listed agent: nothing else shows it.
    row({ key: "claude/unlisted", term: "t-x", title: "Unlisted", live: true }),
  ]);
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  await expect(rows(page)).toHaveCount(2);
  await expect(page.locator(".history-rows")).not.toContainText("At work now");
  await expect(rows(page).filter({ hasText: "Unlisted" })).toContainText(
    "Running",
  );
  const search = page.getByRole("searchbox");
  await search.fill("work");
  await expect(rows(page)).toHaveText(/At work now.*· Working/s);
  // A listed agent that has stopped is found too, and isn't running.
  await search.fill("host agent");
  await expect(rows(page)).toHaveText(/A host agent's/);
  await expect(rows(page)).not.toContainText("Running");
  await search.fill("");
  await expect(rows(page)).toHaveCount(2);
});

test("History follows the agent's driver while the result stays open", async ({
  page,
}) => {
  await withHistory(page, []);
  await page.goto("/history?mock=1&scenario=box-agent-working");
  await page.getByRole("searchbox").fill("a-scenario");
  const line = rows(page).locator(".history-line");
  const words = {
    live: "Working",
    unconfirmed: "Unknown",
    starting: "Starting…",
    initializing: "Starting…",
    stopping: "Stopping…",
    failed: "Couldn't start",
    stopped: "Stopped",
  } satisfies Record<Driver["state"], string>;
  await expect(line).toBeVisible();
  for (const state of Object.keys(words) as Driver["state"][]) {
    await page.evaluate(
      (state) =>
        window.__mockHub!.boxScene("a-scenario", {
          status: state === "live" ? "working" : "unknown",
          driver: { state, run: "j-scenario" },
        }),
      state,
    );
    await expect(line).toContainText("· " + words[state]);
  }
});

test("History with nothing but listed agents says where they are", async ({
  page,
}) => {
  await withHistory(page, files().slice(1));
  await page.goto("/history?mock=1&scenario=box-host-mixed");
  await expect(
    page.getByRole("heading", { name: "No past conversations" }),
  ).toBeVisible();
  await expect(rows(page)).toHaveCount(0);
});

test("a host agent's conversation that's no longer listed still says Host", async ({
  page,
}) => {
  await withHistory(page, []);
  await page.goto("/c/box:host/claude%2Fgone?mock=1&scenario=box-host");
  await expect(page.locator(".conv-header .meta")).toContainText("Host");
  await expect(page.locator(".conv-header .meta")).not.toContainText("box:");
});

test("Settings offers the notification rules for agents on Host", async ({
  page,
}) => {
  await page.goto("/settings?mock=1&scenario=box-host");
  const settings = page.locator("hub-settings");
  const names = settings.locator(".set-group").first().locator(".setting-row");
  await expect(names).toHaveText([
    "Needs you",
    "Finished",
    "Show message text",
  ]);
});

test("an agent that ends while its conversation is open offers Agents and History", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.removeAgent("box:host", "a-2-idle"),
  );
  const pane = page.getByTestId("conversation");
  await expect(pane).toContainText("This agent isn't here any more.");
  await expect(pane.getByRole("button", { name: "Agents" })).toBeVisible();
  await expect(pane.getByRole("button", { name: "History" })).toBeVisible();
  await expect(pane.locator(".spinner")).toHaveCount(0);
});

test.describe("a box conversation in History on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  for (const stopped of [false, true]) {
    test(
      stopped
        ? "a removed agent of a stopped box offers Start"
        : "a listed agent can be found and resumed",
      async ({ page }) => {
        await withHistory(page, files().slice(0, 1));
        await page.goto(
          "/?mock=1&scenario=box-agent-ended" + (stopped ? "-stopped-box" : ""),
        );
        await expect(page.getByTestId("app-ready")).toBeAttached();
        await page.evaluate((stopped) => {
          const mock = window.__mockHub!;
          mock.upsert(
            [],
            [
              {
                box: "b-scenario",
                label: "work",
                harnesses: ["claude"],
                phase: stopped ? "stopped" : "running",
              },
            ],
          );
          mock.boxScene("a-scenario", {
            name: "Review the checkout",
            cwd: stopped ? "shop" + "/checkout".repeat(12) : "shop",
            ...(stopped ? { removed: true } : {}),
            since: 1794016800000 - 86400000,
          });
          if (stopped) mock.holdPageReplies("conv.page", true);
          else
            mock.appendEvents("box:b-scenario", "claude/a-scenario", [
              {
                id: "1:0",
                kind: "user",
                source: "prompt",
                text: "Check the totals on the checkout page.",
              },
              {
                id: "2:0",
                kind: "text",
                text: "The order total includes shipping. Both checkout tests passed.",
              },
            ]);
        }, stopped);
        await page
          .getByRole("button", { name: "History", exact: true })
          .click();
        const past = rows(page).filter({ hasText: "Review the checkout" });
        if (!stopped) {
          await expect(rows(page)).toHaveCount(1);
          await expect(past).toHaveCount(0);
          await page.getByRole("searchbox").fill("checkout");
        }
        const box = "Box work";
        await expect(past).toContainText(
          `${stopped ? "Box work (Stopped)" : "Box work"} · Claude Code · ~/shop`,
        );
        if (stopped) {
          const folder = past.locator(".history-folder");
          expect(
            await folder.evaluate((el) => el.scrollWidth > el.clientWidth),
          ).toBe(true);
          // The start is what's cut: the folder's own name, at the path's end, stays in sight.
          expect(
            await folder.evaluate((el) => {
              const text = el.querySelector("bdi")!;
              const node = [...text.childNodes].find(
                (n) => n.nodeType === Node.TEXT_NODE && n.textContent,
              )!;
              const range = document.createRange();
              const length = node.textContent!.length;
              range.setStart(node, length - 4);
              range.setEnd(node, length);
              const end = range.getBoundingClientRect();
              const seen = el.getBoundingClientRect();
              return end.left >= seen.left && end.right <= seen.right + 1;
            }),
          ).toBe(true);
          const state = past.getByText("(Stopped)", { exact: true });
          await expect(state).toBeInViewport({ ratio: 1 });
        }
        await past.click();
        await expect(page).toHaveURL(/\/a\/box:b-scenario\/a-scenario/);
        if (stopped) {
          // The box reader can't answer until the box starts.
          await page.evaluate(() => {
            const hub = (document.querySelector("hub-app") as any).hub;
            hub.receive({
              t: "err",
              re: hub.opened.id,
              code: "box_unavailable",
              msg: "box_unavailable",
            });
          });
          await expect(page.getByTestId("transcript")).toContainText(
            "Start the box to read it.",
          );
          await expect(
            page.getByRole("button", { name: "Start box…" }),
          ).toBeVisible();
        } else {
          await expect(page.getByTestId("transcript")).toContainText(
            "Both checkout tests passed.",
          );
          await expect(page.locator("#composer-hint")).toContainText(
            "Send resumes the agent",
          );
        }
        await expect(page.locator(".conv-header .meta")).toContainText(box);
        if (!stopped) {
          await page.getByTestId("composer-input").fill("Check discounts too.");
          await page.getByTestId("composer-send").click();
          await expect(
            page
              .locator(".msg-user:not(.pending)")
              .filter({ hasText: "Check discounts too." }),
          ).toHaveCount(1);
        }
      },
    );
  }
});
