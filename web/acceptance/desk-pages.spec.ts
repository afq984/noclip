import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "../shared/browser-test.ts";

// Settings and History stand beside the list at a desk, in the conversation's place, and are a
// whole screen on a phone (ux.md §4.2).
const desk = { viewport: { width: 1106, height: 723 } };
const phone = { viewport: { width: 390, height: 844 }, hasTouch: true };
const agent = "/a/box:host/a-2-idle?mock=1&scenario=host-long";
const list = (page: Page) => page.getByTestId("agents-list");
const button = (page: Page, name: string) =>
  list(page).getByRole("button", { name, exact: true });
const region = (page: Page, name: string) =>
  page.getByRole("region", { name, exact: true });
const path = (page: Page) => new URL(page.url()).pathname;

for (const [name, how] of ["Settings", "History"].flatMap((name) =>
  ["Escape", "the button", "the list's button", "Back"].map((how) => [
    name,
    how,
  ]),
) as [string, string][])
  test(`${how} leaves ${name} for the same place and draft`, async ({
    newPage,
  }) => {
    const page = await newPage(desk);
    await page.goto(agent);
    const log = page.getByTestId("transcript");
    await expect(log.locator(".virtual-turn").first()).toBeVisible();
    const field = page.getByTestId("composer-input");
    await field.fill("half a thought");
    const top = () => log.evaluate((el) => el.scrollTop);
    await log.hover();
    await expect
      .poll(async () => {
        await page.mouse.wheel(0, -500);
        return page.getByTestId("jump-latest").count();
      })
      .toBe(1);
    // Until it has come to rest.
    let was = -1;
    await expect
      .poll(async () => {
        const [before, now] = [was, await top()];
        was = now;
        return now === before;
      })
      .toBe(true);
    await button(page, name).click();
    await expect(region(page, name)).toBeVisible();
    await expect(list(page)).toBeVisible();
    await expect(button(page, name)).toHaveAttribute("aria-current", "page");
    if (how === "Escape") await page.keyboard.press("Escape");
    else if (how === "the button")
      await page
        .getByRole("button", { name: `Close ${name.toLowerCase()}` })
        .click();
    else if (how === "Back") await page.goBack();
    else await button(page, name).click();
    await expect(region(page, name)).toHaveCount(0);
    expect(path(page)).toBe("/a/box:host/a-2-idle");
    await expect(field).toHaveValue("half a thought");
    await expect
      .poll(async () => Math.abs((await top()) - was))
      .toBeLessThan(3);
  });

test("Settings and History take each other's place, and never stack", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await page.goto(agent);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await button(page, "Settings").click();
  await button(page, "History").click();
  await expect(region(page, "History")).toBeVisible();
  await expect(region(page, "Settings")).toHaveCount(0);
  await button(page, "Settings").click();
  await expect(region(page, "History")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("composer-input")).toBeVisible();
  // An agent chosen from the list takes the place of Settings, too.
  await button(page, "Settings").click();
  await list(page)
    .locator('.machine-groups [data-agent="box:host/a-6-working"]')
    .click();
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "box:host/a-6-working",
  );
  await page.goBack();
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "box:host/a-2-idle",
  );
});

test("a click on an agent leaves History, and Back returns to its place", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await page.route("**/fixtures/agents.json", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    const now = 1794016800000;
    const history = Array.from({ length: 24 }, (_, i) => ({
      m: "local",
      kind: "claude",
      key: `claude/h${i}`,
      term: `t-h${i}`,
      title: `Conversation ${i + 1}`,
      cwd: "~/src",
      firstSeenAt: now - (i + 2) * 3_600_000,
      lastSeenAt: now - (i + 1) * 3_600_000,
      live: false,
      open: true,
    }));
    await route.fulfill({ response, json: { ...json, history } });
  });
  await page.goto(agent);
  await button(page, "History").click();
  const rows = page.locator(".history-row");
  await expect(rows).toHaveCount(24);
  await rows.last().scrollIntoViewIfNeeded();
  const top = () => page.locator(".page-scroll").evaluate((el) => el.scrollTop);
  await expect.poll(top).toBeGreaterThan(100);
  const was = await top();
  await list(page)
    .locator('.machine-groups [data-agent="box:host/a-6-working"]')
    .click();
  await expect(region(page, "History")).toHaveCount(0);
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "box:host/a-6-working",
  );
  await page.goBack();
  await expect(rows).toHaveCount(24);
  await expect.poll(top).toBe(was);
});

test("opened by its address, a page is left for the list", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await page.goto("/settings?mock=1&scenario=box-host-mixed");
  await expect(region(page, "Settings")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(
    page.getByRole("heading", { name: "Pick an agent" }),
  ).toBeVisible();
  expect(path(page)).toBe("/");
});

