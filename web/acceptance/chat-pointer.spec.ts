import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";
import type { ChatMessage } from "../shared/chat.ts";

// The question card in the transcript follows the approval card's rule for a pointer
// (web/lit/press-guard.ts): a press counts only if it began on the same usable control with the
// same choice and text. Every case splits a press, or taps twice, and checks what was answered.

const inputs = ["mouse", "touch"] as const;
type Input = (typeof inputs)[number];
type Point = { x: number; y: number };

const single = "Open the draft now?";
const several: ChatMessage = {
  msg: "msg_9999999999999999",
  seq: 900,
  createdAt: 1_900_000_000_000,
  dir: "in",
  thread: "thr_aaaaaaaaaaaaaaaa",
  peer: { addr: "local/builder", label: "builder" },
  conversation: "claude/builder",
  body: "Which extras?",
  attachments: [],
  autoReply: false,
  awaitsReply: true,
  delivery: { state: "read", cancellable: false },
  question: {
    question: "Which extras?",
    options: [
      { label: "Search", hint: "A static index" },
      { label: "Dark mode" },
      { label: "Versioned docs" },
    ],
    multiSelect: true,
    allowText: true,
    state: "open",
  },
};

async function open(
  newPage: (o: object) => Promise<Page>,
  input: Input,
  size: { width: number; height: number } = { width: 1280, height: 800 },
  question: string = single,
) {
  const page = await newPage({ viewport: size, hasTouch: input === "touch" });
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator(".chat--ask")).toHaveCount(1);
  if (question !== single)
    await page.evaluate(
      (row) => window.__mockHub!.appendChat(row),
      several as ChatMessage,
    );
  const card = page.locator(".chat--ask").filter({ hasText: question });
  await expect(card).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  return { page, card };
}

const option = (card: Locator, at: number) =>
  card.getByTestId("chat-option").nth(at);
const sendButton = (card: Locator) => card.getByTestId("chat-send");
const receipts = (page: Page) =>
  page.locator(".chat-answer-receipt").allInnerTexts();

const middle = async (target: Locator): Promise<Point> => {
  await target.scrollIntoViewIfNeeded();
  const box = (await target.boundingBox())!;
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};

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
  expect(await receipts(page)).toEqual([]);
}
async function answered(page: Page, chose: string) {
  await expect.poll(async () => (await receipts(page)).length).toBe(1);
  expect((await receipts(page))[0]).toContain(chose);
}

for (const input of inputs)
  test.describe(`by ${input}`, () => {
    test("a number key that changes the choice under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input);
      await option(card, 1).check();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await option(card, 1).focus();
        await page.keyboard.press("1");
      });
      await expect(option(card, 0)).toBeChecked();
      await quiet(page);
      await split(page, input, await middle(send));
      await answered(page, "Open it now");
    });

    test("a box checked by key under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(
        newPage,
        input,
        undefined,
        "Which extras?",
      );
      await option(card, 0).check();
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await option(card, 1).focus();
        await page.keyboard.press("Space");
      });
      await quiet(page);
    });

    test("a press on a disabled Send stays dead when a key enables it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input);
      const send = sendButton(card);
      await expect(send).toBeDisabled();
      await split(page, input, await middle(send), async () => {
        await option(card, 0).focus();
        await page.keyboard.press("2");
      });
      await expect(send).toBeEnabled();
      await quiet(page);
    });

    test("text edited under a press on Send cancels it", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input);
      const field = card.getByTestId("chat-text");
      await field.fill("Later");
      const send = sendButton(card);
      await split(page, input, await middle(send), async () => {
        await field.focus();
        await page.keyboard.press("End");
        await page.keyboard.type("!");
      });
      await quiet(page);
    });

    test("Send moved by new messages under a press is not pressed", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input);
      await option(card, 0).check();
      const send = sendButton(card);
      const at = await middle(send);
      await split(page, input, at, async () => {
        await page.getByTestId("transcript").evaluate((el) => {
          el.scrollTop -= 40;
        });
        await page.waitForTimeout(100);
        await page.getByTestId("transcript").evaluate((el) => {
          el.scrollTop += 40;
        });
        await page.waitForTimeout(100);
      });
      await quiet(page);
    });

    test("an ordinary press chooses, and another sends once", async ({
      newPage,
    }) => {
      const { page, card } = await open(newPage, input);
      await split(page, input, await middle(option(card, 1)));
      await expect(option(card, 1)).toBeChecked();
      await split(page, input, await middle(sendButton(card)));
      await answered(page, "Wait");
    });
  });

test("keyboard and script activation still choose and send", async ({
  newPage,
}) => {
  const { page, card } = await open(newPage, "mouse");
  await option(card, 0).evaluate((el: HTMLElement) => el.click());
  await sendButton(card).focus();
  await page.keyboard.press("Enter");
  await answered(page, "Open it now");
});

