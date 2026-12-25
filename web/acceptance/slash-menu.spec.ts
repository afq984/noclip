import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// The menu that "/" opens (tasks/slash-menu.md), of the mock hub's list of commands.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const field = (page: Page) => page.getByTestId("composer-input");
const menu = (page: Page) => page.getByRole("listbox", { name: "Commands" });
const rows = (page: Page) => menu(page).getByRole("option");
const names = (page: Page) => rows(page).locator("b");
const marked = (page: Page) =>
  menu(page).getByRole("option", { selected: true }).locator("b");
const line = (page: Page) => page.locator("#composer-hint");
const chips = (page: Page) => page.getByTestId("file-chip");
const sent = (page: Page) =>
  page.evaluate(() =>
    window
      .__mockHub!.inspect()
      .sends.map((s) => s.request.payload as { text: string; blocks?: [] }),
  );

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
}
async function attach(page: Page) {
  await page
    .locator('[data-testid="attach"] + input[type=file]')
    .setInputFiles({
      name: "a.md",
      mimeType: "text/markdown",
      buffer: Buffer.from("# a\n"),
    });
  await expect(chips(page)).toContainText("a.md4 B");
}

test('"/" lists the commands, the user\'s own first, and letters filter them', async ({
  page,
}) => {
  await open(page);
  await expect(menu(page)).toHaveCount(0);
  await field(page).fill("/");
  await expect(menu(page).locator(".command-head")).toHaveText([
    "Your commands",
    "Claude Code",
  ]);
  await expect(names(page)).toHaveText([
    "/ship",
    "/web:check",
    "/tidy",
    "/compact",
    "/clear",
    "/context",
    "/loop",
    "/model",
    "/usage",
  ]);
  await expect(rows(page).filter({ hasText: "/clear" })).toContainText(
    "Start an empty conversation. This one is kept.",
  );
  await expect(rows(page).filter({ hasText: "/loop" })).toContainText(
    "/loop [interval] [prompt]",
  );
  await field(page).fill("/ne");
  await expect(menu(page).locator(".command-head")).toHaveCount(0);
  await expect(rows(page).first()).toContainText("/clear · also /new");
  for (const text of ["/nothing", "/loop 5m", "not /loop"]) {
    await field(page).fill(text);
    await expect(menu(page)).toHaveCount(0);
  }
});

test("the keys pick a command into the field, and send a name that's complete", async ({
  page,
}) => {
  await open(page);
  await field(page).pressSequentially("/");
  await expect(marked(page)).toHaveText("/ship");
  await field(page).press("ArrowUp");
  await expect(marked(page)).toHaveText("/usage");
  await field(page).press("ArrowDown");
  await field(page).press("ArrowDown");
  await expect(marked(page)).toHaveText("/web:check");
  await field(page).press("ArrowUp");
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("/ship ");
  await expect(menu(page)).toHaveCount(0);
  await expect(line(page)).toHaveText("[where] [when]");
  await field(page).pressSequentially("now");
  await expect(page.getByText("[where] [when]")).toHaveCount(0);
  expect(await sent(page)).toEqual([]);

  // Tab picks, and never sends, a complete name too.
  await field(page).fill("/tidy");
  await field(page).press("Tab");
  await expect(field(page)).toHaveValue("/tidy ");
  await expect(field(page)).toBeFocused();
  expect(await sent(page)).toEqual([]);

  await field(page).fill("/con");
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("/context ");
  await field(page).fill("/context");
  await expect(menu(page)).toBeVisible();
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("");
  await expect.poll(() => sent(page)).toMatchObject([{ text: "/context" }]);
});

test("Escape closes the menu until the field is begun anew", async ({
  page,
}) => {
  await open(page);
  await field(page).pressSequentially("/lo");
  await expect(menu(page)).toBeVisible();
  await field(page).press("Escape");
  await expect(menu(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("/lo");
  await field(page).press("o");
  await expect(field(page)).toHaveValue("/loo");
  await expect(menu(page)).toHaveCount(0);
  await field(page).fill("");
  await field(page).pressSequentially("/");
  await expect(menu(page)).toBeVisible();
  // A click beside it closes it too.
  await page.getByTestId("transcript").click();
  await expect(menu(page)).toHaveCount(0);
  await expect(field(page)).toHaveValue("/");
});

test.describe("on a phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("a tap picks and the keyboard stays, and Enter is a new line", async ({
    page,
  }) => {
    await open(page);
    await field(page).tap();
    await field(page).pressSequentially("/sh");
    await rows(page).first().tap();
    await expect(field(page)).toHaveValue("/ship ");
    await expect(field(page)).toBeFocused();
    await field(page).fill("/context");
    await expect(menu(page)).toBeVisible();
    await field(page).press("Enter");
    await expect(field(page)).toHaveValue("/context\n");
    await expect(menu(page)).toHaveCount(0);
    // About five rows show, and the rest scroll.
    await field(page).fill("/");
    const box = (await menu(page).boundingBox())!;
    expect(box.height).toBeLessThanOrEqual(0.36 * 844);
    await rows(page).last().scrollIntoViewIfNeeded();
    await expect(rows(page).last()).toBeInViewport();
  });
});

test("picking /model opens the picker at once", async ({ page }) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", { model: "Large 2.0" }),
  );
  await expect(page.getByTestId("model-button")).toBeVisible();
  await field(page).fill("/mod");
  await rows(page).first().click();
  await expect(page.getByRole("dialog", { name: "Model" })).toBeVisible();
  await expect(field(page)).toHaveValue("");
});

