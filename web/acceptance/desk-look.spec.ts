import { previewID } from "../shared/mock-boxes.ts";
import { expect, test } from "../shared/browser-test.ts";
import type { Locator, Page } from "../shared/browser-test.ts";

// How the app looks at the owner's desk: a window of 1106 x 723 at 150 %, with scroll bars that
// take room. Headless Chromium hides them unless it's told not to.
test.use({
  launchOptions: {
    chromiumSandbox: false,
    executablePath: process.env.NOCLIP_CHROMIUM_BIN!,
    ignoreDefaultArgs: ["--hide-scrollbars"],
  },
});
const desk = {
  viewport: { width: 1106, height: 723 },
  deviceScaleFactor: 1.5,
};
const row = (page: Page, id: string) =>
  page.locator(`.machine-groups [data-agent="${id}"]`);
async function open(page: Page, query: string) {
  await page.goto(`/?mock=1${query}`);
  await expect(page.getByTestId("app-ready")).toBeAttached();
}
/** What can be scrolled sideways, and the page itself where it scrolls at all. */
const loose = (page: Page) =>
  page.evaluate(() =>
    [document.documentElement, ...document.querySelectorAll("body *")]
      .filter((e) => {
        const sideways = /auto|scroll/.test(getComputedStyle(e).overflowX);
        if (e === document.documentElement)
          return (
            e.scrollWidth > e.clientWidth || e.scrollHeight > e.clientHeight
          );
        return sideways && e.scrollWidth > e.clientWidth;
      })
      .map((e) => `${e.tagName}.${e.className}`),
  );
const middle = async (part: Locator) => {
  const box = (await part.boundingBox())!;
  return box.y + box.height / 2;
};
/** The painted colour over the sidebar's, as one step of grey from 0 to 255. */
const shade = (part: Locator) =>
  part.evaluate((el) => {
    const context = Object.assign(document.createElement("canvas"), {
      width: 1,
      height: 1,
    }).getContext("2d")!;
    const list = document.querySelector("[data-testid=agents-list]")!;
    for (const from of [list, el]) {
      context.fillStyle = getComputedStyle(from).backgroundColor;
      context.fillRect(0, 0, 1, 1);
    }
    return context.getImageData(0, 0, 1, 1).data[1]!;
  });

for (const query of ["", "&scenario=boxes"])
  test(`nothing scrolls sideways, nor the page itself (${query || "empty list"})`, async ({
    newPage,
  }) => {
    const page = await newPage(desk);
    await open(page, query);
    expect(await loose(page)).toEqual([]);
    if (!query) await open(page, "&scenario=box-host-mixed");
    await page.locator(".machine-groups [data-agent]").first().click();
    await expect(page.locator(".composer")).toBeVisible();
    expect(await loose(page)).toEqual([]);
    if (query) return;
    // The longest word for the connection fits beside the buttons, too.
    await page.evaluate(() => window.__mockHub!.online(false));
    await expect(page.locator(".health")).toBeVisible();
    expect(await loose(page)).toEqual([]);
  });

test("the scroll bar is thin and moves no row off its place", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await open(page, "&scenario=boxes");
  const { bar, left, right } = await page
    .locator(".list-scroll")
    .evaluate((list) => {
      const outer = list.getBoundingClientRect();
      const inner = list.querySelector(".row")!.getBoundingClientRect();
      return {
        bar: (list as HTMLElement).offsetWidth - list.clientWidth,
        left: inner.left - outer.left,
        right: outer.right - inner.right,
      };
    });
  // One gutter on each side.
  expect(bar).toBeLessThanOrEqual(20);
  expect([left, right]).toEqual([10, 10]);
});

test("in the headings the marks, words and buttons stand on one line", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await open(page, "&scenario=boxes");
  for (const head of await page.locator(".box-head").all()) {
    const word = await middle(head.locator(".box-name"));
    for (const part of [
      head.locator(".group-h > svg"),
      head.locator(".chev"),
      ...(await head.locator(".icon-btn svg").all()),
    ])
      expect(Math.abs((await middle(part)) - word)).toBeLessThanOrEqual(1);
  }
  const buttons = await page.locator(".pane-header .icon-btn").all();
  expect(buttons.length).toBe(4);
  const line = await middle(buttons[0]!);
  for (const button of buttons)
    expect(Math.abs((await middle(button)) - line)).toBeLessThanOrEqual(1);
  // In a list this narrow the word on the connection stands under the title, not among them.
  const title = (await page.locator(".pane-header h1").boundingBox())!;
  const word = (await page.locator(".pane-header .health").boundingBox())!;
  expect(word.y + word.height).toBeGreaterThan(title.y + title.height);
});

