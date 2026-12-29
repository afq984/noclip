import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// The widths of the conversation and of what's open beside it, and the divider between them.

test.use({ viewport: { width: 1920, height: 800 } });

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const conversation = (page: Page) => page.getByTestId("conversation");
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const divider = (page: Page) =>
  page.getByRole("separator", { name: "Width of the conversation" });
const field = (page: Page) => page.getByTestId("composer-input");
const transcript = (page: Page) => page.getByTestId("transcript");

const widths = async (page: Page) => {
  const c = (await conversation(page).boundingBox())!;
  const f = (await view(page).boundingBox())!;
  return [c.width, f.width];
};
const width = async (page: Page) =>
  (await conversation(page).boundingBox())!.width;

/** Fills the conversation with messages of several wrapped lines, then a link to a file. */
async function open(
  page: Page,
  { name = "a.txt", body = "a\n", messages = 0 } = {},
) {
  await page.goto(idle);
  await expect(field(page)).toBeVisible();
  await page.evaluate(
    ({ name, body, messages }) => {
      const hub = window.__mockHub!;
      const path = `/home/jo/website/${name}`;
      hub.setFile(
        path,
        { kind: "text", size: body.length, modified: 1, data: btoa(body) },
        "/v1/file?t=one",
      );
      hub.appendEvents("box:host", "claude/a-2-idle", [
        ...Array.from({ length: messages }, (_, i) => ({
          id: `${8000 + i}:0` as const,
          kind: "text" as const,
          text: `Message ${i}. ${"The orders page reads the queue and writes each order once. ".repeat(4)}`,
          ts: "2026-11-07T12:00:00Z",
        })),
        {
          id: "9000:0",
          kind: "text",
          text: `See [${name}](${name}).`,
          links: [{ target: name, path }],
          ts: "2026-11-07T12:00:00Z",
        },
      ]);
    },
    { name, body, messages },
  );
  await page.locator("a.file-link").click();
  await expect(view(page).locator(".viewer-details b")).toHaveText(name);
}

/** Presses on the divider and moves it by this much, without letting go. */
async function hold(page: Page, by: number) {
  const box = (await divider(page).boundingBox())!;
  const x = box.x + 3;
  await page.mouse.move(x, 300);
  await page.mouse.down();
  await page.mouse.move(x + by, 300, { steps: 5 });
}
async function drag(page: Page, by: number) {
  await hold(page, by);
  await page.mouse.up();
}

for (const [window, listed, chat] of [
  [900, 0, 400],
  [1279, 0, 400],
  [1280, 0, 420],
  [1399, 0, 539],
  [1400, 288, 420],
  [1440, 288, 420],
  [1600, 288, 452],
  [1728, 288, 580],
  [1920, 288, 772],
  [2560, 288, 832],
] as const)
  test(`at ${window} px the conversation is ${chat} px beside a file`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: window, height: 800 });
    await open(page);
    await expect
      .poll(() => widths(page))
      .toEqual([chat, window - listed - chat]);
    expect((await view(page).boundingBox())!.x).toBe(listed + chat);
    // The line between them is where the divider is.
    expect((await divider(page).boundingBox())!.x).toBe(listed + chat);
  });

test("a drag moves both sides, is kept over a reload, and two presses undo it", async ({
  page,
}) => {
  await open(page);
  await drag(page, -200);
  await expect.poll(() => widths(page)).toEqual([572, 1060]);
  await page.reload();
  await open(page);
  await expect.poll(() => widths(page)).toEqual([572, 1060]);
  // Another window: the same share of what the list leaves.
  await page.setViewportSize({ width: 1600, height: 800 });
  await expect.poll(() => width(page)).toBeCloseTo((572 / 1632) * 1312, 0);
  await page.setViewportSize({ width: 1920, height: 800 });
  await expect.poll(() => width(page)).toBeCloseTo(572, 0);
  await divider(page).dblclick();
  await expect.poll(() => widths(page)).toEqual([772, 860]);
  await page.reload();
  await open(page);
  await expect.poll(() => widths(page)).toEqual([772, 860]);
});

test("the conversation keeps 360 px and the file 480", async ({ page }) => {
  await open(page);
  await drag(page, -700);
  await expect.poll(() => widths(page)).toEqual([360, 1272]);
  await drag(page, 1500);
  await expect.poll(() => widths(page)).toEqual([1152, 480]);
  // A smaller window counts anew, and what's kept stays.
  await page.setViewportSize({ width: 1000, height: 800 });
  await expect.poll(() => widths(page)).toEqual([520, 480]);
  await page.setViewportSize({ width: 1920, height: 800 });
  await expect.poll(() => width(page)).toBeCloseTo(1152, 0);
});

