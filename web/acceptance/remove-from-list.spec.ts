import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// An ended agent that the user took off the list: History has it, and its page is as it was.

const now = 1794016800000;
const rows = (page: Page) => page.locator("hub-agents [data-agent]");
const shown = (page: Page, term: string) =>
  page.locator(`hub-agents [data-agent="box:host/${term}"]`);
const more = (page: Page) =>
  page.getByRole("button", { name: "More", exact: true });
const menu = (page: Page) => page.getByRole("dialog", { name: "Conversation" });
const remove = (page: Page) =>
  menu(page).getByRole("button", { name: "Remove from list" });
const putBack = (page: Page) =>
  menu(page).getByRole("button", { name: "Put back in list" });
/** Every request the app has made to take an agent off or put it back. */
const asked = (page: Page) =>
  page.evaluate(() => (window as unknown as { asked: object[] }).asked);
const record = (page: Page) =>
  page.evaluate(() => {
    const asked: object[] = [];
    Object.assign(window, { asked });
    const model = document.querySelector("hub-agents")!.model;
    const ask = model.askRequest.bind(model);
    model.askRequest = (message) => {
      if (message.t === "agent.remove") asked.push(message);
      return ask(message);
    };
  });
const takeOff = (page: Page, term: string) =>
  page.evaluate(
    (term) => window.__mockHub!.boxScene(term, { removed: true }),
    term,
  );
async function go(page: Page, at = "/?mock=1&scenario=box-host-mixed") {
  // The hub gives each removed agent a row of History.
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        history: ["a-1-stopped", "a-2-idle", "a-3-failed"].map((term) => ({
          m: "box:host",
          term,
          key: `claude/${term}`,
          kind: "claude",
          label: term,
          firstSeenAt: now - 2000,
          lastSeenAt: now - 1000,
          live: false,
          open: true,
        })),
      },
    });
  });
  await page.goto(at);
  await expect(page.getByTestId("app-ready")).toBeAttached();
}

test("it leaves the list, its counts and Needs you", async ({ page }) => {
  await go(page);
  const fold = page.getByRole("button", { name: /^Stopped · / }),
    needs = page.getByRole("button", { name: /a-5-unknown/ }).first();
  await expect(fold).toHaveText("Stopped · 2");
  await expect(needs).toBeVisible();
  const before = await rows(page).count();
  await takeOff(page, "a-5-unknown");
  await expect(page.locator("hub-agents")).not.toContainText("a-5-unknown");
  await takeOff(page, "a-1-stopped");
  await expect(fold).toHaveText("Stopped · 1");
  await takeOff(page, "a-3-failed");
  await expect(shown(page, "a-3-failed")).toHaveCount(0);
  expect(await rows(page).count()).toBeLessThan(before);
});

test("History has it, and a press there opens its page as it was", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await go(page);
  const history = page.getByRole("button", { name: "History", exact: true }),
    past = page.locator(".history-row");
  // While it's in the list, History doesn't repeat it.
  await history.click();
  await expect(page.locator("#history-search")).toBeVisible();
  await expect(past).toHaveCount(0);
  await takeOff(page, "a-3-failed");
  await expect(past).toHaveText(/a-3-failed/);
  await past.click();
  await expect(page).toHaveURL(/\/a\/box:host\/a-3-failed/);
  await expect(page.getByTestId("conversation")).toContainText("a-3-failed");
  await expect(shown(page, "a-3-failed")).toHaveCount(0);
});

test("with every agent taken off, the list says that none runs", async ({
  page,
}) => {
  await go(page);
  await page.evaluate(() => {
    const model = document.querySelector("hub-agents")!.model;
    for (const a of model.agents)
      if (a.box) window.__mockHub!.boxScene(a.term, { removed: true });
  });
  await expect(page.locator("hub-agents [data-agent^='box:']")).toHaveCount(0);
});

const stopped = "/a/box:host/a-1-stopped?mock=1&scenario=box-host-mixed";

test("⋯ takes a stopped agent off at one press and closes its page; Put back returns it", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await go(page, stopped);
  await record(page);
  await more(page).click();
  await expect(menu(page)).toContainText("It stays in History.");
  await expect(menu(page)).not.toContainText("Stop agent…");
  await remove(page).click();
  await expect(page).toHaveURL(/\/$|\/\?/);
  await expect(menu(page)).toHaveCount(0);
  await expect(shown(page, "a-1-stopped")).toHaveCount(0);
  expect(await asked(page)).toEqual([
    expect.objectContaining({
      box: { box: "host", agent: "a-1-stopped" },
      run: expect.stringMatching(/./),
      removed: true,
    }),
  ]);
  await page.getByRole("button", { name: "History", exact: true }).click();
  await page.locator(".history-row", { hasText: "a-1-stopped" }).click();
  await more(page).click();
  await expect(menu(page)).not.toContainText("It stays in History.");
  await expect(remove(page)).toHaveCount(0);
  await putBack(page).click();
  await expect(menu(page)).toHaveCount(0);
  // The page stays, and the list has it again.
  await expect(page).toHaveURL(/a-1-stopped/);
  await more(page).click();
  await expect(remove(page)).toBeVisible();
  await expect(shown(page, "a-1-stopped")).toBeVisible();
});