for (const colorScheme of ["light", "dark"] as const)
  test(`rest, hover and the open row can be told apart, ${colorScheme}`, async ({
    newPage,
  }) => {
    const page = await newPage({ ...desk, colorScheme });
    await open(page, "&scenario=boxes");
    const claude = row(page, `${previewID("web-claude")}`);
    for (const part of [
      claude,
      page.locator(".box-head button.group-h").first(),
      page.locator(".pane-header .icon-btn").first(),
    ]) {
      await page.mouse.move(900, 400);
      const rest = await shade(part);
      await part.hover();
      expect(Math.abs((await shade(part)) - rest)).toBeGreaterThanOrEqual(10);
    }
    await claude.hover();
    const hover = await shade(claude);
    await claude.click();
    await page.mouse.move(900, 400);
    await expect(claude).toHaveAttribute("aria-current", "page");
    expect(Math.abs((await shade(claude)) - hover)).toBeGreaterThanOrEqual(10);
  });

test("the ring shows for the keyboard only, and inside its control", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await open(page, "&scenario=boxes");
  const more = page.getByRole("button", { name: "Box api actions" });
  const close = page.getByRole("button", { name: "Close dialog" });
  await more.click();
  await expect(close).toBeFocused();
  await expect(close).toHaveCSS("outline-style", "none");
  await page.keyboard.press("Escape");
  await expect(more).toBeFocused();
  await expect(more).toHaveCSS("outline-style", "solid");
  await expect(more).toHaveCSS("outline-offset", "-2px");
});

test("“Agents” is said while all works, and what's wrong in its place when not", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await open(page, "");
  const title = page.getByRole("heading", { name: "Agents", exact: true });
  await expect(title).toBeVisible();
  await expect(page.locator(".health")).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(page.locator(".health")).toHaveText("Offline");
  await expect(page.locator(".pane-header [role=status]")).toHaveText(
    "Offline",
  );
  // Still the heading, for who doesn't see it.
  await expect(title).toHaveCount(1);
});

for (const width of [360, 600, 768, 899, 901, 1106, 1440, 1920])
  test(`text and message field share both edges at ${width} px, scrolling or not`, async ({
    newPage,
  }) => {
    const page = await newPage({ viewport: { width, height: 723 } });
    const edges = async (selector: string) => {
      const box = (await page.locator(selector).first().boundingBox())!;
      return [box.x, box.x + box.width];
    };
    // The first has a conversation longer than the window, the second a short one with a question.
    for (const path of [
      "/a/box:host/a-2-idle?mock=1&scenario=host-long",
      `/a/${previewID("api-claude")}?mock=1&scenario=boxes`,
    ]) {
      await page.goto(path);
      await expect(page.locator(".col").first()).toBeVisible();
      const [left, right] = await edges(".col");
      const field = await edges(".composer");
      expect(Math.abs(left! - field[0]!)).toBeLessThanOrEqual(0.5);
      expect(Math.abs(right! - field[1]!)).toBeLessThanOrEqual(0.5);
      const pane = (await page.locator(".conv-pane").first().boundingBox())!;
      const margin = left! - pane.x;
      expect(margin).toBeGreaterThanOrEqual(12);
      expect(right! - left!).toBeLessThanOrEqual(736);
      expect(margin - (pane.x + pane.width - right!)).toBeCloseTo(0, 0);
    }
  });

test("every field shows that the cursor is in it", async ({ newPage }) => {
  const page = await newPage(desk);
  await page.goto(`/a/${previewID("api-claude")}?mock=1&scenario=boxes`);
  const answer = page.locator(".opt .answer");
  const line = (part: Locator) =>
    part.evaluate((el) => getComputedStyle(el).borderTopColor);
  const rest = await line(answer);
  await answer.focus();
  await expect.poll(() => line(answer)).not.toBe(rest);
  const field = page.getByTestId("composer-input");
  const card = page.locator(".composer");
  const cardRest = await line(card);
  await field.focus();
  await expect.poll(() => line(card)).not.toBe(cardRest);
  // A radio or tick box, which has no cursor, has the ring for the keyboard.
  await page.evaluate(() => {
    const box = Object.assign(document.createElement("input"), {
      type: "checkbox",
      id: "tick",
    });
    document.querySelector(".composer")!.before(box);
  });
  await page.keyboard.press("Shift");
  await page.locator("#tick").focus();
  await expect(page.locator("#tick")).toHaveCSS("outline-style", "solid");
});

