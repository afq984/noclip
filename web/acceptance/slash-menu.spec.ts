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
    // No row is marked, as no key would pick it.
    await expect(rows(page)).toHaveCount(1);
    await expect(
      menu(page).getByRole("option", { selected: true }),
    ).toHaveCount(0);
    await rows(page).first().tap();
    await expect(field(page)).toHaveValue("/ship ");
    await expect(field(page)).toBeFocused();
    await field(page).fill("/context");
    await expect(menu(page)).toBeVisible();
    // A tablet's keyboard has Escape.
    await field(page).press("Escape");
    await expect(menu(page)).toHaveCount(0);
    await field(page).press("Enter");
    await expect(field(page)).toHaveValue("/context\n");
    // About five rows show, and the rest scroll.
    await field(page).fill("");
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
  test(`a list that goes on fades out at its end, in ${height} px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height });
    await open(page);
    // With two headings, and with none.
    for (const text of ["/", "/c"]) {
      await field(page).fill(text);
      await expect(rows(page).first()).toBeVisible();
      await expect
        .poll(() =>
          menu(page).evaluate((el) => [
            el.scrollHeight > el.clientHeight,
            getComputedStyle(el, "::after").content,
          ]),
        )
        .toEqual([true, '""']);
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

/** From now the hub answers agent.commands with these lists, one for each time it's asked; an
 * answer to `held` waits for `answer()`. */
const lists = (
  page: Page,
  ...each: ({ commands: string[] } | { held: string[] })[]
) =>
  page.evaluate((each) => {
    const app = document.querySelector("hub-app") as unknown as {
      hub: { askRequest: (m: { t: string }) => Promise<unknown> };
    };
    const ask = app.hub.askRequest.bind(app.hub);
    let n = 0;
    app.hub.askRequest = (m) => {
      if (m.t !== "agent.commands") return ask(m);
      const next = each[Math.min(n++, each.length - 1)]!;
      const reply = (names: string[]) => ({
        t: "ok",
        re: "x",
        commands: names.map((name) => ({ name })),
      });
      if ("commands" in next) return Promise.resolve(reply(next.commands));
      return new Promise((resolve) =>
        Object.assign(window, { answer: () => resolve(reply(next.held)) }),
      );
    };
  }, each);
const many = Array.from(
  { length: 300 },
  (_, i) => `run-${String(i).padStart(3, "0")}`,
);
/** Whether the marked row is inside what the menu shows. */
const markInSight = (page: Page) =>
  menu(page).evaluate((menu) => {
    const at = menu.getBoundingClientRect(),
      row = menu
        .querySelector('[aria-selected="true"]')!
        .getBoundingClientRect();
    return row.top >= at.top - 1 && row.bottom <= at.bottom + 1;
  });

test('after Escape and a send, the next "/" opens the menu again', async ({
  page,
}) => {
  await open(page);
  await field(page).pressSequentially("/co");
  await field(page).press("Escape");
  await field(page).press("Control+Enter");
  await expect(field(page)).toHaveValue("");
  await field(page).pressSequentially("/");
  await expect(menu(page)).toBeVisible();
});

test("the mark stays in sight, and no key takes a row that isn't", async ({
  page,
}) => {
  await open(page);
  await lists(page, { commands: many });
  await field(page).pressSequentially("/");
  for (let i = 0; i < 30; i++) await field(page).press("ArrowDown");
  await expect(marked(page)).toHaveText("/run-030");
  expect(await markInSight(page)).toBe(true);
  // Typing on takes the mark back to the first row, and the menu with it.
  await field(page).pressSequentially("r");
  await expect(marked(page)).toHaveText("/run-000");
  expect(await markInSight(page)).toBe(true);
  // Scrolled away by hand, a key only brings it back.
  for (const key of ["Enter", "Tab"]) {
    await menu(page).evaluate((menu) => (menu.scrollTop = menu.scrollHeight));
    await field(page).press(key);
    await expect(field(page)).toHaveValue("/r");
    expect(await markInSight(page)).toBe(true);
  }
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("/run-000 ");
});

test("a mark doesn't outlast what was in the field as it was set", async ({
  page,
}) => {
  await open(page);
  await field(page).pressSequentially("/co");
  await field(page).press("ArrowDown");
  await expect(marked(page)).toHaveText("/context");
  await field(page).fill("");
  await field(page).pressSequentially("/co");
  await expect(marked(page)).toHaveText("/compact");
  // One row alone, so that the key moves nothing: the name is complete, and Enter sends it.
  await field(page).fill("/clear");
  await field(page).press("ArrowDown");
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("");
  await expect.poll(() => sent(page)).toMatchObject([{ text: "/clear" }]);
});

test("the mark stays on its command when a newer list arrives", async ({
  page,
}) => {
  await open(page);
  await lists(
    page,
    { commands: ["compact", "clear"] },
    { held: ["added", "compact", "clear"] },
  );
  await field(page).pressSequentially("/");
  await expect(names(page)).toHaveText(["/compact", "/clear"]);
  await field(page).fill("");
  await field(page).pressSequentially("/");
  await field(page).press("ArrowDown");
  await page.evaluate(() =>
    (window as unknown as { answer: () => void }).answer(),
  );
  await expect(names(page)).toHaveText(["/added", "/compact", "/clear"]);
  await expect(marked(page)).toHaveText("/clear");
  await field(page).press("Tab");
  await expect(field(page)).toHaveValue("/clear ");
});

test("the Enter that only ends a composed word picks nothing", async ({
  page,
}) => {
  await open(page);
  await field(page).pressSequentially("/co");
  // Safari: the composition has ended, and the key still says 229.
  await field(page).evaluate((field) =>
    field.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Enter", keyCode: 229 }),
    ),
  );
  await expect(field(page)).toHaveValue("/co");
  await expect(menu(page)).toBeVisible();
});

test("the menu's opening is said to a screen reader", async ({ page }) => {
  await open(page);
  await expect(field(page)).toHaveAttribute("aria-autocomplete", "list");
  const count = page.locator("[aria-live]").filter({ hasText: "command" });
  await field(page).pressSequentially("/co");
  await expect(count).toHaveText("3 commands");
  await field(page).pressSequentially("mp");
  await expect(count).toHaveText("1 command");
});

test("a name is taken into the field without its control characters", async ({
  page,
}) => {
  await open(page);
  await lists(page, { commands: ["sh\u0007ip", "two\nwords"] });
  await field(page).pressSequentially("/");
  await expect(names(page)).toHaveText(["/ship"]);
  await field(page).press("Tab");
  await expect(field(page)).toHaveValue("/ship ");
});

test("the harness's commands are headed by its name, or as built in", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", { harnessName: "" }),
  );
  await field(page).fill("/");
  await expect(menu(page).locator(".command-head")).toHaveText([
    "Your commands",
    "Built in",
  ]);
});

test("a command whose name has a space is picked and run as one, and a long name keeps both ends", async ({
  page,
}) => {
  const long = "claude_ai_Google_Drive:search_all_the_shared_folders (MCP)";
  await open(page);
  await lists(page, { commands: ["review:code (MCP)", long] });
  await field(page).fill("/");
  await expect(names(page)).toHaveText(["/review:code (MCP)", `/${long}`]);
  // The long one is read whole, and it's the middle of it that isn't drawn.
  await expect(
    menu(page).getByRole("option", { name: `/${long}`, exact: true }),
  ).toBeVisible();
  const ends = await rows(page)
    .nth(1)
    .evaluate((row) => {
      const [head, tail] = row.querySelectorAll<HTMLElement>("b > span");
      return {
        cut: head!.scrollWidth > head!.clientWidth,
        past:
          tail!.getBoundingClientRect().right -
          row.getBoundingClientRect().right,
        tail: tail!.textContent,
      };
    });
  expect(ends.cut).toBe(true);
  expect(ends.past).toBeLessThanOrEqual(0);
  expect(ends.tail).toContain("(MCP)");
  await rows(page).first().click();
  await expect(field(page)).toHaveValue("/review:code (MCP) ");
  await attach(page);
  await field(page).fill("/review:code (MCP) the last one");
  await expect(line(page)).toHaveText("1 file stays for your next message");
});

for (const [at, viewport, low] of [
  ["a desk", { width: 1106, height: 723 }, 32],
  ["a phone", { width: 390, height: 844 }, 48],
] as const)
  test.describe(at, () => {
    test.use({
      viewport,
      hasTouch: low === 48,
      isMobile: low === 48,
    });
    test(`the list fades out while there's more below, at ${at}`, async ({
      page,
    }) => {
      await open(page);
      await field(page).fill("/");
      await expect(menu(page)).toBeVisible();
      const fade = () =>
        menu(page).evaluate((el) => getComputedStyle(el, "::after").content);
      await expect.poll(fade).toBe('""');
      // Keys mark rows only where there are keys: the marked one stands clear of the fade.
      if (low === 32) {
        for (let i = 0; i < 6; i++) await field(page).press("ArrowDown");
        const clear = await menu(page).evaluate(
          (el) =>
            el.getBoundingClientRect().bottom -
            el.querySelector("[aria-selected=true]")!.getBoundingClientRect()
              .bottom,
        );
        expect(clear).toBeGreaterThanOrEqual(24);
      }
      await menu(page).evaluate((el) => (el.scrollTop = el.scrollHeight));
      await expect.poll(fade).toBe("none");
      // A command that says nothing of itself has one line: lower where no finger needs more.
      const height = async (name: string) =>
        (await rows(page).filter({ hasText: name }).boundingBox())!.height;
      expect(await height("/tidy")).toBe(low);
      expect(await height("/ship")).toBe(48);
      // One that fits whole fades nothing.
      await field(page).fill("/tid");
      await expect(rows(page)).toHaveCount(1);
      await expect.poll(fade).toBe("none");
    });
  });
