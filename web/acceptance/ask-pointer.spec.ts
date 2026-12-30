import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// A pointer acts only by a press that began on the same control, usable, with the same card and
// the same answer (the pointer's form of council session 029's Space rule): what a key, a redraw or
// a new card changes between down and up cancels it. Every case splits the press into down, a
// change, and up, by mouse and by touch, and checks the exact payload or that nothing was sent.

const inputs = ["mouse", "touch"] as const;
type Input = (typeof inputs)[number];
type Point = { x: number; y: number };

const sent = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => s.request.payload),
  );

async function open(
  newPage: (o: object) => Promise<Page>,
  input: Input,
  path: string,
  size: { width: number; height: number } = { width: 1280, height: 800 },
) {
  const page = await newPage({ viewport: size, hasTouch: input === "touch" });
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  return { page, card };
}

const middle = async (target: Locator): Promise<Point> => {
  const box = (await target.boundingBox())!;
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};

/** A finger or button goes down at a point, something happens, and it lifts there. */
async function split(
  page: Page,
  input: Input,
  at: Point,
  between: () => Promise<unknown> = async () => {},
) {
  if (input === "mouse") {
    await page.mouse.move(at.x, at.y);
    await page.mouse.down();
    await between();
    await page.mouse.up();
    return;
  }
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [at],
  });
  await between();
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await cdp.detach();
}

async function quiet(page: Page) {
  await page.waitForTimeout(250);
  expect(await sent(page)).toEqual([]);
}
async function delivers(page: Page, payload: object) {
  await expect.poll(() => sent(page)).toEqual([payload]);
  await page.waitForTimeout(150);
  expect(await sent(page)).toEqual([payload]);
}

const option = (card: Locator, name: string) =>
  card.getByRole("radio", { name });
const single =
  "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question";
const several = single + "-long";
const sendButton = (card: Locator) => card.locator(".ask-actions .btn-primary");

for (const input of inputs)
  test.describe(`by ${input}`, () => {
    // Review 4c round 3, finding 2: Send pressed for one answer, another chosen by key.
    test("a key that changes the answer under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      await option(card, "One").check();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await option(card, "One").focus();
        await page.keyboard.press("ArrowDown");
      });
      await quiet(page);
      await split(page, input, await middle(send));
      await delivers(page, { answers: [{ q: 0, picks: [1] }] });
    });
    test("a press on a disabled Send stays dead when a key enables it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      const send = sendButton(card);
      await expect(send).toBeDisabled();
      await split(page, input, await middle(send), async () => {
        await option(card, "One").focus();
        await page.keyboard.press("Space");
      });
      await expect(send).toBeEnabled();
      await quiet(page);
    });

    test("single question: typed text edited under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      const field = card.getByTestId("ask-text");
      await field.fill("Keep this");
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await field.focus();
        await page.keyboard.press("End");
        await page.keyboard.type("!");
      });
      await quiet(page);
      await split(page, input, await middle(send));
      await delivers(page, {
        answers: [{ q: 0, picks: [], text: "Keep this!" }],
      });
    });

    test("several questions: a box checked by key under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, several);
      await card.getByRole("radio", { name: /Docusaurus/ }).check();
      await card.getByRole("checkbox", { name: /Light/ }).check();
      const send = sendButton(card);
      const dark = card.getByRole("checkbox", { name: /Dark/ });
      await split(page, input, await middle(send), async () => {
        await dark.focus();
        await page.keyboard.press("Space");
      });
      await quiet(page);
      await split(page, input, await middle(send));
      await delivers(page, {
        answers: [
          { q: 0, picks: [1] },
          { q: 1, picks: [0, 1] },
        ],
      });
    });

    test("a card replaced under a press on Send gets nothing from it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      await option(card, "One").click();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await page.evaluate(() =>
          window.__mockHub!.boxScene("a-scenario", {
            questions: [
              {
                kind: "ask",
                id: "dlg_next",
                since: 0,
                parts: [{ question: "Next?", options: [{ label: "Yes" }] }],
              },
            ],
          }),
        );
        await expect(card).toHaveAttribute("data-dialog", "dlg_next");
      });
      await quiet(page);
    });

    // Finding 3: a control that moved away and back, or was disabled and enabled again.
    test("a press on an option that scrolls away is dead, also when it scrolls back", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, several, {
        width: 667,
        height: 375,
      });
      const no = card.getByRole("checkbox", { name: "Dark" });
      await no.scrollIntoViewIfNeeded();
      const at = await middle(no);
      const scroll = async (by: number) => {
        await card.evaluate((el, by) => {
          el.scrollTop += by;
        }, by);
        await page.waitForTimeout(100);
      };
      const top = await card.evaluate((el) => el.scrollTop);
      expect(top).toBeGreaterThan(5);
      for (const moves of [[-6], [-30, 30]]) {
        await split(page, input, at, async () => {
          for (const by of moves) await scroll(by);
        });
        await expect(no).not.toBeChecked();
        await card.evaluate((el, top) => {
          el.scrollTop = top;
        }, top);
        await page.waitForTimeout(100);
      }
    });

    test("a press on an option partly under the actions chooses it", async ({
      newPage,
    }) => {
      // Its input takes focus and the card scrolls to it in the middle of the click.
      const { page, card } = await open(newPage, input, several, {
        width: 667,
        height: 250,
      });
      const mdbook = card.getByRole("radio", { name: /mdbook/ });
      const row = card.locator("label.opt").first();
      // The first row, with only its top above the actions and its radio wholly behind them.
      await card.evaluate((el) => {
        const first = el.querySelector("label.opt")!.getBoundingClientRect();
        const actions = el.querySelector(".ask-actions")!;
        el.scrollTop += first.top - (actions.getBoundingClientRect().top - 8);
      });
      const box = (await row.boundingBox())!;
      const actions = (await card.getByTestId("ask-actions").boundingBox())!;
      expect(box.y + box.height).toBeGreaterThan(actions.y);
      await split(page, input, { x: box.x + 40, y: actions.y - 4 });
      await expect(mdbook).toBeChecked();
      await quiet(page);
    });

    test("a press on Send is dead once Send was disabled, also when it is enabled again", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      await option(card, "One").click();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        const field = card.getByTestId("ask-text");
        await field.fill("new");
        await field.fill("");
        await expect(send).toBeDisabled();
        await field.fill("new");
        await expect(send).toBeEnabled();
      });
      await quiet(page);
      await split(page, input, await middle(send));
      await delivers(page, { answers: [{ q: 0, picks: [], text: "new" }] });
    });

    test("a cancelled pointer presses nothing", async ({ newPage }) => {
      const { page, card } = await open(newPage, input, single);
      await option(card, "One").click();
      await split(page, input, await middle(sendButton(card)), () =>
        page.evaluate(() => {
          for (let pointerId = 0; pointerId < 20; pointerId++)
            window.dispatchEvent(
              new PointerEvent("pointercancel", { pointerId }),
            );
        }),
      );
      await quiet(page);
    });

    test("an option arriving under a press is not chosen", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      const at = await middle(option(card, "Two"));
      const questions = await page.evaluate(() => {
        const hub = window.__mockHub!;
        const questions = hub
          .inspect()
          .agents.find((a) => a.term === "a-scenario")!.questions!;
        hub.boxScene("a-scenario", { questions: [] });
        return questions;
      });
      await expect(card).toHaveCount(0);
      await split(page, input, at, async () => {
        await page.evaluate(
          (q) => window.__mockHub!.boxScene("a-scenario", { questions: q }),
          questions,
        );
        await expect(option(card, "Two")).toBeVisible();
        await expect.poll(() => middle(option(card, "Two"))).toEqual(at);
      });
      await quiet(page);
      for (const pick of await card.getByRole("radio").all())
        await expect(pick).not.toBeChecked();
    });

    test("an ordinary press sends once, also through a redraw that changes nothing", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, single);
      await split(page, input, await middle(option(card, "Two")));
      await expect(option(card, "Two")).toBeChecked();
      await split(page, input, await middle(sendButton(card)), () =>
        page.evaluate(() => window.__mockHub!.boxScene("a-scenario", {})),
      );
      await delivers(page, { answers: [{ q: 0, picks: [1] }] });
    });
  });

