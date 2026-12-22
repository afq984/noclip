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
  card.getByTestId("ask-option").filter({ hasText: name });
const sendButton = (card: Locator) => card.locator(".ask-actions .btn-primary");

const approval = "/a/devbox/approval?mock=1";
const permission = "/a/devbox/permission?mock=1";
const bash = "/a/devbox/permission?mock=1&scenario=exact-bash";
const single = "/a/devbox/question?mock=1";
const several = "/a/devbox/question?mock=1&scenario=exact-question";

for (const input of inputs)
  test.describe(`by ${input}`, () => {
    // Review 4c round 3, finding 2: Send pressed for one answer, another chosen by key.
    for (const c of [
      {
        name: "screen approval",
        path: approval,
        first: "y",
        then: "p",
        payload: { option: "2" },
      },
      {
        name: "screen permission",
        path: permission,
        first: "1",
        then: "2",
        payload: { option: "2" },
      },
    ])
      test(`${c.name}: a key that changes the answer under a press on Send cancels it`, async ({
        newPage,
      }) => {
        const { page, card } = await open(newPage, input, c.path);
        await card.locator(".ask-head").focus();
        await page.keyboard.press(c.first);
        const send = sendButton(card);
        await expect(send).toBeEnabled();
        await split(page, input, await middle(send), () =>
          page.keyboard.press(c.then),
        );
        await quiet(page);
        // A fresh press sends what is now chosen.
        await split(page, input, await middle(send));
        await delivers(page, c.payload);
      });

    test("a press on a disabled Send stays dead when a key enables it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, approval);
      const send = sendButton(card);
      await expect(send).toBeDisabled();
      // Focus goes to the head after the press: a press on a disabled button focuses nothing.
      await split(page, input, await middle(send), async () => {
        await card.locator(".ask-head").focus();
        await page.keyboard.press("p");
      });
      await expect(send).toBeEnabled();
      await quiet(page);
    });

    test("exact approval: another option chosen by key under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, bash);
      const yes = option(card, "Yes");
      await yes.click();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await option(card, "No").focus();
        await page.keyboard.press("Space");
      });
      await quiet(page);
    });

    test("exact approval: a reason edited under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, bash);
      await option(card, "No").click();
      const reason = card.getByTestId("ask-reason");
      await reason.fill("why");
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await reason.focus();
        await page.keyboard.type("!");
      });
      await quiet(page);
      await split(page, input, await middle(send));
      await delivers(page, { option: "deny", reason: "why!" });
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
      await delivers(page, { option: "3", text: "Keep this!" });
    });

    test("several questions: a box checked by key under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, several);
      await card.getByRole("radio", { name: /Hugo/ }).check();
      await card.getByRole("checkbox", { name: /Search/ }).check();
      const send = sendButton(card);
      const dark = card.getByRole("checkbox", { name: /Dark mode/ });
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
      const { page, card } = await open(newPage, input, approval);
      await option(card, "Approve once").click();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await page.evaluate(() =>
          window.__mockHub!.patchAsk({ id: "dlg_next" }, "devbox", "approval"),
        );
        await expect(card).toHaveAttribute("data-dialog", "dlg_next");
      });
      await quiet(page);
    });

    // Finding 3: a control that moved away and back, or was disabled and enabled again.
    test("a press on an option that scrolls away is dead, also when it scrolls back", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, bash, {
        width: 667,
        height: 375,
      });
      const no = option(card, "No");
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
        await expect(card.getByTestId("ask-reason")).toHaveCount(0);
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
      const astro = option(card, "").first();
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
      await expect(astro).toBeChecked();
      await quiet(page);
    });

    test("a press on Send is dead once Send was disabled, also when it is enabled again", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, bash);
      await option(card, "Yes").click();
      const send = sendButton(card);
      for (const state of ["unknown", "sending"] as const) {
        await split(page, input, await middle(send), async () => {
          for (const [next, usable] of [
            [state, false],
            ["pending", true],
          ] as const) {
            await page.evaluate(
              (next) => window.__mockHub!.patchAsk({ state: next }),
              next,
            );
            await expect(send)[usable ? "toBeEnabled" : "toBeDisabled"]();
          }
        });
        await quiet(page);
      }
      await split(page, input, await middle(send));
      await delivers(page, { option: "allow" });
    });

    test("a cancelled pointer presses nothing", async ({ newPage }) => {
      const { page, card } = await open(newPage, input, approval);
      await option(card, "Approve once").click();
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

    test("an ordinary press sends once, also through a redraw that changes nothing", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input, approval);
      await split(page, input, await middle(option(card, "Always approve")));
      await expect(option(card, "Always approve")).toHaveAttribute(
        "aria-checked",
        "true",
      );
      await split(page, input, await middle(sendButton(card)), () =>
        page.evaluate(() =>
          window.__mockHub!.patchAsk({}, "devbox", "approval"),
        ),
      );
      await delivers(page, { option: "2" });
    });

    // Finding 3: a control that arrives under a resting finger or button is not pressed.
    for (const c of [
      {
        name: "Esc",
        path: approval,
        control: (card: Locator) =>
          card.getByRole("button", { name: /^Send Escape/ }),
      },
      {
        name: "Answer at the terminal",
        path: bash,
        control: (card: Locator) => card.getByTestId("ask-release"),
      },
      {
        name: "an option",
        path: approval,
        control: (card: Locator) => option(card, "Always approve"),
      },
    ])
      test(`${c.name} arriving under a press is not pressed`, async ({
        newPage,
      }) => {
        const { page, card } = await open(newPage, input, c.path);
        const at = await middle(c.control(card));
        const [term, ask] = await page.evaluate(() => {
          const name = location.pathname.split("/").pop()!;
          const agent = window
            .__mockHub!.inspect()
            .agents.find((a) => a.term === name && a.m === "devbox")!;
          return [name, agent.ask!] as const;
        });
        await page.evaluate(
          (term) => window.__mockHub!.patchAsk(null, "devbox", term),
          term,
        );
        await expect(card).toHaveCount(0);
        await split(page, input, at, async () => {
          await page.evaluate(
            ([term, ask]) =>
              window.__mockHub!.patchAsk(
                { ...ask, id: `${ask.id}_again` },
                "devbox",
                term,
              ),
            [term, ask] as const,
          );
          await expect(card).toBeVisible();
          await expect(c.control(card)).toBeVisible();
        });
        await page.waitForTimeout(250);
        expect(await sent(page)).toEqual([]);
        await expect(card).toHaveAttribute("data-dialog", `${ask.id}_again`);
        for (const box of await card.getByTestId("ask-option").all())
          await expect(box).not.toHaveAttribute("aria-checked", "true");
      });

    test("Dismiss and Cancel arriving under a press are not pressed", async ({
      newPage,
    }) => {
      // Dismiss: the notice of a refused Esc.
      const { page, card } = await open(newPage, input, approval);
      await page.evaluate(() =>
        window.__mockHub!.inputFailure("screen_changed"),
      );
      const escape = card.getByRole("button", { name: /^Send Escape/ });
      await escape.click();
      const dismiss = card.getByRole("button", { name: "Dismiss" });
      const at = await middle(dismiss);
      await dismiss.click();
      await expect(dismiss).toHaveCount(0);
      await split(page, input, at, async () => {
        await escape.focus();
        await page.keyboard.press("Enter");
        await expect(dismiss).toBeVisible();
      });
      await expect(dismiss).toBeVisible();
      // Cancel: an answer held while offline.
      const held = await open(newPage, input, approval);
      await held.page.evaluate(() => window.__mockHub!.online(false));
      await option(held.card, "Approve once").click();
      await sendButton(held.card).click();
      const cancel = held.card.getByRole("button", {
        name: "Cancel",
        exact: true,
      });
      const place = await middle(cancel);
      await cancel.click();
      await expect(cancel).toHaveCount(0);
      await option(held.card, "Approve once").click();
      await split(held.page, input, place, async () => {
        await sendButton(held.card).focus();
        await held.page.keyboard.press("Enter");
        await expect(cancel).toBeVisible();
      });
      await expect(cancel).toBeVisible();
    });
  });

