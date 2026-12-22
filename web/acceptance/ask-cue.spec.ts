import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// A chevron over the card's buttons says that more is below, also once a choice has taken the fade
// away; it takes no room and no tap. On a narrow phone Send stays wide enough for a thumb.

const cards = [
  ["approval", "/a/devbox/permission?mock=1"],
  ["exact approval", "/a/devbox/permission?mock=1&scenario=exact-bash"],
  ["one question", "/a/devbox/question?mock=1"],
  ["several questions", "/a/devbox/question?mock=1&scenario=exact-questions"],
  ["held questions", "/a/devbox/question?mock=1&scenario=exact-question"],
] as const;

async function open(
  newPage: (o: object) => Promise<Page>,
  path: string,
  size: { width: number; height: number },
  touch = true,
) {
  const page = await newPage({ viewport: size, hasTouch: touch });
  await page.goto(path);
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  return { page, card };
}

/** What is on screen: whether the chevron is drawn, and whether any of the body is under the
 * buttons. */
const read = (card: Locator) =>
  card.evaluate(async (el) => {
    await new Promise((done) => requestAnimationFrame(() => setTimeout(done)));
    const box = (s: string) => el.querySelector(s)!.getBoundingClientRect();
    const actions = box(".ask-actions");
    return {
      cue: !!el.querySelector(".ask-more")?.getBoundingClientRect().width,
      hidden: box(".ask-body").bottom > actions.top + 1,
      send: box('[data-testid="ask-send"]').toJSON(),
    };
  });

const scroll = (card: Locator, to: "top" | "end") =>
  card.evaluate((el, to) => {
    el.scrollTop = to === "top" ? 0 : el.scrollHeight;
  }, to);

const sizes = [
  { width: 844, height: 390 },
  { width: 667, height: 375 },
  { width: 390, height: 844 },
  { width: 360, height: 640 },
  { width: 1440, height: 900 },
];

for (const [name, path] of cards)
  for (const size of sizes)
    test(`${name} ${size.width}x${size.height}: the chevron shows exactly while something is below`, async ({
      newPage,
    }) => {
      const { card } = await open(newPage, path, size);
      for (const to of ["top", "end", "top"] as const) {
        await scroll(card, to);
        await expect
          .poll(async () => {
            const now = await read(card);
            return now.cue === now.hidden;
          }, `scrolled to the ${to}`)
          .toBe(true);
      }
      await card
        .getByTestId("ask-option")
        .first()
        .evaluate((el: HTMLElement) => el.click());
      await expect
        .poll(async () => {
          const now = await read(card);
          return now.cue === now.hidden;
        }, "after a choice")
        .toBe(true);
      // The last option ends the body: only the card's padding may be left to scroll.
      await card
        .getByTestId("ask-option")
        .last()
        .evaluate((el: HTMLElement) => el.click());
      await expect
        .poll(async () => {
          const now = await read(card);
          return now.cue === now.hidden;
        }, "after choosing the last option")
        .toBe(true);
    });

test("an approval on a phone on its side says there is more before and after choosing", async ({
  newPage,
}) => {
  const { card } = await open(newPage, cards[0][1], sizes[0]!);
  expect((await read(card)).cue).toBe(true);
  await scroll(card, "end");
  await expect.poll(async () => (await read(card)).cue).toBe(false);
});

test("the chevron stays when the chosen row has taken the fade away", async ({
  newPage,
}) => {
  const { card } = await open(newPage, cards[2][1], sizes[0]!);
  await card
    .getByRole("radio", { name: /Hugo/ })
    .evaluate((el: HTMLElement) => el.click());
  await expect(card).toHaveAttribute("data-fade-bottom", "false");
  expect(await read(card)).toMatchObject({ cue: true, hidden: true });
});