test("on a phone one is back at the list", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await go(page, stopped);
  await more(page).click();
  await remove(page).click();
  await expect(page.getByTestId("agents-list")).toBeVisible();
  await expect(shown(page, "a-1-stopped")).toHaveCount(0);
});

test("it isn't offered of one that runs, that left a command running, or by a hub without it", async ({
  page,
}) => {
  await go(page, "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  const offered = async (term: string) => {
    if (await menu(page).count()) await page.keyboard.press("Escape");
    await page.evaluate(
      (term) =>
        document
          .querySelector("hub-agents")!
          .model.navigate(`/a/box:host/${term}`),
      term,
    );
    await more(page).click();
    await expect(menu(page)).toBeVisible();
    return remove(page).count();
  };
  expect(await offered("a-2-idle")).toBe(0);
  expect(await offered("a-3-failed")).toBe(1);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-1-stopped", {
      left: {
        commands: [
          { run: "j-old", pid: 7, start: 1, since: 1, command: "sleep 9" },
        ],
      },
    }),
  );
  expect(await offered("a-1-stopped")).toBe(0);
  await page.keyboard.press("Escape");
  await page.evaluate(() => {
    window.__mockHub!.offerRemove(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
  await expect
    .poll(() =>
      page.evaluate(
        () => !document.querySelector("hub-agents")!.model.boxSupport?.remove,
      ),
    )
    .toBe(true);
  expect(await offered("a-3-failed")).toBe(0);
});

test("offline it's off; a refusal is said, but not one because it runs again", async ({
  page,
}) => {
  await go(page, stopped);
  await more(page).click();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(remove(page)).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(remove(page)).toBeEnabled();
  // It was resumed elsewhere, and this page hasn't heard yet: of the first press only.
  await page.evaluate(() => {
    const model = document.querySelector("hub-agents")!.model;
    const ask = model.askRequest.bind(model);
    model.askRequest = (message) => {
      if (message.t !== "agent.remove") return ask(message);
      model.askRequest = ask;
      return ask({ ...message, run: "j-older" });
    };
  });
  await remove(page).click();
  await expect(menu(page)).toHaveCount(0);
  await expect(page).toHaveURL(/a-1-stopped/);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await more(page).click();
  await page.evaluate(() => window.__mockHub!.failNextBox("box_unavailable"));
  await remove(page).click();
  await expect(page.getByRole("alert")).toContainText(
    "Couldn't remove it. The hub's log says why.",
  );
  await expect(page).toHaveURL(/a-1-stopped/);
});

test("a failed start keeps its message and files, and Start again takes them along", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await go(page, "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  const field = page.getByTestId("composer-input");
  await expect(field).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.boxScene("a-2-idle", {
      driver: { state: "starting", run: "j-scenario" },
    });
    window.__mockHub!.holdSendRequests(true);
  });
  await page
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles({
      name: "a.md",
      mimeType: "text/markdown",
      buffer: Buffer.from("# Notes\n"),
    });
  await expect(page.getByTestId("file-chip")).toContainText("8 B");
  await field.fill("Read this.");
  await page.getByTestId("composer-send").click();
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", {
      driver: { state: "failed", run: "j-scenario", reason: "init_failed" },
    }),
  );
  await more(page).click();
  await remove(page).click();
  await expect(shown(page, "a-2-idle")).toHaveCount(0);
  await page.getByRole("button", { name: "History", exact: true }).click();
  const past = page.locator(".history-row", { hasText: "a-2-idle" });
  await expect(past).toContainText("Couldn't start");
  await past.click();
  await expect(page.getByTestId("conversation")).toContainText("Read this.");
  await page.getByRole("button", { name: "Start again…" }).click();
  const form = page.getByTestId("new-agent");
  await expect(form.locator("textarea")).toHaveValue("Read this.");
  await expect(form.getByTestId("file-chip")).toContainText("a.md");
});

for (const width of [390, 1280])
  test(`at ${width} px the note stands under the row's words`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 800 });
    await go(page, "/a/box:host/a-1-stopped?mock=1&scenario=box-host-mixed");
    await more(page).click();
    const left = (node: Element) => {
      const words = [...node.childNodes].find(
        (child) => child.nodeType === 3 && child.textContent!.trim(),
      )!;
      const range = document.createRange();
      range.setStart(words, words.textContent!.search(/\S/));
      range.setEnd(words, words.textContent!.length);
      return range.getBoundingClientRect().left;
    };
    const row = await remove(page).evaluate(left);
    const note = await menu(page)
      .getByText("It stays in History.")
      .evaluate(left);
    expect(note).toBeCloseTo(row, 0);
  });

test("History names a box's agent by its box and its folder from home", async ({
  page,
}) => {
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({
      response,
      json: {
        ...json,
        history: [
          {
            m: "box:b-scenario",
            term: "a-scenario",
            key: "claude/a-scenario",
            kind: "claude",
            label: "boxed",
            cwd: "shop",
            firstSeenAt: now - 2000,
            lastSeenAt: now - 600_000,
            live: false,
            open: true,
          },
        ],
      },
    });
  });
  await page.goto("/?mock=1&scenario=box-agent-working");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await takeOff(page, "a-scenario");
  await page.getByRole("button", { name: "History", exact: true }).click();
  await expect(
    page.locator(".history-row", { hasText: "boxed" }).locator(".history-line"),
  ).toContainText(/Box \S+ · ~\/shop\s·/);
});
