import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// Comments in a file of more lines than are shown of one (api.md, "Comments on lines"). Apart
// from line-comments.spec.ts for the trace: a picture of 60,000 elements at every step took half
// of each test's time, which under load was more than it has. The trace's steps are still kept.
test.use({
  trace: { mode: "retain-on-failure", snapshots: false },
  viewport: { width: 1106, height: 723 },
});

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const number = (page: Page, line: number) =>
  view(page).locator(`#L${line} .file-line-number`);
/** The words of the comments that wait. */
const added = (page: Page) => view(page).locator(".comment-added span");
const transcript = (page: Page) => page.getByTestId("transcript");

/** Gives the hub a file of 20,100 lines, and follows a link to one of the last. */
async function far(
  page: Page,
  name: string,
  at: number,
  line: (i: number) => string,
) {
  const path = `/home/jo/website/${name}`;
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate(
    ({ path, name, at, body }) => {
      const hub = window.__mockHub!;
      hub.setFile(
        path,
        { kind: "text", size: body.length, modified: 1, data: btoa(body) },
        "/v1/file?t=one",
      );
      hub.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "900:0",
          kind: "text",
          text: `See [far down](${name}:${at}).`,
          links: [{ target: `${name}:${at}`, path, line: at }],
          ts: "2026-11-07T12:00:00Z",
        },
      ]);
    },
    {
      path,
      name,
      at,
      body: Array.from({ length: 20_100 }, (_, i) => line(i)).join("\n") + "\n",
    },
  );
  await transcript(page).getByRole("link", { name: "far down" }).click();
}

/** Comments on a line, closes the file, and opens the comment from the chip's list. */
async function commentAndReturn(page: Page, line: number) {
  await number(page, line).click();
  const field = view(page).getByRole("textbox", { name: /^Comment on/ });
  await field.fill("down here");
  await field.press("Enter");
  await expect(field).toHaveCount(0);
  await view(page).getByRole("button", { name: "Close file" }).click();
  await page.getByTestId("comment-chip").click();
  await page
    .getByRole("dialog", { name: "Comments" })
    .getByText("down here")
    .click();
}

test("a comment past what's shown of a very long file opens with its lines", async ({
  page,
}) => {
  await far(page, "serve.go", 20_090, (i) => `line ${i + 1}`);
  await commentAndReturn(page, 20_090);
  await expect(added(page)).toBeInViewport();
  await expect(view(page).locator("#L20090")).toBeInViewport();
});

// A link to a line shows a Markdown file's source, where the comment is made. Opened from its
// comment the file shows as a page, and the part with those lines.
test("a comment far down a very long Markdown file opens with its part", async ({
  page,
}) => {
  await far(page, "notes.md", 20_091, (i) => (i % 2 ? "" : `para ${i + 1}`));
  await commentAndReturn(page, 20_091);
  await expect(
    view(page)
      .locator('[data-from="20091"]')
      .locator("xpath=following-sibling::*[1]")
      .locator("span"),
  ).toHaveText("down here");
  await expect(added(page)).toBeInViewport();
});

const numbered = (i: number) => `line ${i + 1}`;
const row = (page: Page, line: number) => view(page).locator(`#L${line}`);
const drawn = (page: Page, line: number) =>
  row(page, line).evaluate((el) =>
    el.checkVisibility({ contentVisibilityAuto: true }),
  );
/** The first line of the `n`th block of those shown. */
const blockStart = async (page: Page, n: number) =>
  Number(
    await view(page).locator(".line-block").nth(n).getAttribute("data-start"),
  );

/** Counts what's written to `rows` under `within` from now on. */
const writes = (page: Page, within: string, rows: string) =>
  page.evaluate(
    ({ within, rows }) => {
      const w = window as unknown as { written: number };
      w.written = 0;
      new MutationObserver((records) => {
        w.written += records.filter((r) =>
          (r.target as Element).matches(rows),
        ).length;
      }).observe(document.querySelector(within)!, {
        attributes: true,
        subtree: true,
      });
    },
    { within, rows },
  );
const written = (page: Page) =>
  page.evaluate(() => (window as unknown as { written: number }).written);

test("lines off the screen aren't drawn, and a letter typed writes to no line", async ({
  page,
}) => {
  await far(page, "serve.go", 20_090, numbered);
  await expect(row(page, 20_090)).toBeInViewport();
  expect(await drawn(page, 20_090)).toBe(true);
  expect(await drawn(page, 500)).toBe(false);
  await number(page, 20_090).click();
  const field = view(page).getByRole("textbox", { name: /^Comment on/ });
  await expect(field).toBeFocused();
  await writes(page, "hub-file-view", ".file-line");
  await page.keyboard.type("as typed", { delay: 20 });
  await expect(field).toHaveValue("as typed");
  await expect(row(page, 20_090)).toHaveAttribute("data-marked", "writing");
  expect(await written(page)).toBe(0);
  // Nor does typing in a field say that the keyboard is in use, which restyles everything.
  await expect(page.locator("html")).not.toHaveAttribute("data-keys");
  await page.keyboard.press("Tab");
  await expect(page.locator("html")).toHaveAttribute("data-keys", "");
});