// Keyboard activation and scripts start with no press: they work as before.
test("keyboard and script activation of Send and options still work", async ({
  newPage,
}) => {
  const { page, card } = await open(newPage, "mouse", single);
  // A click with no pointer behind it.
  await option(card, "One").evaluate((el: HTMLElement) => el.click());
  await expect(option(card, "One")).toBeChecked();
  await sendButton(card).focus();
  await page.keyboard.press("Enter");
  await delivers(page, { answers: [{ q: 0, picks: [0] }] });
});

/** What Chromium's accessibility action dispatches (Blink's DispatchSimulatedClick for
 * kFromAccessibility): the mouse pointer's down and up on the element, then a click with
 * `detail` 1. */
const accessibilityAction = (target: Locator) =>
  target.evaluate((el) => {
    const box = el.getBoundingClientRect();
    const at = {
      bubbles: true,
      cancelable: true,
      composed: true,
      clientX: box.x + box.width / 2,
      clientY: box.y + box.height / 2,
      button: 0,
    };
    const mouse = {
      ...at,
      pointerId: 1,
      pointerType: "mouse",
      isPrimary: true,
    };
    el.dispatchEvent(new PointerEvent("pointerdown", { ...mouse, buttons: 1 }));
    el.dispatchEvent(new MouseEvent("mousedown", { ...at, buttons: 1 }));
    el.dispatchEvent(new PointerEvent("pointerup", mouse));
    el.dispatchEvent(new MouseEvent("mouseup", at));
    el.dispatchEvent(
      new PointerEvent("click", { ...mouse, buttons: 1, detail: 1 }),
    );
  });

test("the accessibility action chooses and sends", async ({ newPage }) => {
  const other = await open(newPage, "mouse", several);
  const docusaurus = other.card.getByRole("radio", { name: /Docusaurus/ });
  const light = other.card.getByRole("checkbox", { name: /Light/ });
  await accessibilityAction(docusaurus);
  await accessibilityAction(light);
  await expect(docusaurus).toBeChecked();
  await expect(light).toBeChecked();
  await accessibilityAction(sendButton(other.card));
  await delivers(other.page, {
    answers: [
      { q: 0, picks: [1] },
      { q: 1, picks: [0] },
    ],
  });
});

test("a press serves one click, and a cancelled one none", async ({
  newPage,
}) => {
  const { page, card } = await open(newPage, "mouse", several);
  const light = card.getByRole("checkbox", { name: /Light/ });
  await light.click();
  await expect(light).toBeChecked();
  // A second click with no new press would uncheck the box.
  await page.waitForTimeout(50);
  await light.dispatchEvent("click", { detail: 1 });
  await expect(light).toBeChecked();
  const at = await middle(light);
  await page.mouse.move(at.x, at.y);
  await page.mouse.down();
  await page.evaluate(() =>
    window.dispatchEvent(new PointerEvent("pointercancel", { pointerId: 1 })),
  );
  await page.mouse.up();
  await page.waitForTimeout(100);
  await expect(light).toBeChecked();
});