test("Escape ends a drag where it began, and the file stays open", async ({
  page,
}) => {
  await open(page);
  // The focus is in the message field, in the file or nowhere: the drag has Escape first.
  for (const focus of [
    () => field(page).focus(),
    () => view(page).getByRole("button", { name: "Close file" }).focus(),
    () => page.evaluate(() => (document.activeElement as HTMLElement).blur()),
  ]) {
    await focus();
    await hold(page, -200);
    await expect.poll(() => width(page)).toBe(572);
    await page.keyboard.press("Escape");
    await expect.poll(() => width(page)).toBe(772);
    await page.mouse.up();
    await expect(view(page)).toBeVisible();
    await expect.poll(() => width(page)).toBe(772);
  }
  // The next Escape closes the file as ever.
  await page.keyboard.press("Escape");
  await expect(view(page)).toHaveCount(0);
});

const key = "noclip.conversation-share";
const kept = (page: Page) =>
  page.evaluate((key) => localStorage.getItem(key), key);

test("a window that changes under a drag ends it, and nothing is saved", async ({
  page,
}) => {
  // Across 1400 px the list comes, and the line moves with it.
  await page.setViewportSize({ width: 1399, height: 800 });
  await open(page);
  await hold(page, 60);
  await expect.poll(() => width(page)).toBe(599);
  await page.setViewportSize({ width: 1401, height: 800 });
  await expect.poll(() => width(page)).toBe(420);
  await page.mouse.move(610, 300);
  await page.mouse.up();
  await expect.poll(() => width(page)).toBe(420);
  expect(await kept(page)).toBeNull();
});

test("Escape goes back to what was on screen, whatever another tab saved", async ({
  page,
}) => {
  await open(page);
  await divider(page).press("End");
  await expect.poll(() => width(page)).toBe(1152);
  await page.evaluate((key) => localStorage.setItem(key, "0.3"), key);
  await hold(page, -200);
  await expect.poll(() => width(page)).toBe(952);
  await page.keyboard.press("Escape");
  await page.mouse.up();
  await expect.poll(() => width(page)).toBe(1152);
});

test("a width that storage doesn't take holds until the page is gone", async ({
  page,
}) => {
  await open(page);
  await page.evaluate((key) => {
    const set = Storage.prototype.setItem;
    Storage.prototype.setItem = function (name, value) {
      if (name === key) throw new Error("full");
      set.call(this, name, value);
    };
  }, key);
  await drag(page, -200);
  await expect.poll(() => width(page)).toBe(572);
  await view(page).getByRole("button", { name: "Close file" }).click();
  await page.locator("a.file-link").click();
  await expect.poll(() => width(page)).toBe(572);
});

test("the width keys do nothing during a drag", async ({ page }) => {
  await open(page);
  await divider(page).focus();
  for (const press of [
    "Home",
    "End",
    "ArrowLeft",
    "Shift+ArrowRight",
    "Enter",
  ]) {
    await hold(page, -100);
    const at = await width(page);
    await page.keyboard.press(press);
    await page.mouse.up();
    // What's on screen is what was saved.
    const share = Number(await kept(page));
    await expect.poll(() => width(page)).toBeCloseTo(share * 1632, 0);
    expect(await width(page)).toBeCloseTo(at, 0);
    await divider(page).press("Enter");
    await expect.poll(() => width(page)).toBe(772);
  }
  await hold(page, -100);
  await page.keyboard.press("Home");
  await page.keyboard.press("Escape");
  await page.mouse.up();
  await expect.poll(() => width(page)).toBe(772);
  expect(await kept(page)).toBeNull();
});

test("the line waits under a pointer that only crosses it", async ({
  page,
}) => {
  // With reduced motion the app has no transitions at all.
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await open(page);
  const at = divider(page);
  const box = (await at.boundingBox())!;
  const delay = () => at.evaluate((el) => getComputedStyle(el).transitionDelay);
  await page.mouse.move(box.x + 3, 300);
  expect(await delay()).toBe("0.15s");
  await page.mouse.down();
  expect(await delay()).toBe("0s");
  await page.mouse.up();
  await page.mouse.move(box.x + 100, 300);
  await at.focus();
  expect(await delay()).toBe("0s");
});

test("a press that doesn't move saves nothing", async ({ page }) => {
  await open(page);
  await drag(page, 0);
  await page.setViewportSize({ width: 2560, height: 800 });
  await expect.poll(() => width(page)).toBe(832);
});

test("a press on the divider leaves the focus and what's selected", async ({
  page,
}) => {
  await open(page);
  await field(page).fill("half a thought");
  await field(page).evaluate((el: HTMLTextAreaElement) =>
    el.setSelectionRange(0, 4),
  );
  await drag(page, -150);
  await expect(field(page)).toBeFocused();
  expect(
    await field(page).evaluate((el: HTMLTextAreaElement) => [
      el.value,
      el.selectionStart,
      el.selectionEnd,
    ]),
  ).toEqual(["half a thought", 0, 4]);
});

