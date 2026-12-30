import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The typed answer under council sessions 027 and 028 (docs/decisions.md: "An answer to a
// question or approval is selected, then sent"), row by row of the UX lead's state table
// (tasks/ux-lead/typed-answer-state-table.md). Only typing, pasting or editing the field, or its
// own radio, chooses the typed answer; the last explicit choice wins; Send uses the checked
// options; Enter in a field that is not the checked answer sends nothing. Each test asserts the
// final choices, the number of sends and the exact payload, on both card types and by mouse and by
// touch. On a card with two questions, the second already has an answer so that an
// accidental send would go out.

const sizes = {
  mouse: { viewport: { width: 1440, height: 900 }, hasTouch: false },
  touch: { viewport: { width: 390, height: 844 }, hasTouch: true },
} as const;

type Input = keyof typeof sizes;
type Kind = "single" | "several";
type Choice = "firstOption" | "secondOption" | "typed";

const sent = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => s.request.payload),
  );

async function setup(
  newPage: (o: (typeof sizes)[Input]) => Promise<Page>,
  kind: Kind,
  input: Input,
) {
  const page = await newPage(sizes[input]);
  await page.goto(
    kind === "single"
      ? "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question"
      : "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question-long",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  // A mouse clicks and a finger taps: the same user act.
  const press = (target: Locator) =>
    input === "touch" ? target.tap() : target.click();
  const several = kind === "several";
  const block = several ? card.locator(".qblock").nth(0) : card;
  const other = several ? card.locator(".qblock").nth(1) : undefined;
  const firstOption = block.getByRole("radio", {
    name: several ? /mdbook/ : "One",
  });
  const secondOption = block.getByRole("radio", {
    name: several ? /Docusaurus/ : "Two",
  });
  const typed = block.getByTestId("ask-option").last();
  const field = block.getByTestId("ask-text");
  // A question hides its typed radio under the label that draws its hit area.
  const pick = (scope: Locator) => scope.locator("label.opt-pick");
  const chooseTyped = () => press(pick(block));
  const send = several
    ? card.getByRole("button", { name: "Send answers" })
    : card.getByTestId("ask-send");
  const why = block.locator(".why");
  if (several) {
    await press(other!.getByRole("checkbox", { name: /Light/ }));
    // The automation scrolls to the other question at once and may tap the same spot. A finger
    // would have to swipe there; a second tap this soon is a double tap (lit/press-guard.ts).
    await page.waitForTimeout(500);
  }

  const choices = async (choice: Choice) => {
    await expect(typed).toBeChecked({ checked: choice === "typed" });
    await expect(secondOption).toBeChecked({
      checked: choice === "secondOption",
    });
    await expect(firstOption).toBeChecked({
      checked: choice === "firstOption",
    });
    if (other) {
      await expect(
        other.getByRole("checkbox", { name: /Light/ }),
      ).toBeChecked();
      await expect(other.getByTestId("ask-option").last()).not.toBeChecked();
    }
  };
  /** What the card must send for a choice, the second question included. */
  const payload = (choice: Choice, text = "") => {
    return {
      answers: [
        choice === "typed"
          ? { q: 0, picks: [], text }
          : { q: 0, picks: [choice === "secondOption" ? 1 : 0] },
        ...(several ? [{ q: 1, picks: [0] }] : []),
      ],
    };
  };
  /** Sends by the button and checks exactly one send, with exactly this payload. */
  const sendOnce = async (choice: Choice, text?: string) => {
    await choices(choice);
    await expect(send).toBeEnabled();
    await press(send);
    await expect.poll(() => sent(page)).toEqual([payload(choice, text)]);
  };
  const nothingSent = async (choice: Choice) => {
    await choices(choice);
    expect(await sent(page)).toEqual([]);
  };
  /** The state the table starts from: the field holds "Keep this" and the second choice is checked. */
  const start = async () => {
    await field.fill("Keep this");
    await press(secondOption);
    await nothingSent("secondOption");
    await expect(field).toHaveValue("Keep this");
    await expect(send).toBeEnabled();
  };
  const select = (from: number, to: number) =>
    field.evaluate(
      (el: HTMLTextAreaElement, [from, to]) => {
        el.focus();
        el.setSelectionRange(from!, to!);
      },
      [from, to],
    );
  const selection = () =>
    field.evaluate((el: HTMLTextAreaElement) =>
      el.value.slice(el.selectionStart, el.selectionEnd),
    );
  return {
    page,
    card,
    firstOption,
    secondOption,
    typed,
    field,
    send,
    why,
    other,
    pick,
    press,
    chooseTyped,
    choices,
    sendOnce,
    nothingSent,
    start,
    select,
    selection,
  };
}

/** Tabs (or Shift+Tabs) until the field has focus, so that Tab really enters it. */
async function tabTo(page: Page, field: Locator, key: "Tab" | "Shift+Tab") {
  for (let i = 0; i < 8; i++) {
    await page.keyboard.press(key);
    if (await field.evaluate((el) => el === document.activeElement)) return;
  }
  throw new Error(`${key} never reached the field`);
}

/** A finger down on a point, held, moved, and lifted. */
async function touch(
  page: Page,
  from: { x: number; y: number },
  to: { x: number; y: number },
  holdMs = 0,
) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [from],
  });
  if (holdMs) await page.waitForTimeout(holdMs);
  for (let step = 1; step <= 8; step++)
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchMove",
      touchPoints: [
        {
          x: from.x + ((to.x - from.x) * step) / 8,
          y: from.y + ((to.y - from.y) * step) / 8,
        },
      ],
    });
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await cdp.detach();
}