test("the text scrolls sideways to the end of a long line that isn't drawn", async ({
  page,
}) => {
  const long = `${"word ".repeat(400)}end`;
  await far(page, "serve.go", 20_090, (i) =>
    i === 9_999 ? long : numbered(i),
  );
  await expect(row(page, 20_090)).toBeInViewport();
  expect(await drawn(page, 10_000)).toBe(false);
  const stage = view(page).locator(".viewer-stage");
  const room = () => stage.evaluate((el) => el.scrollWidth - el.clientWidth);
  const before = await room();
  await row(page, 10_000).evaluate((el) =>
    el.scrollIntoView({ block: "center" }),
  );
  await stage.evaluate((el) => (el.scrollLeft = el.scrollWidth));
  // The line's end is in sight, and drawing it has not changed how far one can scroll.
  const [end, edge] = await Promise.all([
    row(page, 10_000)
      .locator(".file-line-text")
      .evaluate((el) => el.getBoundingClientRect().right),
    stage.evaluate((el) => el.getBoundingClientRect().right),
  ]);
  expect(end).toBeLessThanOrEqual(edge + 1);
  expect(end).toBeGreaterThan(edge - 60);
  expect(Math.abs((await room()) - before)).toBeLessThan(60);
});

test("Copy and the browser's find take lines that aren't drawn", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await far(page, "serve.go", 20_090, numbered);
  await expect(row(page, 20_090)).toBeInViewport();
  await page.evaluate(() => {
    const text = (line: number) =>
      document.querySelector(`#L${line} .file-line-text`)!.firstChild!;
    const last = [
      ...document.querySelector("#L19000 .file-line-text")!.childNodes,
    ].findLast((n) => n.nodeType === Node.TEXT_NODE && n.textContent)!;
    const range = document.createRange();
    range.setStartBefore(text(500));
    range.setEnd(last, last.textContent!.length);
    getSelection()!.removeAllRanges();
    getSelection()!.addRange(range);
  });
  await page.keyboard.press("Control+c");
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  const lines = copied.split("\n").filter(Boolean);
  expect(lines).toEqual(
    Array.from({ length: 18_501 }, (_, i) => `line ${i + 500}`),
  );
  // Find selects what it finds, and a line that holds the selection is drawn. That it scrolls
  // there is the browser's own, which a test can't ask for.
  expect(await drawn(page, 19_500)).toBe(false);
  expect(
    await page.evaluate(() => {
      getSelection()!.removeAllRanges();
      const found = (window as unknown as { find(text: string): boolean }).find(
        "line 19500",
      );
      const at =
        getSelection()!.anchorNode?.parentElement?.closest(".file-line");
      return found && at?.id;
    }),
  ).toBe("L19500");
  await expect.poll(() => drawn(page, 19_500)).toBe(true);
});

test("a range and the keyboard go on from one block of lines into the next", async ({
  page,
}) => {
  await far(page, "serve.go", 20_090, numbered);
  await expect(row(page, 20_090)).toBeInViewport();
  const at = await blockStart(page, 50);
  await row(page, at).evaluate((el) => el.scrollIntoView({ block: "center" }));
  const from = (await number(page, at - 2).boundingBox())!,
    to = (await number(page, at + 1).boundingBox())!;
  await page.mouse.move(from.x + 8, from.y + 4);
  await page.mouse.down();
  await page.mouse.move(to.x + 8, to.y + 4);
  await page.mouse.up();
  const field = view(page).getByRole("textbox", {
    name: `Comment on lines ${at - 2}–${at + 1}`,
  });
  await field.fill("Across.");
  await expect(view(page).locator(".file-line[data-marked]")).toHaveCount(4);
  const line = view(page).locator(".range-line");
  await expect(line).toHaveAttribute("data-on", `${at - 2}-${at + 1}`);
  const off = () =>
    row(page, at - 2).evaluate(
      (el) =>
        document.querySelector(".range-line")!.getBoundingClientRect().top -
        el.getBoundingClientRect().top,
    );
  await expect.poll(off).toBeCloseTo(3, 0);
  await field.press("Escape");

  await number(page, at).focus();
  await page.keyboard.press("ArrowUp");
  await expect(number(page, at - 1)).toBeFocused();
  await page.keyboard.press("Shift+ArrowDown");
  await page.keyboard.press("Enter");
  await expect(
    view(page).getByRole("textbox", {
      name: `Comment on lines ${at - 1}–${at}`,
    }),
  ).toBeFocused();
});

