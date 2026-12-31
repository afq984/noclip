import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The app follows the on-screen keyboard (ux.md section 10, lit/keyboard.ts). No browser here has
// one, so the visual viewport is a stand-in that shrinks as a phone's does: the page keeps its
// size, and the browser may pan the view down it. What a real phone reports isn't shown by this.

const tall = 844;
const keys = 336;
test.use({ viewport: { width: 390, height: tall }, hasTouch: true });

test.beforeEach(({ page }) =>
  page.addInitScript(() => {
    const view = Object.assign(new EventTarget(), {
      covered: 0,
      offsetTop: 0,
      offsetLeft: 0,
      scale: 1,
    });
    Object.defineProperty(view, "height", {
      get: () => innerHeight - view.covered,
    });
    Object.defineProperty(window, "visualViewport", { value: view });
  }),
);

/** The keyboard covers the bottom `covered` px, and the view is panned `top` down the page. */
const keyboard = (page: Page, covered: number, top = 0, scale = 1) =>
  page.evaluate(
    (now) => {
      const view = window.visualViewport!;
      Object.assign(view, now);
      view.dispatchEvent(new Event("resize"));
    },
    { covered, offsetTop: top, scale },
  );

const shell = (page: Page) =>
  page.locator(".app-shell").evaluate((element) => {
    const box = element.getBoundingClientRect();
    return [Math.round(box.top), Math.round(box.height)];
  });

/** All of it is in the part of the page the keyboard leaves, with nothing over its middle. */
async function inSight(part: Locator, top: number, bottom = top + tall - keys) {
  await expect
    .poll(async () => {
      const box = (await part.boundingBox())!;
      return (
        box.y >= top &&
        box.y + box.height <= bottom &&
        (await part.evaluate((element) => {
          const { x, y, width, height } = element.getBoundingClientRect();
          return element.contains(
            document.elementFromPoint(x + width / 2, y + height / 2),
          );
        }))
      );
    })
    .toBe(true);
}

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}

for (const top of [0, 120])
  test(`the composer, Send and a refusal stay above the keyboard, the view panned ${top}`, async ({
    page,
  }) => {
    await open(page, conversation);
    const field = page.getByTestId("composer-input");
    await field.tap();
    await keyboard(page, keys, top);
    await expect.poll(() => shell(page)).toEqual([top, tall - keys]);
    await field.fill("keep this text");
    await inSight(field, top);
    await inSight(page.getByTestId("composer-send"), top);
    await inSight(page.locator(".conv-pane header").first(), top);
    await page.evaluate(() => window.__mockHub!.failNextBox("harness_refused"));
    // The tap takes the focus to the button, which mustn't move from under it.
    await page.getByTestId("composer-send").tap();
    await expect(page.getByTestId("send-refusal")).toContainText(
      "The agent dropped it",
    );
    await field.tap();
    await keyboard(page, keys, top);
    await inSight(page.getByTestId("send-refusal"), top);

    // The keyboard goes: the whole page again.
    await keyboard(page, 0);
    await expect.poll(() => shell(page)).toEqual([0, tall]);
  });

const conversation = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const newAgent = "/new?mock=1&scenario=box-host-mixed";

/** Six lines typed with the keyboard up, leaving `left` px, on a screen of `width` by `height`;
 * on New agent with a place ticked. */
async function written(
  page: Page,
  path: string,
  [width, height, left]: [number, number, number],
  files: boolean,
) {
  await page.setViewportSize({ width, height });
  await open(page, path);
  const starting = path === newAgent;
  const box = starting ? ".new-composer" : ".composer";
  if (starting) await page.locator(".new-agent .place").first().tap();
  if (files)
    await page.locator(`${box} input[type=file]`).setInputFiles(
      ["a.md", "b.md"].map((name) => ({
        name,
        mimeType: "text/markdown",
        buffer: Buffer.from("x"),
      })),
    );
  const field = page.locator(`${box} textarea`);
  // Typed before the keyboard comes up, as after it was put away and called back.
  await field.tap();
  await field.fill("one\ntwo\nthree\nfour\nfive\nsix");
  await keyboard(page, height - left);
  return {
    field,
    press: starting
      ? page.locator(`${box} [type=submit]`)
      : page.getByTestId("composer-send"),
    tray: page.locator(`${box} .att-tray`),
    ticked: page.locator('.new-agent .place[aria-pressed="true"]'),
  };
}