test("the keys move it, between the conversation and the file", async ({
  page,
}) => {
  await open(page);
  const at = divider(page);
  await view(page).getByRole("button", { name: "Close file" }).focus();
  await page.keyboard.press("Shift+Tab");
  await expect(at).toBeFocused();
  await expect(at).toHaveAttribute("aria-valuenow", "772");
  await expect(at).toHaveAttribute("aria-valuemin", "360");
  await expect(at).toHaveAttribute("aria-valuemax", "1152");
  for (const [key, to] of [
    ["ArrowLeft", 756],
    ["ArrowRight", 772],
    ["Shift+ArrowLeft", 708],
    ["Shift+ArrowRight", 772],
    ["Home", 360],
    ["End", 1152],
    ["Enter", 772],
    ["ArrowLeft", 756],
  ] as const) {
    await page.keyboard.press(key);
    await expect.poll(async () => Math.round(await width(page))).toBe(to);
    await expect(at).toHaveAttribute("aria-valuenow", String(to));
  }
  await page.reload();
  await open(page);
  await expect.poll(() => width(page)).toBeCloseTo(756, 0);
});

test("no divider with nothing open, nor where a file is the whole screen", async ({
  page,
}) => {
  await page.goto(idle);
  await expect(field(page)).toBeVisible();
  await expect(divider(page)).toHaveCount(0);
  await open(page);
  await expect(divider(page)).toBeVisible();
  await page.setViewportSize({ width: 899, height: 800 });
  await expect(divider(page)).toHaveCount(0);
  expect((await view(page).boundingBox())!.width).toBe(899);
  await page.setViewportSize({ width: 1920, height: 800 });
  await expect(divider(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(divider(page)).toHaveCount(0);
});

test("a finger drags the grip alone", async ({ browser }) => {
  const context = await browser.newContext({
    viewport: { width: 1920, height: 800 },
    hasTouch: true,
    isMobile: true,
  });
  const page = await context.newPage();
  await open(page);
  const session = await context.newCDPSession(page);
  const swipe = async (x: number, y: number, by: number) => {
    const at = (x: number) => ({ touchPoints: [{ x, y }] });
    await session.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      ...at(x),
    });
    for (let step = 1; step <= 5; step++)
      await session.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        ...at(x + (by * step) / 5),
      });
    await session.send("Input.dispatchTouchEvent", {
      type: "touchEnd",
      touchPoints: [],
    });
  };
  const x = 288 + 772;
  // Beside the line, away from the grip: what's there is the file's.
  await swipe(x + 3, 150, -200);
  await expect.poll(() => width(page)).toBe(772);
  await expect(page.locator(".pane-grip")).toBeVisible();
  await swipe(x, 400, -200);
  await expect.poll(() => width(page)).toBe(572);
  await context.close();
});

/** The first row of the conversation in sight, and how far up it begins. */
const reading = (page: Page) =>
  transcript(page).evaluate((log) => {
    const top = log.getBoundingClientRect().top;
    const row = [...log.querySelectorAll<HTMLElement>("[data-event-id]")].find(
      (row) => row.getBoundingClientRect().bottom > top,
    )!;
    return {
      id: row.dataset.eventId,
      offset: Math.round(row.getBoundingClientRect().top - top),
    };
  });

test("the conversation keeps its place, in the middle and at its end", async ({
  page,
}) => {
  await open(page, { messages: 120 });
  const end = () =>
    transcript(page).evaluate(
      (log) => log.scrollHeight - log.scrollTop - log.clientHeight,
    );
  await drag(page, -300);
  await expect.poll(end).toBeLessThan(2);
  await drag(page, 300);
  await expect.poll(end).toBeLessThan(2);
  await transcript(page).hover();
  await page.mouse.wheel(0, -1500);
  await expect.poll(end).toBeGreaterThan(1000);
  // The row at the top, from its start, so that rewrapping it leaves it there.
  await transcript(page).evaluate((log) => {
    const top = log.getBoundingClientRect().top;
    const row = [...log.querySelectorAll<HTMLElement>("[data-event-id]")].find(
      (row) => row.getBoundingClientRect().top > top,
    )!;
    log.scrollTop += row.getBoundingClientRect().top - top;
  });
  const before = await reading(page);
  for (const by of [-400, 250, -100, 250]) {
    await drag(page, by);
    await expect.poll(() => reading(page)).toEqual(before);
  }
});