// Keyboard activation and scripts start with no press: they work as before.
test("keyboard and script activation of Send and options still work", async ({
  newPage,
}) => {
  const { page, card } = await open(newPage, "mouse", approval);
  // A click with no pointer behind it.
  await option(card, "Reject").evaluate((el: HTMLElement) => el.click());
  await expect(option(card, "Reject")).toHaveAttribute("aria-checked", "true");
  await sendButton(card).focus();
  await page.keyboard.press("Enter");
  await delivers(page, { option: "3" });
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
  const { page, card } = await open(newPage, "mouse", approval);
  await accessibilityAction(option(card, "Always approve"));
  await expect(option(card, "Always approve")).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await accessibilityAction(sendButton(card));
  await delivers(page, { option: "2" });

  const other = await open(newPage, "mouse", several);
  const hugo = other.card.getByRole("radio", { name: /Hugo/ });
  const search = other.card.getByRole("checkbox", { name: /Search/ });
  await accessibilityAction(hugo);
  await accessibilityAction(search);
  await expect(hugo).toBeChecked();
  await expect(search).toBeChecked();
  await accessibilityAction(sendButton(other.card));
  await delivers(other.page, {
    answers: [
      { q: 0, picks: [1] },
      { q: 1, picks: [0] },
    ],
  });
});

test("a press keeps nothing once it is clicked or cancelled", async ({
  newPage,
}) => {
  const { page, card } = await open(newPage, "mouse", approval);
  const holds = () =>
    page.evaluate(() => {
      const host = document.querySelector("hub-ask") as unknown as {
        press?: { control?: Element };
      };
      return !!host.press?.control;
    });
  const reject = option(card, "Reject");
  await reject.click();
  await expect.poll(holds).toBe(false);
  const at = await middle(reject);
  await page.mouse.move(at.x, at.y);
  await page.mouse.down();
  expect(await holds()).toBe(true);
  await page.evaluate(() =>
    window.dispatchEvent(new PointerEvent("pointercancel", { pointerId: 1 })),
  );
  expect(await holds()).toBe(false);
  // A click that still comes from the cancelled press does nothing.
  await option(card, "Approve once").dispatchEvent("click", { detail: 1 });
  await page.mouse.up();
  await expect(reject).toHaveAttribute("aria-checked", "true");
});