const centre = async (locator: Locator) => {
  const box = (await locator.boundingBox())!;
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};

/** An IME's keydown: Enter and Shift+Enter belong to the composition, not to the card. */
const composingEnter = (field: Locator, shiftKey: boolean) =>
  field.evaluate((el, shiftKey) => {
    const event = new KeyboardEvent("keydown", {
      key: "Enter",
      shiftKey,
      isComposing: true,
      bubbles: true,
      cancelable: true,
    });
    el.dispatchEvent(event);
    return event.defaultPrevented;
  }, shiftKey);

for (const kind of ["single", "several"] as const)
  for (const input of ["mouse", "touch"] as const)
    test.describe(`the typed answer, ${kind} card, by ${input}`, () => {
      // Editing the field chooses the typed answer.
      for (const act of [
        "type",
        "paste of two lines",
        "cut",
        "undo",
        "drop",
      ] as const)
        test(`${act} chooses the typed answer and sends the edited text`, async ({
          newPage,
        }) => {
          const t = await setup(newPage, kind, input);
          await t.start();
          let text = "";
          if (act === "type") {
            await t.field.focus();
            await t.page.keyboard.press("End");
            await t.page.keyboard.type("!");
            text = "Keep this!";
          } else if (act === "paste of two lines") {
            await t.select(0, 9);
            await t.page.keyboard.insertText("one\ntwo");
            text = "one two";
          } else if (act === "cut") {
            await t.select(0, 5);
            await t.page.keyboard.press("ControlOrMeta+x");
            text = "this";
          } else if (act === "undo") {
            await t.field.focus();
            await t.page.keyboard.press("End");
            await t.page.keyboard.type("!");
            await t.press(t.secondOption);
            await t.choices("secondOption");
            await t.field.focus();
            await t.page.keyboard.press("ControlOrMeta+z");
            text = "Keep this";
          } else {
            // A text drop arrives as an input event.
            await t.field.evaluate((el: HTMLTextAreaElement) => {
              el.value = "Keep this dropped";
              el.dispatchEvent(
                new InputEvent("input", {
                  inputType: "insertFromDrop",
                  bubbles: true,
                }),
              );
            });
            text = "Keep this dropped";
          }
          await expect(t.field).toHaveValue(text);
          await t.sendOnce("typed", text);
        });

      test("the first composing input chooses it, and composing Enter sends nothing", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.field.focus();
        await t.page.keyboard.press("End");
        const cdp = await t.page.context().newCDPSession(t.page);
        await cdp.send("Input.imeSetComposition", {
          text: "a",
          selectionStart: 1,
          selectionEnd: 1,
        });
        await t.choices("typed");
        for (const shift of [false, true]) {
          // The card leaves the key to the input method: it neither sends nor cancels it.
          expect(await composingEnter(t.field, shift)).toBe(false);
          await t.nothingSent("typed");
        }
        await cdp.send("Input.insertText", { text: "a" });
        await cdp.detach();
        await expect(t.field).toHaveValue("Keep thisa");
        await t.sendOnce("typed", "Keep thisa");
      });

      // Review 4b round 2: the text is the input method's while composing, and a paste keeps the
      // caret where the text went in.
      test("a line break in provisional IME text does not reach the committed answer", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.select(4, 4);
        const cdp = await t.page.context().newCDPSession(t.page);
        await cdp.send("Input.imeSetComposition", {
          text: "ni\nhao",
          selectionStart: 6,
          selectionEnd: 6,
        });
        await t.choices("typed");
        await cdp.send("Input.insertText", { text: "你好" });
        await cdp.detach();
        await expect(t.field).toHaveValue("Keep你好 this");
        await t.sendOnce("typed", "Keep你好 this");
      });

      test("a line break committed by the IME becomes a space, caret kept", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.select(4, 4);
        const cdp = await t.page.context().newCDPSession(t.page);
        await cdp.send("Input.imeSetComposition", {
          text: "xx",
          selectionStart: 2,
          selectionEnd: 2,
        });
        await cdp.send("Input.insertText", { text: "a\nb" });
        await cdp.detach();
        await expect(t.field).toHaveValue("Keepa b this");
        await t.page.keyboard.type("!");
        await expect(t.field).toHaveValue("Keepa b! this");
        await t.sendOnce("typed", "Keepa b! this");
      });

      test("a two-line paste in the middle keeps the caret where it went in", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.select(4, 4);
        await t.page.keyboard.insertText("one\ntwo");
        await expect(t.field).toHaveValue("Keepone two this");
        await t.page.keyboard.type("!");
        await expect(t.field).toHaveValue("Keepone two! this");
        await t.sendOnce("typed", "Keepone two! this");
      });

      test("deleting to empty keeps it checked; Send waits and Enter asks for text", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.select(0, 9);
        await t.page.keyboard.press("Backspace");
        await t.choices("typed");
        await expect(t.send).toBeDisabled();
        await t.page.keyboard.press("Enter");
        await expect(t.why).toHaveText("Enter an answer");
        await t.nothingSent("typed");
        // The next choice sends with no text.
        await t.press(t.secondOption);
        await expect(t.why.filter({ hasText: "Enter an answer" })).toHaveCount(
          0,
        );
        await t.sendOnce("secondOption");
      });

      // Everything that only focuses or selects leaves the second choice checked, and Enter sends nothing.
      for (const act of [
        "click",
        "drag inside",
        "drag outside",
        "double",
        "select all",
        "long press",
        "swipe",
      ] as const)
        test(`${act} on the field leaves the second choice checked; Enter prompts and Send sends the second choice`, async ({
          newPage,
        }) => {
          const t = await setup(newPage, kind, input);
          await t.start();
          const box = (await t.field.boundingBox())!;
          const at = await centre(t.field);
          if (act === "click") await t.press(t.field);
          else if (act === "double") {
            const position = { x: 20, y: 10 };
            if (input === "mouse") await t.field.dblclick({ position });
            else {
              await t.field.tap({ position });
              await t.field.tap({ position });
            }
            expect((await t.selection()).trim()).toBe("Keep");
          } else if (act === "drag inside" || act === "drag outside") {
            const x = act === "drag inside" ? box.x + 4 : box.x - 4;
            if (input === "mouse") {
              await t.page.mouse.move(box.x + box.width - 12, at.y);
              await t.page.mouse.down();
              await t.page.mouse.move(x, at.y, { steps: 6 });
              await t.page.mouse.up();
            } else {
              // Select a word by double tap, then drag from it and lift.
              await t.field.tap({ position: { x: 20, y: 10 } });
              await t.field.tap({ position: { x: 20, y: 10 } });
              await touch(t.page, { x: box.x + 20, y: at.y }, { x, y: at.y });
            }
            expect((await t.selection()).length).toBeGreaterThan(0);
          } else if (act === "select all") {
            await t.press(t.field);
            await t.page.keyboard.press("ControlOrMeta+a");
            expect(await t.selection()).toBe("Keep this");
          } else if (act === "long press") {
            if (input === "touch") await touch(t.page, at, at, 700);
            else {
              await t.page.mouse.move(at.x, at.y);
              await t.page.mouse.down();
              await t.page.waitForTimeout(700);
              await t.page.mouse.up();
            }
          } else {
            if (input === "touch")
              await touch(t.page, at, { x: at.x, y: at.y - 80 });
            else {
              await t.page.mouse.move(at.x, at.y);
              await t.page.mouse.wheel(0, 120);
            }
          }
          await t.choices("secondOption");
          await t.field.focus();
          await t.page.keyboard.press("Enter");
          await expect(t.why).toHaveText("Select this answer first");
          await t.nothingSent("secondOption");
          await t.sendOnce("secondOption");
        });

      test("Tab really enters and leaves the field, both ways, and chooses nothing", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.secondOption.focus();
        await tabTo(t.page, t.field, "Tab");
        await expect(t.field).toBeFocused();
        await t.choices("secondOption");
        await t.page.keyboard.press("Enter");
        await expect(t.why).toHaveText("Select this answer first");
        await t.page.keyboard.press("Tab");
        await expect(t.field).not.toBeFocused();
        await t.choices("secondOption");
        await tabTo(t.page, t.field, "Shift+Tab");
        await expect(t.field).toBeFocused();
        await t.choices("secondOption");
        await t.page.keyboard.press("Shift+Tab");
        await expect(t.field).not.toBeFocused();
        await t.nothingSent("secondOption");
        await t.sendOnce("secondOption");
      });

      test("Enter while it is checked sends the typed answer once", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.field.fill("Keep this");
        await t.choices("typed");
        await t.field.press("Enter");
        await expect
          .poll(() => sent(t.page))
          .toEqual([
            kind === "single"
              ? { answers: [{ q: 0, picks: [], text: "Keep this" }] }
              : {
                  answers: [
                    { q: 0, picks: [], text: "Keep this" },
                    { q: 1, picks: [0] },
                  ],
                },
          ]);
      });

      for (const checked of ["secondOption", "typed"] as const)
        test(`Shift+Enter with ${checked} checked changes nothing and sends nothing`, async ({
          newPage,
        }) => {
          const t = await setup(newPage, kind, input);
          await t.start();
          if (checked === "typed") await t.chooseTyped();
          await t.choices(checked);
          await t.select(4, 4);
          await t.page.keyboard.press("Shift+Enter");
          await expect(t.field).toHaveValue("Keep this");
          await expect(t.why.filter({ hasText: "answer" })).toHaveCount(0);
          await t.nothingSent(checked);
          await t.sendOnce(checked, "Keep this");
        });

      test("Escape keeps the choices and puts focus on the typed radio", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.field.focus();
        await t.page.keyboard.press("Escape");
        await expect(t.typed).toBeFocused();
        await t.nothingSent("secondOption");
        await expect(t.field).toHaveValue("Keep this");
        await t.sendOnce("secondOption");
      });

      for (const act of ["press", "Space", "arrow keys"] as const)
        test(`choosing an option by ${act} sends that option with no text`, async ({
          newPage,
        }) => {
          const t = await setup(newPage, kind, input);
          await t.field.fill("Keep this");
          await t.choices("typed");
          if (act === "press") await t.press(t.firstOption);
          else if (act === "Space") {
            await t.firstOption.focus();
            await t.page.keyboard.press("Space");
          } else {
            await t.typed.focus();
            await t.page.keyboard.press("ArrowUp");
          }
          const choice = act === "arrow keys" ? "secondOption" : "firstOption";
          await t.choices(choice);
          await expect(t.field).toHaveValue("Keep this");
          await t.sendOnce(choice);
        });

      test("choosing the typed radio again sends the retained text", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.chooseTyped();
        await t.sendOnce("typed", "Keep this");
      });

      test("choosing the typed radio with an empty field sends nothing until there is text", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.chooseTyped();
        await t.choices("typed");
        await expect(t.send).toBeDisabled();
        await t.field.focus();
        await t.page.keyboard.press("Enter");
        await expect(t.why).toHaveText("Enter an answer");
        await t.nothingSent("typed");
        await t.page.keyboard.type("Now");
        await t.sendOnce("typed", "Now");
      });

      // Sequences S1 to S5 of the table (S2 is "drag", S6 and S7 the rows above).
      test("S3 select Keep while the typed answer is checked, then choose the second choice once", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.field.fill("Keep this");
        await t.choices("typed");
        const position = { x: 20, y: 10 };
        if (input === "mouse") await t.field.dblclick({ position });
        else {
          await t.field.tap({ position });
          await t.field.tap({ position });
        }
        expect((await t.selection()).trim()).toBe("Keep");
        await t.choices("typed");
        await t.press(t.secondOption);
        await t.choices("secondOption");
        await t.page.waitForTimeout(400);
        await t.sendOnce("secondOption");
      });

      test("S1: type, choose the second choice, Send", async ({ newPage }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.sendOnce("secondOption");
      });

      test("S5: after choosing the second choice, typing again chooses the typed answer", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.start();
        await t.field.focus();
        await t.page.keyboard.press("End");
        await t.page.keyboard.type("!");
        await t.sendOnce("typed", "Keep this!");
      });

      test("S10: type, Shift+Enter, then Enter sends the typed answer once", async ({
        newPage,
      }) => {
        const t = await setup(newPage, kind, input);
        await t.field.fill("Keep this");
        await t.field.press("Shift+Enter");
        await expect(t.field).toHaveValue("Keep this");
        await t.nothingSent("typed");
        await t.field.press("Enter");
        await expect
          .poll(() => sent(t.page))
          .toEqual([
            kind === "single"
              ? { answers: [{ q: 0, picks: [], text: "Keep this" }] }
              : {
                  answers: [
                    { q: 0, picks: [], text: "Keep this" },
                    { q: 1, picks: [0] },
                  ],
                },
          ]);
      });
    });