for (const files of [false, true])
  for (const [what, path] of [
    ["Send", conversation],
    ["Start", newAgent],
  ] as const)
    test(`${what} stays in sight on a small phone with a long message, ${files ? "with" : "without"} files`, async ({
      page,
    }) => {
      const { field, press, tray, ticked } = await written(
        page,
        path,
        [320, 568, 305],
        files,
      );
      await inSight(press, 0, 305);
      if (files) await inSight(tray, 0, 305);
      // No agent is started in a folder that can't be seen: the whole of the ticked row shows
      // among the places.
      if (path === newAgent)
        await expect
          .poll(async () => {
            const list = (await page
              .locator(".new-agent .places")
              .boundingBox())!;
            const row = (await ticked.boundingBox())!;
            return (
              row.y >= list.y - 1 &&
              row.y + row.height <= list.y + list.height + 1
            );
          })
          .toBe(true);
      // Fewer lines show, and a finger can scroll to the rest.
      expect(
        await field.evaluate((element) => [
          element.scrollHeight > element.clientHeight,
          getComputedStyle(element).overflowY,
        ]),
      ).toEqual([true, "auto"]);
    });

for (const left of [150, 175])
  for (const [what, path] of [
    ["Send", conversation],
    ["Start", newAgent],
  ] as const)
    test(`${what} stays in sight on a phone held sideways, ${left} px left`, async ({
      page,
    }) => {
      const { press } = await written(page, path, [568, 375, left], false);
      await inSight(press, 0, left);
    });

test("a notice above the places doesn't lie over the ticked one under a keyboard", async ({
  page,
}) => {
  const { ticked } = await written(page, newAgent, [320, 568, 305], false);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(page.getByText("Needs a live connection")).toBeAttached();
  await inSight(ticked.locator(".place-name"), 0, 305);
});

test("where there is room above the keyboard the field still shows six lines", async ({
  page,
}) => {
  await open(page, conversation);
  const field = page.getByTestId("composer-input");
  await field.tap();
  await keyboard(page, keys);
  await field.fill("one\ntwo\nthree\nfour\nfive\nsix");
  expect(
    await field.evaluate(
      (element) => element.scrollHeight - element.clientHeight,
    ),
  ).toBe(0);
});

for (const [what, scenario] of [
  ["one question", ""],
  ["several questions", "-long"],
] as const)
  test(`a card's answer and its button stay above the keyboard, ${what}`, async ({
    page,
  }) => {
    // A small phone, where the card has the least room.
    await page.setViewportSize({ width: 375, height: 667 });
    await open(
      page,
      `/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question${scenario}`,
    );
    const card = page.getByTestId("ask-card");
    const field = card.getByTestId("ask-text").last();
    await field.tap();
    await keyboard(page, keys);
    // Before anything is typed, which would scroll to the caret by itself.
    await inSight(field, 0, 667 - keys);
    await page.keyboard.type("Neither: keep what we have");
    const answer = card.locator(".ask-actions .btn-primary");
    await inSight(answer, 0, 667 - keys);
    // With several questions, the others are still to be answered.
    if (scenario) return;
    await answer.tap();
    await expect
      .poll(() => page.evaluate(() => window.__mockHub!.inspect().sends.length))
      .toBe(1);
  });

test("a sheet with a field stays above the keyboard", async ({ page }) => {
  await open(page, "/?mock=1");
  await page.getByRole("button", { name: "New box" }).tap();
  const dialog = page.getByRole("dialog", { name: "New box" });
  // The sheet takes no press for its first 600 ms.
  await page.waitForTimeout(650);
  const name = dialog.getByRole("textbox").first();
  await name.tap();
  // So much is covered that the sheet has to scroll inside what's left.
  await keyboard(page, 540, 80);
  await inSight(name, 80, 80 + tall - 540);
  await inSight(dialog, 80, 80 + tall - 540);
});

test("with little room above the keyboard New box's title scrolls away, not its field", async ({
  page,
}) => {
  await page.setViewportSize({ width: 568, height: 320 });
  await open(page, "/?mock=1");
  await page.getByRole("button", { name: "New box" }).tap();
  const dialog = page.getByRole("dialog", { name: "New box" });
  await page.waitForTimeout(650);
  const name = dialog.getByRole("textbox").first();
  await name.tap();
  await keyboard(page, 160);
  await inSight(name, 0, 160);
});

test("only a keyboard moves the app", async ({ page }) => {
  await open(page, conversation);
  const field = page.getByTestId("composer-input");
  // Nothing is being written in.
  await keyboard(page, keys);
  expect(await shell(page)).toEqual([0, tall]);
  await field.tap();
  // A browser's bar.
  await keyboard(page, 100);
  expect(await shell(page)).toEqual([0, tall]);
  // A view zoomed by the user.
  await keyboard(page, keys, 0, 2);
  expect(await shell(page)).toEqual([0, tall]);
  // A phone that reports the small view after the keyboard has gone.
  await keyboard(page, keys);
  await expect.poll(() => shell(page)).toEqual([0, tall - keys]);
  await field.blur();
  await expect.poll(() => shell(page)).toEqual([0, tall]);
});

