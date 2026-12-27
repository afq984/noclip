import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// A tap on a text field brings up a phone's keyboard, which can shrink the page and bring Send to
// where the field was. With an answer already chosen, a second tap there must not send it
// (docs/design/ux.md §6.3). Every keyboard height is tried, so that one of them puts Send under
// the finger. The taps are near the field's right edge, where Chrome gives a textarea on touch no
// pointer events.

const sizes = [
  { width: 390, height: 844 },
  { width: 375, height: 667 },
  { width: 360, height: 640 },
];
const heights = Array.from({ length: 20 }, (_, i) => 80 + i * 16);
/** How long after the first tap the second comes: within the second in which a tap that follows
 * one on a field is refused (web/lit/press-guard.ts). */
const gap = 900;

const cards: {
  name: string;
  path: string;
  choose: (card: Locator) => Promise<unknown>;
  card: (page: Page) => Locator;
  field: (card: Locator) => Locator;
  send: (card: Locator) => Locator;
}[] = [
  {
    name: "exact approval, the reason of No",
    path: "/a/devbox/permission?mock=1&scenario=exact-bash",
    card: (page) => page.getByTestId("ask-card"),
    choose: (card) =>
      card
        .getByTestId("ask-option")
        .filter({ hasText: "No" })
        .evaluate((el: HTMLElement) => el.click()),
    field: (card) => card.getByTestId("ask-reason"),
    send: (card) => card.getByTestId("ask-send"),
  },
  {
    name: "one question, another option chosen",
    path: "/a/devbox/question?mock=1",
    card: (page) => page.getByTestId("ask-card"),
    choose: (card) =>
      card
        .getByTestId("ask-option")
        .first()
        .evaluate((el: HTMLElement) => el.click()),
    field: (card) => card.getByTestId("ask-text"),
    send: (card) => card.getByTestId("ask-send"),
  },
  {
    name: "transcript question",
    path: "/a/local/builder?mock=1&scenario=chat",
    card: (page) => page.locator(".chat--ask"),
    choose: (card) =>
      card
        .getByTestId("chat-option")
        .first()
        .evaluate((el: HTMLElement) => el.click()),
    field: (card) => card.getByTestId("chat-text"),
    send: (card) => card.getByTestId("chat-send"),
  },
];

/** Every answer that was sent, from either card: the mock keeps the approval cards' sends, and
 * turns an answered question in the transcript into a receipt. */
const sent = (page: Page) =>
  page.evaluate(() => [
    ...window.__mockHub!.inspect().sends.map((s) => s.request.kind),
    ...[...document.querySelectorAll(".chat-answer-receipt")].map(
      () => "chat.answer",
    ),
  ]);

for (const c of cards)
  for (const size of sizes)
    test(`${c.name}, ${size.width}x${size.height}: a second tap after the keyboard shrinks the page does not send`, async ({
      newPage,
    }) => {
      test.setTimeout(90_000);
      const page = await newPage({
        viewport: size,
        hasTouch: true,
        isMobile: true,
      });
      const card = c.card(page);
      const load = async () => {
        await page.setViewportSize(size);
        await page.goto(c.path);
        await expect(card).toBeVisible();
        await page.evaluate(() => document.fonts.ready);
        await c.choose(card);
        // The guard times taps by the page's clock. It's set for the two, so that the gap between
        // them doesn't depend on how busy the machine is.
        await page.evaluate(() => {
          const clock = window as { at?: number };
          const now = performance.now.bind(performance);
          performance.now = () => clock.at ?? now();
        });
      };
      const tap = async (at: number, point: { x: number; y: number }) => {
        await page.evaluate((at) => ((window as { at?: number }).at = at), at);
        await page.touchscreen.tap(point.x, point.y);
      };
      const sending: number[] = [];
      for (const keyboard of heights) {
        // Afresh each time: the second tap may land on something else and change the card.
        await load();
        const field = c.field(card);
        await field.scrollIntoViewIfNeeded();
        const box = (await field.boundingBox())!;
        const at = { x: box.x + box.width - 30, y: box.y + box.height / 2 };
        await tap(1e7, at);
        await page.setViewportSize({
          width: size.width,
          height: size.height - keyboard,
        });
        await page.waitForTimeout(60);
        await tap(1e7 + gap, at);
        await page.waitForTimeout(150);
        if ((await sent(page)).length) sending.push(keyboard);
      }
      expect(sending, "keyboard heights at which the second tap sent").toEqual(
        [],
      );
    });

// A change of size alone refuses nothing: one tap on Send, at once, is sent.
for (const c of cards)
  for (const [change, to] of [
    ["the keyboard", { width: 390, height: 724 }],
    ["a rotation", { width: 844, height: 390 }],
  ] as const)
    test(`${c.name}: a tap on Send just after ${change} changes the page's size is sent`, async ({
      newPage,
    }) => {
      const page = await newPage({
        viewport: sizes[0]!,
        hasTouch: true,
        isMobile: true,
      });
      await page.goto(c.path);
      const card = c.card(page);
      await expect(card).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await c.choose(card);
      await page.setViewportSize(to);
      await c.send(card).tap();
      await expect.poll(async () => (await sent(page)).length).toBe(1);
    });