const sizes = [
  { width: 390, height: 844 },
  { width: 375, height: 667 },
  { width: 390, height: 568 },
  { width: 360, height: 640 },
  { width: 844, height: 390 },
  { width: 667, height: 375 },
  { width: 1280, height: 720 },
  { width: 1440, height: 900 },
];
// Not 667x250: the transcript there is 40 px tall, less than the card's pinned Send, so no option
// can be seen or tapped.

/** Choosing changes nothing in the card's layout, but the browser scrolls a radio clipped at the
 * transcript's top into view: Send may move down, away from the option tapped, never up. */
function stays(now: number[], was: number[], cell: string) {
  expect([now[0], now[2], now[3]], cell).toEqual([was[0], was[2], was[3]]);
  expect(now[1], cell).toBeGreaterThanOrEqual(was[1]!);
}

for (const question of [single, "Which extras?"])
  for (const size of sizes)
    for (const input of inputs)
      test(`${question} ${size.width}x${size.height} by ${input}: two taps on an option never send`, async ({
        newPage,
      }) => {
        test.setTimeout(120_000);
        const { page, card } = await open(newPage, input, size, question);
        const count = await card.getByTestId("chat-option").count();
        const box = question !== single;
        const tapped = new Set<number>();
        let under = 0;
        const tap = (at: Point) =>
          input === "touch"
            ? page.touchscreen.tap(at.x, at.y)
            : page.mouse.click(at.x, at.y);
        const read = () =>
          card.evaluate(async (el) => {
            await new Promise((done) =>
              requestAnimationFrame(() => setTimeout(done)),
            );
            const r = el
              .querySelector('[data-testid="chat-send"]')!
              .getBoundingClientRect();
            return {
              send: [r.x, r.y, r.width, r.height].map(Math.round),
              chosen: [...el.querySelectorAll<HTMLInputElement>("input")].map(
                (i) => i.checked,
              ),
            };
          });
        for (let before = -1; before < count; before++)
          for (let target = 0; target < count; target++)
            for (const where of ["low", "high"] as const) {
              // Every choice cleared, then the earlier one, with no pointer.
              await card.evaluate((el, before) => {
                const host = el.closest("hub-chat-message")!;
                Object.assign(host, { choices: before < 0 ? [] : [before] });
                // A new use of the card: no double of the last tap (lit/press-guard.ts).
                window.dispatchEvent(new WheelEvent("wheel"));
              }, before);
              await read();
              const at = await card.evaluate(
                (el, [target, where]) => {
                  const label =
                    el.querySelectorAll<HTMLElement>("label.opt")[
                      target as number
                    ]!;
                  const log = el.closest<HTMLElement>(
                    '[data-testid="transcript"]',
                  )!;
                  const actions = el.querySelector(".ask-actions")!;
                  const send = el
                    .querySelector('[data-testid="chat-send"]')!
                    .getBoundingClientRect();
                  const top = () => label.getBoundingClientRect().top;
                  const foot = () => label.getBoundingClientRect().bottom;
                  if (where === "high")
                    log.scrollTop +=
                      top() - log.getBoundingClientRect().top - 8;
                  else {
                    // First to the transcript's foot, so that the actions pin; then up until the
                    // option's foot is just under them.
                    log.scrollTop +=
                      foot() - log.getBoundingClientRect().bottom;
                    log.scrollTop +=
                      foot() - actions.getBoundingClientRect().top - 2;
                  }
                  const r = label.getBoundingClientRect();
                  const x = Math.min(
                    Math.max(send.x + send.width / 2, r.left + 4),
                    r.right - 4,
                  );
                  for (const y of [
                    r.bottom - 4,
                    r.top + r.height / 2,
                    r.top + 4,
                  ]) {
                    const hit = document.elementFromPoint(x, y);
                    if (hit && label.contains(hit))
                      return {
                        x,
                        y,
                        under: foot() > actions.getBoundingClientRect().top,
                      };
                  }
                  return null;
                },
                [target, where] as const,
              );
              if (!at) continue;
              tapped.add(target);
              if (at.under) under++;
              const cell = `after ${before}, option ${target}, ${where}`;
              const was = await read();
              await tap(at);
              const one = await read();
              expect(one.chosen[target], cell).toBe(
                !(box && was.chosen[target]),
              );
              stays(one.send, was.send, `${cell}: one tap`);
              await tap(at);
              const two = await read();
              stays(two.send, was.send, `${cell}: two taps`);
              if (!box) expect(two.chosen, cell).toEqual(one.chosen);
              expect(await receipts(page), cell).toEqual([]);
            }
        expect(tapped.size, "every option was tapped").toBe(count);
        expect(
          under,
          "options tapped beside the pinned actions",
        ).toBeGreaterThan(0);
      });

test("a held number key toggles a box once", async ({ newPage }) => {
  const { page, card } = await open(
    newPage,
    "mouse",
    undefined,
    "Which extras?",
  );
  await option(card, 0).focus();
  // A second down with no up between is the key repeating.
  for (let i = 0; i < 4; i++) await page.keyboard.down("2");
  await page.keyboard.up("2");
  await expect(option(card, 1)).toBeChecked();
});