test("files go with a command of the user's own, and stay behind the harness's", async ({
  page,
}) => {
  await open(page);
  await attach(page);
  await field(page).fill("/compact");
  await field(page).press("Escape");
  await expect(line(page)).toHaveText("1 file stays for your next message");
  await page.getByTestId("composer-send").click();
  await expect.poll(() => sent(page)).toHaveLength(1);
  expect((await sent(page))[0]!.blocks).toBeUndefined();
  await expect(chips(page)).toHaveCount(1);

  await field(page).fill("/ship it");
  await expect(line(page)).not.toContainText("stays");
  await page.getByTestId("composer-send").click();
  await expect.poll(() => sent(page)).toHaveLength(2);
  expect((await sent(page))[1]!.blocks).toHaveLength(1);
  await expect(chips(page)).toHaveCount(0);
});

test("an open question keeps the menu closed, and a command of the user's own doesn't answer it", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await field(page).fill("/");
  await field(page).focus();
  await expect(menu(page)).toHaveCount(0);
  await field(page).fill("/ship it");
  await expect(line(page)).toHaveText("Goes in once the question is answered");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toContainText("/ship it");
  await expect(page.getByTestId("ask-card")).toBeVisible();
});

test("a hub that can't list them has no menu, and says nothing", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => {
    const app = document.querySelector("hub-app") as unknown as {
      hub: { askRequest: (m: { t: string }) => Promise<unknown> };
    };
    const ask = app.hub.askRequest.bind(app.hub);
    app.hub.askRequest = (m) =>
      m.t === "agent.commands"
        ? Promise.resolve({ t: "err", re: "x", code: "bad_request", msg: "" })
        : ask(m);
  });
  await field(page).fill("/");
  await expect(line(page)).toHaveCount(0);
  await expect(menu(page)).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveCount(0);
});

test("the user's own /clear is described as theirs, and isn't said to clear", async ({
  page,
}) => {
  await open(page, "/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await page.evaluate(() => {
    const app = document.querySelector("hub-app") as unknown as {
      hub: { askRequest: (m: { t: string }) => Promise<unknown> };
    };
    const ask = app.hub.askRequest.bind(app.hub);
    app.hub.askRequest = (m) =>
      m.t === "agent.commands"
        ? Promise.resolve({
            t: "ok",
            re: "x",
            commands: [
              { name: "clear", description: "Empty my list (user)", own: true },
            ],
          })
        : ask(m);
  });
  await field(page).fill("/cl");
  await expect(rows(page)).toHaveText([/^\s*\/clear\s+Empty my list\s*$/]);
  await field(page).fill("/clear");
  await expect(line(page)).toHaveText(
    "goes in at a safe point, without interrupting",
  );
});

test("in a box, /clear doesn't say that the conversation is kept", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await field(page).fill("/clear");
  await expect(rows(page).first().locator("small")).toHaveText(
    "Start an empty conversation.",
  );
});

test("what may follow a command is shown as the command has it", async ({
  page,
}) => {
  await open(page);
  await field(page).fill("/loop ");
  await expect(line(page)).toHaveText("[interval] [prompt]");
  expect(
    await line(page).evaluate(
      (el) => getComputedStyle(el, "::first-letter").textTransform,
    ),
  ).toBe("none");
});

for (const height of [844, 500])
  test(`a row cut in the middle says that there are more commands, in ${height} px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height });
    await open(page);
    // With two headings, and with none.
    for (const text of ["/", "/c"]) {
      await field(page).fill(text);
      await expect(rows(page).first()).toBeVisible();
      const cut = await menu(page).evaluate((el) => {
        const end = el.getBoundingClientRect().bottom - 1;
        return [...el.querySelectorAll(".command-row")]
          .map((row) => row.getBoundingClientRect())
          .filter((row) => row.top < end && row.bottom > end)
          .map((row) => (end - row.top) / row.height);
      });
      expect(cut).toHaveLength(1);
      expect(cut[0]).toBeGreaterThan(0.2);
      expect(cut[0]).toBeLessThan(0.8);
    }
  });

test("the marked row and the one under the mouse look different, and the text stands under the field's", async ({
  page,
}) => {
  await open(page);
  await field(page).fill("/");
  await rows(page).nth(2).hover();
  const ground = (row: number) =>
    rows(page)
      .nth(row)
      .evaluate((el) => {
        const style = getComputedStyle(el);
        return `${style.backgroundColor} ${style.outlineStyle}`;
      });
  const grounds = [await ground(0), await ground(1), await ground(2)];
  expect(new Set(grounds).size).toBe(3);
  const text = await names(page)
    .first()
    .evaluate((el) => el.getBoundingClientRect().left);
  const typed = await field(page).evaluate((el) => {
    const style = getComputedStyle(el);
    return (
      el.getBoundingClientRect().left +
      parseFloat(style.borderLeftWidth) +
      parseFloat(style.paddingLeft)
    );
  });
  expect(Math.abs(text - typed)).toBeLessThan(1);
});

test("with forced colours the marked row can be told apart", async ({
  page,
}) => {
  await page.emulateMedia({ forcedColors: "active" });
  await open(page);
  await field(page).fill("/");
  const outline = (row: number) =>
    rows(page)
      .nth(row)
      .evaluate((el) => getComputedStyle(el).outlineStyle);
  await expect(rows(page).first()).toBeVisible();
  expect(await outline(0)).toBe("solid");
  expect(await outline(1)).toBe("none");
});