test("a scroll made in the same frame is read before the width changes", async ({
  page,
}) => {
  await open(page, { messages: 120 });
  await expect(divider(page)).toBeVisible();
  // In one task: its scroll event is still to come as the key is pressed.
  const id = await transcript(page).evaluate((log) => {
    log.scrollTop -= 1500;
    const top = log.getBoundingClientRect().top;
    const row = [...log.querySelectorAll<HTMLElement>("[data-event-id]")].find(
      (row) => row.getBoundingClientRect().top > top,
    )!;
    log.scrollTop += row.getBoundingClientRect().top - top;
    document
      .querySelector("hub-pane-divider")!
      .dispatchEvent(new KeyboardEvent("keydown", { key: "Home" }));
    return row.dataset.eventId;
  });
  await expect.poll(() => width(page)).toBe(360);
  await expect.poll(() => reading(page)).toEqual({ id, offset: 0 });
});

const markdown = Array.from(
  { length: 80 },
  (_, i) =>
    `Paragraph ${i}. ${"The page keeps its top block while the text wraps anew beside it. ".repeat(3)}`,
).join("\n\n");

/** The first block of the file in sight. */
const block = (page: Page) =>
  view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => {
      const top = stage.getBoundingClientRect().top;
      const at = [...stage.querySelectorAll("p")].find(
        (p) => p.getBoundingClientRect().bottom > top,
      )!;
      return [
        at.textContent!.slice(0, 14),
        Math.round(at.getBoundingClientRect().top - top),
      ];
    });

test("a Markdown page keeps its top block", async ({ page }) => {
  await open(page, { name: "notes.md", body: markdown });
  await view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => {
      const top = stage.getBoundingClientRect().top;
      const at = stage.querySelectorAll("p")[40]!;
      stage.scrollTop += at.getBoundingClientRect().top - top;
    });
  const before = await block(page);
  expect(before).toEqual(["Paragraph 40. ", 0]);
  // Narrow enough to wrap the text anew.
  for (const by of [900, -900, 900]) {
    await drag(page, by);
    await expect.poll(() => block(page)).toEqual(before);
  }
});

test("a code file keeps its top line under a comment that grows", async ({
  page,
}) => {
  const body = Array.from({ length: 900 }, (_, i) => `line ${i + 1}`).join(
    "\n",
  );
  await open(page, { name: "keys.go", body });
  await view(page).locator("#L5 .file-line-number").click();
  const comment = view(page).getByRole("textbox", { name: /^Comment on/ });
  await comment.fill(
    "This wraps to more rows where there is less room. ".repeat(12),
  );
  // Still being written, as the divider moves.
  const top = () =>
    view(page)
      .locator(".viewer-stage")
      .evaluate((stage) => {
        const top = stage.getBoundingClientRect().top;
        const row = [...stage.querySelectorAll<HTMLElement>(".file-line")].find(
          (row) => row.getBoundingClientRect().bottom > top,
        )!;
        return [row.id, Math.round(row.getBoundingClientRect().top - top)];
      });
  await view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => {
      const top = stage.getBoundingClientRect().top;
      const row = stage.querySelector("#L150")!;
      stage.scrollTop += row.getBoundingClientRect().top - top;
    });
  await expect.poll(top).toEqual(["L150", 0]);
  for (const by of [900, -900, 900]) {
    await drag(page, by);
    await expect.poll(top).toEqual(["L150", 0]);
  }
  await expect(comment).toHaveValue(/^This wraps/);
});

test("words selected in the file keep their Comment button beside them", async ({
  page,
}) => {
  await open(page, { name: "notes.md", body: markdown });
  const words = view(page).locator(".prose p").nth(3);
  const box = (await words.boundingBox())!;
  await page.mouse.move(box.x + box.width - 60, box.y + 8);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width - 5, box.y + 8, { steps: 3 });
  await page.mouse.up();
  const button = view(page).getByRole("button", {
    name: "Comment",
    exact: true,
  });
  await expect(button).toBeVisible();
  const chosen = () => page.evaluate(() => getSelection()!.toString());
  const selected = await chosen();
  expect(selected).not.toBe("");
  /** How far the button is below the end of the selection. */
  const below = () =>
    button.evaluate((button) => {
      const rects = getSelection()!.getRangeAt(0).getClientRects();
      return Math.round(
        button.getBoundingClientRect().top - rects[rects.length - 1]!.bottom,
      );
    });
  const before = await below();
  // Where the view still holds it, it stays where it was let go.
  const x = (await button.boundingBox())!.x;
  await drag(page, -100);
  await expect.poll(() => width(page)).toBe(672);
  expect((await button.boundingBox())!.x).toBeCloseTo(x, 0);
  for (const by of [900, -900]) {
    await drag(page, by);
    await expect(button).toBeVisible();
    await expect.poll(below).toBe(before);
    expect(await chosen()).toBe(selected);
  }
});