test("a button over the text stays solid under the pointer", async ({
  newPage,
}) => {
  const page = await newPage(desk);
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-long");
  const log = page.getByTestId("transcript");
  await expect(log).toBeVisible();
  await expect
    .poll(async () => {
      await log.hover();
      await page.mouse.wheel(0, -600);
      return page.getByTestId("jump-latest").count();
    })
    .toBe(1);
  const latest = page.getByTestId("jump-latest");
  await latest.hover();
  expect(
    await latest.evaluate((el) => getComputedStyle(el).backgroundColor),
  ).not.toMatch(/rgba|\//);
  // It's in the middle, clear of what a row has at its end, also on a phone.
  for (const width of [1106, 390]) {
    await page.setViewportSize({ width, height: 723 });
    const pill = (await latest.boundingBox())!;
    const field = (await page.locator(".composer").boundingBox())!;
    expect(
      Math.abs(pill.x + pill.width / 2 - field.x - field.width / 2),
    ).toBeLessThanOrEqual(1);
  }
});

test("a narrow window holds the steps' rows whole", async ({ newPage }) => {
  for (const width of [320, 390, 480, 1106]) {
    const page = await newPage({ viewport: { width, height: 723 } });
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-long");
    const log = page.getByTestId("transcript");
    await expect(log.locator(".step").last()).toBeVisible();
    expect(
      await log.evaluate((el) => el.scrollWidth - el.clientWidth),
      `at ${width}`,
    ).toBe(0);
  }
});

for (const width of [900, 1106])
  test(`the start page's button fits its text's width at ${width} px, however long the name`, async ({
    newPage,
  }) => {
    const page = await newPage({ ...desk, viewport: { width, height: 723 } });
    await open(page, "&scenario=box-agent-question");
    const button = page.locator(".desktop-empty .btn");
    const box = async (part: Locator) => {
      const { x, width } = (await part.boundingBox())!;
      return { left: x, right: x + width, middle: x + width / 2 };
    };
    const target = await page.evaluate(() => {
      const waits = window
        .__mockHub!.inspect()
        .agents.filter((a) => a.questions?.length);
      return waits.map(({ m, term }) => ({ m, term }));
    });
    for (const name of [
      "docs",
      "Look into the flaky reconnect test on the arm runner and fix it",
    ]) {
      await page.evaluate(
        ({ target, name }) => {
          for (const { m, term } of target)
            window.__mockHub!.patchAgent(m, term, { name, label: name });
        },
        { target, name },
      );
      await expect(button).toContainText(name);
      const [text, pressed, keys, pane] = await Promise.all([
        box(page.locator(".desktop-empty p")),
        box(button),
        box(button.locator("kbd")),
        box(page.locator(".desktop-empty")),
      ]);
      expect(pressed.left).toBeGreaterThanOrEqual(text.left - 0.5);
      expect(pressed.right).toBeLessThanOrEqual(text.right + 0.5);
      expect(pressed.middle).toBeCloseTo(pane.middle, 0);
      expect(keys.right).toBeLessThan(pressed.right);
      expect(
        await button.locator("kbd").evaluate((el) => {
          const words = document.createRange();
          words.selectNodeContents(el);
          return (
            words.getBoundingClientRect().right <=
            el.getBoundingClientRect().right
          );
        }),
      ).toBe(true);
    }
  });

for (const [width, listed] of [
  [1099, 256],
  [1100, 288],
] as const)
  test(`the list takes ${listed} px at ${width} px, and gives them back to a file`, async ({
    newPage,
  }) => {
    const page = await newPage({ ...desk, viewport: { width, height: 723 } });
    await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
    await expect(page.getByTestId("app-ready")).toBeAttached();
    const pane = page.getByTestId("conversation");
    const at = async (part: Locator) => {
      const { x, width } = (await part.boundingBox())!;
      return [x, width];
    };
    expect(await at(pane)).toEqual([listed, width - listed]);
    await page.evaluate(() => {
      window.__mockHub!.setFile(
        "/work/a.txt",
        { kind: "text", size: 2, modified: 1, data: btoa("a\n") },
        "/v1/file?t=one",
      );
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "900:0",
          kind: "text",
          text: "See [a.txt](a.txt).",
          links: [{ target: "a.txt", path: "/work/a.txt" }],
        },
      ]);
    });
    await page.locator("a.file-link").click();
    const file = page.getByRole("dialog", { name: "File viewer" });
    await expect(file).toBeVisible();
    expect(await at(pane)).toEqual([0, 400]);
    expect(await at(file)).toEqual([400, width - 400]);
    await page.keyboard.press("Escape");
    await expect(file).toHaveCount(0);
    expect(await at(pane)).toEqual([listed, width - listed]);
  });