test("a long Markdown file's text is drawn in blocks, and a letter typed writes to none", async ({
  page,
}) => {
  await far(page, "notes.md", 20_091, (i) => (i % 2 ? "" : `para ${i + 1}`));
  await view(page).locator('[data-from="20091"] [data-gutter]').click();
  const field = view(page).getByRole("textbox", { name: /^Comment on/ });
  await field.fill("");
  await view(page).getByRole("button", { name: "Close file" }).click();
  // Without a line the link shows the file as a page, from its start.
  await page.evaluate(() =>
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "901:0",
        kind: "text",
        text: "The [whole](notes.md).",
        links: [{ target: "notes.md", path: "/home/jo/website/notes.md" }],
        ts: "2026-11-07T12:00:00Z",
      },
    ]),
  );
  await transcript(page).getByRole("link", { name: "whole" }).click();
  const part = (line: number) => view(page).locator(`[data-from="${line}"]`);
  await expect(part(1)).toBeInViewport();
  expect(
    await part(15_001).evaluate((el) =>
      el.checkVisibility({ contentVisibilityAuto: true }),
    ),
  ).toBe(false);
  // The blocks leave the parts as far apart as they stand within one.
  const gap = (line: number) =>
    page.evaluate((line) => {
      const box = (n: number) =>
        document
          .querySelector(`hub-file-view [data-from="${n}"]`)!
          .getBoundingClientRect();
      return box(line).top - box(line - 2).bottom;
    }, line);
  const boundary = Number(
    await view(page).locator(".line-block").nth(1).getAttribute("data-start"),
  );
  await part(boundary).evaluate((el) => el.scrollIntoView({ block: "center" }));
  expect(await gap(boundary)).toBeCloseTo(await gap(boundary - 2), 0);

  // The + stands beside its part and inside the block, which in some browsers paints nothing
  // outside itself, and the text still doesn't scroll sideways.
  expect(
    await part(boundary).evaluate(
      (el) =>
        el.querySelector("[data-gutter]")!.getBoundingClientRect().left -
        el.closest(".line-block")!.getBoundingClientRect().left,
    ),
  ).toBeGreaterThanOrEqual(0);
  const sideways = () =>
    view(page)
      .locator(".viewer-stage")
      .evaluate((el) => el.scrollWidth - el.clientWidth);
  expect(await sideways()).toBe(0);

  await part(boundary).locator("[data-gutter]").click();
  await expect(field).toBeFocused();
  await writes(page, "hub-file-view .prose", ".md-part");
  await page.keyboard.type("as typed", { delay: 20 });
  await expect(field).toHaveValue("as typed");
  expect(await written(page)).toBe(0);
});

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("a long Markdown file's blocks have room for a picked part's bar", async ({
    page,
  }) => {
    await far(page, "notes.md", 20_091, (i) => (i % 2 ? "" : `para ${i + 1}`));
    await view(page).getByRole("button", { name: "Close file" }).click();
    await page.evaluate(() =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "901:0",
          kind: "text",
          text: "The [whole](notes.md).",
          links: [{ target: "notes.md", path: "/home/jo/website/notes.md" }],
          ts: "2026-11-07T12:00:00Z",
        },
      ]),
    );
    await transcript(page).getByRole("link", { name: "whole" }).click();
    const part = view(page).locator('[data-from="1"]');
    await expect(part).toBeInViewport();
    // The bar stands 12 px left of its part.
    expect(
      await part.evaluate(
        (el) =>
          el.getBoundingClientRect().left -
          el.closest(".line-block")!.getBoundingClientRect().left,
      ),
    ).toBeGreaterThanOrEqual(12);
    expect(
      await view(page)
        .locator(".viewer-stage")
        .evaluate((el) => el.scrollWidth - el.clientWidth),
    ).toBe(0);
  });

  test("a link far down a long file of wrapped lines stays at its line", async ({
    page,
  }) => {
    await far(page, "serve.go", 15_000, (i) =>
      i % 3 ? numbered(i) : `${numbered(i)} ${"and more ".repeat(12)}`,
    );
    await expect(row(page, 15_000)).toBeInViewport();
    await page.waitForTimeout(500);
    await expect(row(page, 15_000)).toBeInViewport();
    // Scrolling up into lines that weren't drawn goes on by what was scrolled.
    const stage = view(page).locator(".viewer-stage");
    const top = (line: number) =>
      row(page, line).evaluate((el) => el.getBoundingClientRect().top);
    for (let i = 0; i < 20; i++) {
      const line = await page.evaluate(() => {
        const box = document
          .querySelector(".viewer-stage")!
          .getBoundingClientRect();
        const at = document.elementFromPoint(box.left + 100, box.top + 200)!;
        return Number(at.closest("[data-from]")!.getAttribute("data-from"));
      });
      const before = await top(line);
      await stage.evaluate((el) => (el.scrollTop -= 500));
      await page.waitForTimeout(50);
      expect(Math.abs((await top(line)) - before - 500)).toBeLessThan(30);
    }
  });
});