test.describe("a comment's field", () => {
  test.use({ isMobile: true });
  const lines = Array.from({ length: 60 }, (_, i) => `line ${i + 1}`);
  const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

  /** A host agent's file of 60 lines, open. `changed` since the message, which a note says. */
  async function file(page: Page, changed = false) {
    await open(page, idle);
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(
      ({ body, changed }) => {
        const hub = window.__mockHub!;
        const path = "/home/jo/website/serve.go";
        const size = body.length;
        const said = "2026-11-07T12:00:00Z";
        const modified = changed ? Date.parse(said) + 60_000 : 1;
        hub.setFile(
          path,
          { kind: "text", size, modified, data: btoa(body) },
          "/v1/file?t=one",
        );
        hub.appendEvents("box:host", "claude/a-2-idle", [
          {
            id: "900:0",
            kind: "text",
            text: "It's in [serve.go](serve.go:30).",
            links: [{ target: "serve.go:30", path, line: 30 }],
            ts: said,
          },
        ]);
      },
      { body: lines.join("\n") + "\n", changed },
    );
    await page.getByRole("link", { name: "serve.go" }).tap();
    const view = page.getByRole("dialog", { name: "File viewer" });
    await view.locator("#L30").tap();
    await page
      .getByTestId("comment-bar")
      .getByRole("button", { name: "Comment" })
      .tap();
    return view;
  }
  /** A change of 60 new lines, open. */
  async function change(page: Page) {
    await open(page, idle);
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(
      (added) => {
        const { change, title } = window.__mockHub!.presentChange("host", {
          title: "Keys",
          files: [
            {
              path: "keys.go",
              op: "add",
              added: added.length,
              removed: 0,
              hunks: [{ old: [0, 0], new: [1, added.length], lines: added }],
            },
          ],
        });
        document
          .querySelector("hub-transcript")!
          .model.openChange({ box: "host", change, revision: 1, title });
      },
      lines.map((line) => `+${line}`),
    );
    const view = page.getByRole("dialog", { name: "Change viewer" });
    await view.getByRole("button", { name: "Comment on line 30" }).tap();
    await page
      .getByTestId("comment-bar")
      .getByRole("button", { name: "Comment" })
      .tap();
    return view;
  }

  for (const [what, show] of [
    ["a file's", (page: Page) => file(page)],
    ["a changed file's", (page: Page) => file(page, true)],
    ["a change's", change],
  ] as const)
    for (const [width, height] of [
      [390, tall],
      [375, 667],
    ] as const)
      test(`on ${what} lines stays above the keyboard with its buttons, ${width} × ${height}`, async ({
        page,
      }) => {
        await page.setViewportSize({ width, height });
        const view = await show(page);
        const note = view.getByText("may be a different one now");
        await expect(note).toHaveCount(what === "a changed file's" ? 1 : 0);
        const writing = view.getByRole("textbox", { name: /^Comment on/ });
        await expect(writing).toBeFocused();
        const covered = 340,
          left = height - covered;
        await keyboard(page, covered);
        const add = view.getByRole("button", { name: "Add comment" });
        await inSight(add, 0, left);
        await inSight(writing, 0, left);
        // As the words grow past what there is room for, the last line and the buttons stay.
        for (let i = 0; i < 12; i++) {
          await page.keyboard.type(`Reason number ${i}`);
          await page.keyboard.press("Enter");
        }
        await page.keyboard.type("and the last one");
        await inSight(add, 0, left);
        await inSight(writing, 0, left);
        expect(
          await writing.evaluate(
            (field) =>
              field.scrollHeight - field.scrollTop - field.clientHeight,
          ),
        ).toBeLessThanOrEqual(2);
        await add.tap();
        await expect(writing).toHaveCount(0);
        // The keyboard goes, and what it took the room of is back.
        await keyboard(page, 0);
        if (what === "a changed file's") await expect(note).toBeVisible();
        await expect(page.getByTestId("comment-bar")).toContainText(
          "1 comment",
        );
        // Opened again, a long comment shows where the cursor is.
        await view.getByRole("button", { name: /^Edit the comment/ }).tap();
        await expect(writing).toBeFocused();
        await keyboard(page, covered);
        await inSight(add, 0, left);
        await expect
          .poll(() =>
            writing.evaluate(
              (field) =>
                field.scrollHeight - field.scrollTop - field.clientHeight,
            ),
          )
          .toBeLessThanOrEqual(2);
      });
});