// Finding 9: a swipe that starts on the typed field scrolls the card and chooses nothing.
test("a swipe across the typed field of a scrolled card keeps the chosen option", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 667, height: 375 },
    hasTouch: true,
  });
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  const second = card.getByRole("radio", { name: "Two" });
  await second.scrollIntoViewIfNeeded();
  await card.locator("label.opt").filter({ hasText: "Two" }).tap();
  await expect(second).toBeChecked();
  const field = card.getByTestId("ask-text");
  await field.scrollIntoViewIfNeeded();
  const at = await centre(field);
  await touch(page, at, { x: at.x, y: at.y - 80 });
  await page.waitForTimeout(200);
  await expect(second).toBeChecked();
  await expect(
    card.getByRole("radio", { name: /Type an answer/ }),
  ).not.toBeChecked();
  await card.getByTestId("ask-send").scrollIntoViewIfNeeded();
  await card.getByTestId("ask-send").tap();
  await expect(page.getByTestId("ask-receipt")).toHaveText("You chose Two");
});

// Each question has its own field, choice and prompt; the second question's typed answer is a
// checkbox beside other options.
for (const input of ["mouse", "touch"] as const)
  test.describe(`several questions, by ${input}`, () => {
    test("the prompt belongs to the field where Enter was pressed", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      await t.start();
      const second = t.other!.getByTestId("ask-text");
      const secondWhy = t.other!.locator(".why");
      const secondTyped = t.other!.getByTestId("ask-option").last();
      await second.fill("Feeds");
      await t.press(t.pick(t.other!));
      await expect(secondTyped).not.toBeChecked();
      for (const [field, here, there] of [
        [t.field, t.why, secondWhy],
        [second, secondWhy, t.why],
        [t.field, t.why, secondWhy],
      ] as const) {
        await t.press(field);
        await t.page.keyboard.press("Enter");
        await expect(here).toHaveText("Select this answer first");
        await expect(there).toHaveCount(0);
        await t.nothingSent("secondOption");
      }
      await t.sendOnce("secondOption");
    });

    test("the second question's field follows the rule on its own", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      await t.start();
      const second = t.other!.getByTestId("ask-text");
      const secondTyped = t.other!.getByTestId("ask-option").last();
      const secondLight = t.other!.getByRole("checkbox", { name: /Light/ });
      await second.fill("Feeds");
      await expect(secondTyped).toBeChecked();
      await t.press(t.pick(t.other!));
      await expect(secondTyped).not.toBeChecked();
      // Focus, selection, Shift+Enter and Enter leave it unchosen and send nothing.
      await t.press(second);
      await t.page.keyboard.press("ControlOrMeta+a");
      await t.page.keyboard.press("Shift+Enter");
      await expect(second).toHaveValue("Feeds");
      await expect(t.other!.locator(".why")).toHaveCount(0);
      await t.page.keyboard.press("Enter");
      await expect(t.other!.locator(".why")).toHaveText(
        "Select this answer first",
      );
      await expect(secondTyped).not.toBeChecked();
      await expect(secondLight).toBeChecked();
      await expect(t.secondOption).toBeChecked();
      expect(await sent(t.page)).toEqual([]);
      // Its own checkbox chooses the retained text; the first question is untouched.
      await t.press(t.pick(t.other!));
      await expect(secondTyped).toBeChecked();
      await expect(t.secondOption).toBeChecked();
      await t.press(t.send);
      await expect
        .poll(() => sent(t.page))
        .toEqual([
          {
            answers: [
              { q: 0, picks: [1] },
              { q: 1, picks: [0], text: "Feeds" },
            ],
          },
        ]);
    });

    test("Shift+Enter after the caret in Keep changes nothing (review 4b, finding 1)", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      await t.start();
      await t.press(t.field);
      await t.select(4, 4);
      await t.page.keyboard.press("Shift+Enter");
      await expect(t.field).toHaveValue("Keep this");
      await t.nothingSent("secondOption");
      await t.sendOnce("secondOption");
    });

    /** S1's choice on the card of several questions, with "Feeds" kept but unchosen in Q2. */
    const feeds = async (t: Awaited<ReturnType<typeof setup>>) => {
      await t.start();
      const field = t.other!.getByTestId("ask-text");
      const typed = t.other!.getByTestId("ask-option").last();
      await field.fill("Feeds");
      await t.press(t.pick(t.other!));
      await expect(typed).not.toBeChecked();
      return { field, typed, why: t.other!.locator(".why") };
    };
    const secondOption = {
      answers: [
        { q: 0, picks: [1] },
        { q: 1, picks: [0] },
      ],
    };

    test("M3: a choice in the card clears the prompt", async ({ newPage }) => {
      const t = await setup(newPage, "several", input);
      const q2 = await feeds(t);
      await t.press(t.field);
      await t.page.keyboard.press("Enter");
      await t.press(q2.field);
      await t.page.keyboard.press("Enter");
      await expect(q2.why).toHaveText("Select this answer first");
      const light = t.other!.getByRole("checkbox", { name: /Light/ });
      await t.press(light);
      await t.press(light);
      await expect(t.card.locator(".why")).toHaveCount(0);
      await t.sendOnce("secondOption");
    });

    test("M4: Shift+Enter in the second field sends nothing", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      const q2 = await feeds(t);
      await t.press(q2.field);
      await t.page.keyboard.press("Shift+Enter");
      await expect(q2.field).toHaveValue("Feeds");
      await expect(t.card.locator(".why")).toHaveCount(0);
      await t.nothingSent("secondOption");
      await expect(q2.typed).not.toBeChecked();
      await t.sendOnce("secondOption");
    });

    test("M5: Tab from the first field into the second and out", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      const q2 = await feeds(t);
      await t.press(t.field);
      await tabTo(t.page, q2.field, "Tab");
      await expect(q2.field).toBeFocused();
      await t.nothingSent("secondOption");
      await t.page.keyboard.press("Tab");
      await expect(q2.field).not.toBeFocused();
      await expect(q2.typed).not.toBeChecked();
      await t.nothingSent("secondOption");
      await t.sendOnce("secondOption");
    });

    test("M5 and Escape: focus goes to that question's typed radio", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      const q2 = await feeds(t);
      await t.press(q2.field);
      await t.page.keyboard.press("Escape");
      await expect(q2.typed).toBeFocused();
      await expect(q2.typed).not.toBeChecked();
      await t.sendOnce("secondOption");
    });

    test("M6 and M7: typing in the second field checks its box; unchecking keeps the text unsent", async ({
      newPage,
    }) => {
      for (const uncheck of [false, true]) {
        const t = await setup(newPage, "several", input);
        const q2 = await feeds(t);
        await q2.field.focus();
        await t.page.keyboard.press("End");
        await t.page.keyboard.type("!");
        await expect(q2.typed).toBeChecked();
        await expect(t.secondOption).toBeChecked();
        await expect(
          t.other!.getByRole("checkbox", { name: /Light/ }),
        ).toBeChecked();
        if (uncheck) {
          await t.press(t.pick(t.other!));
          await expect(q2.typed).not.toBeChecked();
          await expect(q2.field).toHaveValue("Feeds!");
        }
        expect(await sent(t.page)).toEqual([]);
        await t.press(t.send);
        await expect
          .poll(() => sent(t.page))
          .toEqual([
            uncheck
              ? secondOption
              : {
                  answers: [
                    { q: 0, picks: [1] },
                    { q: 1, picks: [0], text: "Feeds!" },
                  ],
                },
          ]);
        await t.page.context().close();
      }
    });

    test("M8: Enter in a checked field while the other question is unanswered sends nothing", async ({
      newPage,
    }) => {
      const t = await setup(newPage, "several", input);
      const light = t.other!.getByRole("checkbox", { name: /Light/ });
      await t.press(light);
      await expect(light).not.toBeChecked();
      await t.field.fill("Keep this");
      await t.field.press("Enter");
      await expect(t.card).toContainText("1 of 2 answered");
      await expect(t.card.locator(".why")).toHaveCount(0);
      await expect(t.typed).toBeChecked();
      expect(await sent(t.page)).toEqual([]);
    });
  });

test("a ticked choice of a question card shows its tick, and nothing moves", async ({
  newPage,
}) => {
  const page = await newPage(sizes.mouse);
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question-long",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const block = page.getByTestId("ask-card").locator(".qblock").nth(1);
  const box = block.getByRole("checkbox", { name: /Light/ });
  await expect(box).not.toBeChecked();
  const before = await box.boundingBox();
  await box.click();
  await expect(box).toBeChecked();
  // The blue of a choice, with the tick in it, in the place and size of the empty box.
  const look = await box.evaluate((element) => {
    const style = getComputedStyle(element);
    const probe = element.ownerDocument.createElement("i");
    probe.style.color = "var(--accent)";
    element.after(probe);
    const accent = getComputedStyle(probe).color;
    probe.remove();
    return {
      filled: style.backgroundColor === accent,
      tick: style.backgroundImage.startsWith("url("),
      edge: style.borderTopWidth,
      above: style.marginTop,
    };
  });
  expect(look).toEqual({ filled: true, tick: true, edge: "0px", above: "0px" });
  expect(await box.boundingBox()).toEqual(before);
});