/** Has the agent present a change of 2,000 added lines, in two hunks of which the second begins
 * with row 401, and opens it. */
async function presented(page: Page) {
  await page.goto(idle);
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate(() => {
    const added = (from: number, to: number) =>
      Array.from({ length: to - from + 1 }, (_, i) => `+line ${from + i}`);
    const { change } = window.__mockHub!.presentChange("host", {
      title: "Many lines",
      files: [
        {
          path: "keys.go",
          op: "add",
          added: 2_000,
          removed: 0,
          hunks: [
            { old: [0, 0], new: [1, 400], lines: added(1, 400) },
            { old: [0, 0], new: [401, 1_600], lines: added(401, 2_000) },
          ],
        },
      ],
    });
    document.querySelector("hub-transcript")!.model.openChange({
      box: "host",
      change,
      revision: 1,
      title: "Many lines",
    });
  });
}

const change = (page: Page) =>
  page.getByRole("dialog", { name: "Change viewer" });
const changed = (page: Page, line: number) =>
  change(page).locator(`.change-line[data-from="${line}"]`);
const gutter = (page: Page, line: number) =>
  changed(page, line).locator("[role=button]");
const rowDrawn = (page: Page, line: number) =>
  changed(page, line).evaluate((el) =>
    el.checkVisibility({ contentVisibilityAuto: true }),
  );
const centre = (page: Page, line: number) =>
  changed(page, line).evaluate((el) => el.scrollIntoView({ block: "center" }));

test("a large change's rows are drawn as they come near, and comments go across blocks", async ({
  page,
}) => {
  await presented(page);
  await expect(changed(page, 1)).toBeInViewport();
  expect(await rowDrawn(page, 1_500)).toBe(false);

  await centre(page, 601);
  await expect.poll(() => rowDrawn(page, 601)).toBe(true);
  const from = (await gutter(page, 599).boundingBox())!,
    to = (await gutter(page, 602).boundingBox())!;
  await page.mouse.move(from.x + 8, from.y + 4);
  await page.mouse.down();
  await page.mouse.move(to.x + 8, to.y + 4);
  await page.mouse.up();
  const field = change(page).getByRole("textbox", {
    name: "Comment on lines 599–602",
  });
  await expect(field).toBeFocused();
  await writes(page, "hub-change-view", ".change-line");
  await page.keyboard.type("Across.", { delay: 20 });
  await expect(field).toHaveValue("Across.");
  expect(await written(page)).toBe(0);
  await expect(change(page).locator(".change-line[data-marked]")).toHaveCount(
    4,
  );
  await expect(change(page).locator(".range-line")).toHaveAttribute(
    "data-on",
    "599-602",
  );
  await field.press("Enter");

  // Selected words of lines in two blocks.
  await page.evaluate(() => getSelection()!.removeAllRanges());
  const words = async (line: number) =>
    (await changed(page, line).locator(".file-line-text").boundingBox())!;
  const start = await words(799),
    end = await words(802);
  await centre(page, 801);
  await expect.poll(() => rowDrawn(page, 801)).toBe(true);
  const [a, b] = [await words(799), await words(802)];
  expect(start.height).toBe(a.height);
  expect(end.height).toBe(b.height);
  await page.mouse.move(a.x + 12, a.y + a.height / 2);
  await page.mouse.down();
  await page.mouse.move(b.x + 30, b.y + b.height / 2, { steps: 4 });
  await page.mouse.up();
  await change(page)
    .getByRole("button", { name: "Comment", exact: true })
    .click();
  await expect(
    change(page).getByRole("textbox", { name: "Comment on lines 799–802" }),
  ).toBeFocused();
  await page.keyboard.press("Escape");

  await gutter(page, 801).focus();
  await page.keyboard.press("ArrowUp");
  await expect(gutter(page, 800)).toBeFocused();

  // A comment's card far from what's drawn is brought into view from the list of comments.
  await change(page).getByRole("button", { name: "Close change" }).click();
  await page.getByTestId("comment-chip").click();
  await page
    .getByRole("dialog", { name: "Comments" })
    .getByText("Across.")
    .click();
  await expect(
    change(page).locator(".comment-added", { hasText: "Across." }),
  ).toBeInViewport();
});

test.describe("on a phone, a large change", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("parts a hunk that begins a block from the lines before it", async ({
    page,
  }) => {
    await presented(page);
    await expect(changed(page, 1)).toBeInViewport();
    await expect(change(page).locator(".change-hunk").nth(1)).toHaveCSS(
      "border-top-width",
      "1px",
    );
  });
});