for (const touch of [true, false])
  test(`the chevron takes no room and no ${touch ? "tap" : "click"}`, async ({
    newPage,
  }) => {
    const { card } = await open(newPage, cards[0][1], sizes[0]!, touch);
    const shown = await read(card);
    expect(shown.cue).toBe(true);
    expect(
      await card.locator(".ask-more").evaluate((el) => {
        const r = el.getBoundingClientRect();
        return [r.top + 2, r.bottom - 2].some((y) =>
          el.contains(document.elementFromPoint(r.x + r.width / 2, y)),
        );
      }),
    ).toBe(false);
    await card.locator(".ask-more").evaluate((el) => el.remove());
    expect(
      await card
        .getByTestId("ask-send")
        .evaluate((el) => el.getBoundingClientRect().toJSON()),
    ).toEqual(shown.send);
  });

for (const width of [320, 360, 375, 380, 390, 430, 431])
  for (const [name, path] of cards)
    for (const touch of [true, false])
      test(`${name} at ${width} px by ${touch ? "touch" : "mouse"}: Send keeps 88 px and nothing spills`, async ({
        newPage,
      }) => {
        const { page, card } = await open(
          newPage,
          path,
          { width, height: 740 },
          touch,
        );
        // What is wrong with the row: nothing, when each control's words are inside it, the release
        // button has room for a word and Send for a thumb.
        const faults = () =>
          card.locator(".ask-actions").evaluate((row) => {
            const box = (e: Element) => e.getBoundingClientRect();
            const send = row.querySelector('[data-testid="ask-send"]')!;
            const release = row.querySelector(".ask-release");
            const count = row.querySelector(".count");
            const buttons = [...row.querySelectorAll("button")];
            const hint = row.querySelector(".ask-hint")!;
            // Send is on top all over: a hit test on points across it finds it.
            const s = box(send);
            const covered = [
              s.left + 4,
              s.left + s.width / 2,
              s.right - 4,
            ].some((x) =>
              [s.top + 3, s.top + s.height / 2, s.bottom - 3].some(
                (y) => !send.contains(document.elementFromPoint(x, y)),
              ),
            );
            return [
              ...(covered ? ["something is over Send"] : []),
              ...(box(hint).width > 1 &&
              buttons.some((b) => overlaps(box(b), box(hint)))
                ? ["hint is on a button"]
                : []),
              ...buttons
                .filter((e) => e.scrollWidth - e.clientWidth > 1)
                .map((e) => `${e.textContent!.trim()} spills`),
              ...(box(send).width < 88 ? ["Send is narrow"] : []),
              ...(box(send).right > box(row).right ? ["Send is outside"] : []),
              ...(release && box(release).width < 60
                ? ["release is squeezed"]
                : []),
              ...(count && buttons.some((b) => overlaps(box(b), box(count)))
                ? ["count is under a button"]
                : []),
            ];
            function overlaps(a: DOMRect, b: DOMRect) {
              return (
                a.left < b.right &&
                b.left < a.right &&
                a.top < b.bottom &&
                b.top < a.bottom
              );
            }
          });
        const was = await read(card);
        expect(await faults(), "as it opens").toEqual([]);
        await card
          .getByTestId("ask-option")
          .first()
          .evaluate((el: HTMLElement) => el.click());
        const now = await read(card);
        expect(now.send).toEqual(was.send);
        expect(await faults(), "after a choice").toEqual([]);
        // The hint takes the count's place.
        await card
          .getByTestId("ask-option")
          .first()
          // The row is a button on an approval, and holds a radio on a question.
          .evaluate((el: HTMLElement) =>
            (el.querySelector("input") ?? el).focus(),
          );
        await page.keyboard.press("Enter");
        // A card with another question still open has nothing to send, and no hint.
        if (!name.includes("questions"))
          await expect(card.locator(".ask-hint")).toHaveText(
            "Press Send to answer",
          );
        expect((await read(card)).send).toEqual(was.send);
        expect(await faults(), "after Enter").toEqual([]);
      });