test("Escape closes what lies on top first", async ({ newPage }) => {
  const page = await newPage(desk);
  await page.goto(agent);
  await button(page, "Settings").click();
  await page.getByRole("button", { name: "Connection details" }).click();
  const sheet = page.getByRole("dialog", { name: "Connection details" });
  await expect(sheet).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await expect(region(page, "Settings")).toBeVisible();
  await button(page, "History").click();
  // At a desk the cursor is in the search from the start; its words go first.
  const search = page.getByRole("searchbox");
  await expect(search).toBeFocused();
  await page.keyboard.type("docs");
  await page.keyboard.press("Escape");
  await expect(search).toHaveValue("");
  await expect(region(page, "History")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(region(page, "History")).toHaveCount(0);
  // The focus is back where History was opened.
  await expect(button(page, "History")).toBeFocused();
});

test("on a phone each is a whole screen with a way back", async ({
  newPage,
}) => {
  const page = await newPage(phone);
  await page.goto("/?mock=1");
  for (const name of ["Settings", "History"]) {
    await button(page, name).tap();
    await expect(region(page, name)).toBeVisible();
    await expect(list(page)).toBeHidden();
    expect((await region(page, name).boundingBox())!.width).toBe(390);
    await page
      .getByRole("button", { name: `Close ${name.toLowerCase()}` })
      .tap();
    await expect(list(page)).toBeVisible();
    expect(path(page)).toBe("/");
  }
});

for (const over of ["/a/box:host/a-2-idle", "/history"])
  test(`the × of New agent leads back to ${over}`, async ({ newPage }) => {
    const page = await newPage(desk);
    await page.goto(`${over}?mock=1&scenario=box-host-mixed`);
    await expect(list(page)).toBeVisible();
    const open = list(page).getByRole("button", {
      name: "New agent",
      exact: true,
    });
    await open.click();
    // Pressed again on it, it's still one step away.
    await open.click();
    const close = page.getByRole("button", { name: "Close new agent" });
    await expect(close).toBeInViewport({ ratio: 1 });
    await close.click();
    await expect(page.getByTestId("new-agent")).toHaveCount(0);
    expect(path(page)).toBe(over);
  });

test("the × of New agent opened by its address leads to the list, and a phone has Back alone", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await page.goto("/new?mock=1&scenario=boxes");
  const close = page.getByRole("button", { name: "Close new agent" });
  await close.click();
  await expect(page.getByTestId("new-agent")).toHaveCount(0);
  expect(path(page)).toBe("/");
  const small = await newPage(phone);
  await small.goto("/new?mock=1&scenario=boxes");
  await expect(
    small.getByRole("button", { name: "Back to Agents" }),
  ).toBeInViewport({ ratio: 1 });
  await expect(
    small.getByRole("button", { name: "Close new agent" }),
  ).toHaveCount(0);
});

test("two presses at once on Close go back one screen", async ({ newPage }) => {
  const page = await newPage(desk);
  await page.goto("/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await expect(list(page)).toBeVisible();
  await page
    .locator('.machine-groups [data-agent="box:host/a-2-idle"]')
    .click();
  for (const round of [1, 2]) {
    await button(page, "History").click();
    await expect(region(page, "History"), `round ${round}`).toBeVisible();
    await page.evaluate(() => {
      const close = document.querySelector<HTMLElement>(".page-close")!;
      close.click();
      close.click();
    });
    await expect(region(page, "History")).toHaveCount(0);
    // A second step back would come a moment later.
    await page.waitForTimeout(300);
    expect(path(page)).toBe("/a/box:host/a-2-idle");
  }
});

test("Escape closes New agent and keeps what was typed, a sheet first", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(list(page)).toBeVisible();
  const open = list(page).getByRole("button", {
    name: "New agent",
    exact: true,
  });
  const screen = page.getByTestId("new-agent");
  const field = screen.getByRole("textbox", { name: "Message" });
  await open.click();
  await field.fill("Fix the links");
  await screen.getByRole("button", { name: "Another folder…" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(field).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(screen).toHaveCount(0);
  expect(path(page)).toBe("/a/box:host/a-2-idle");
  await open.click();
  await expect(field).toHaveValue("Fix the links");
});

test("New agent has its back arrow where other pages do, and one left edge", async ({
  newPage,
}) => {
  // As a phone does, its scroll bars take no room.
  const page = await newPage({ ...phone, isMobile: true });
  /** Where the words or the mark of the first such element on screen start. */
  const left = async (selector: string) =>
    Math.round(
      (await page.locator(`${selector} >> visible=true`).first().boundingBox())!
        .x,
    );
  await page.goto("/settings?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const back = await left(".page > .pane-header .icon-btn");
  await page.goto("/new?mock=1&scenario=box-running");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  expect(await left(".new-agent > .pane-header .icon-btn")).toBe(back);
  // "Where" is inside its heading's padding.
  const where = await page.locator("#where").evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return Math.round(range.getClientRects()[0]!.left);
  });
  expect(await left(".new-agent .place > svg")).toBe(where);
  // "Choose where it should run.", with no mark before it.
  expect(await left(".host-note > span:not([data-unsaid])")).toBe(where);
  // So does what's typed.
  const typed = await page
    .locator(".new-composer textarea")
    .evaluate((field) => {
      const { paddingLeft, borderLeftWidth } = getComputedStyle(field);
      return Math.round(
        field.getBoundingClientRect().left +
          parseFloat(paddingLeft) +
          parseFloat(borderLeftWidth),
      );
    });
  expect(typed).toBe(where);
});

test("New agent keeps no empty room under it above a keyboard on the screen", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 820 });
  await page.goto("/new?mock=1&scenario=box-host-mixed");
  const pane = page.locator(".new-agent");
  await expect(pane).not.toHaveCSS("padding-bottom", "0px");
  // As keyboard.ts says what the keyboard leaves.
  await page.evaluate(() =>
    document.documentElement.style.setProperty("--app-height", "420px"),
  );
  await expect(pane).toHaveCSS("padding-bottom", "0px");
});
