import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Choosing an answer never brings Send to a place where it wasn't (docs/design/ux.md §6.3). So
// two complete taps at one point on an option can never send: the first chooses, and the second
// finds no Send there, nor another option. Every card, every option, after every earlier choice,
// at every size, by touch and by mouse: the actions stay in the one place they have for that card,
// also with the hint shown and with a field grown to its full height, and nothing is sent.

const sizes = [
  { width: 390, height: 844 },
  { width: 375, height: 667 },
  { width: 390, height: 568 },
  { width: 360, height: 640 },
  { width: 844, height: 390 },
  { width: 667, height: 375 },
  { width: 667, height: 250 },
  { width: 1280, height: 720 },
  { width: 1440, height: 900 },
];
/** Also with a long draft in the composer, which leaves the card its least height. */
const crowded = [
  { width: 390, height: 568 },
  { width: 844, height: 390 },
  { width: 667, height: 375 },
];
const layouts = [
  ...sizes.map((size) => ({ size, draft: "" })),
  ...crowded.map((size) => ({ size, draft: "a\nb\nc\nd\ne\nf" })),
];

const cards = [
  { name: "screen approval", path: "/a/devbox/approval?mock=1" },
  { name: "screen permission", path: "/a/devbox/permission?mock=1" },
  {
    name: "exact approval",
    path: "/a/devbox/permission?mock=1&scenario=exact-bash",
  },
  { name: "one question", path: "/a/devbox/question?mock=1" },
  {
    name: "several questions",
    path: "/a/devbox/question?mock=1&scenario=exact-question",
  },
];

/** What is chosen before the taps: nothing, one option, and for questions a typed answer and a
 * full set of answers. */
type Earlier = number | "none" | "typed" | "answered";

/** Clears every choice and makes the earlier one, with no pointer: as a keyboard or a script. */
async function arrange(page: Page, earlier: Earlier) {
  await page.evaluate(async (earlier) => {
    const host = document.querySelector("hub-ask") as HTMLElement & {
      updateComplete: Promise<unknown>;
    };
    Object.assign(host, {
      selected: "",
      text: "",
      reason: "",
      choices: [],
      hint: false,
      prompt: undefined,
    });
    await host.updateComplete;
    const options = () => [
      ...host.querySelectorAll<HTMLElement>('[data-testid="ask-option"]'),
    ];
    if (typeof earlier === "number") options()[earlier]!.click();
    if (earlier === "answered")
      for (const name of ["Hugo", "Search"])
        options()
          .find((o) => o.closest("label")?.textContent?.includes(name))!
          .click();
    if (earlier === "typed") {
      const field = host.querySelector<HTMLTextAreaElement>("textarea.answer")!;
      field.value = "a typed answer";
      field.dispatchEvent(new InputEvent("input", { bubbles: true }));
    }
    await host.updateComplete;
    // One frame: the card scrolls in the one its choice asked for, ahead of this.
    await new Promise((done) => requestAnimationFrame(() => setTimeout(done)));
  }, earlier);
}

/** After the card has redrawn and scrolled: where the actions' buttons are (Send last), which
 * options are chosen, by their place, and what was sent. */
const read = (page: Page) =>
  page.evaluate(async () => {
    // One frame: the card scrolls in the one its choice asked for, ahead of this.
    await new Promise((done) => requestAnimationFrame(() => setTimeout(done)));
    return {
      actions: [...document.querySelectorAll(".ask-actions button")].map(
        (button) => {
          const box = button.getBoundingClientRect();
          return [box.x, box.y, box.width, box.height].map(Math.round);
        },
      ),
      chosen: [
        ...document.querySelectorAll('hub-ask [data-testid="ask-option"]'),
      ].flatMap((o, i) =>
        (o as HTMLInputElement).checked ||
        o.getAttribute("aria-checked") === "true"
          ? [i]
          : [],
      ),
      box: [
        ...document.querySelectorAll('hub-ask [data-testid="ask-option"]'),
      ].map((o) => o.getAttribute("type") === "checkbox"),
      sends: window.__mockHub!.inspect().sends.map((s) => s.request.payload),
    };
  });

/** Scrolls option `index` to just above the pinned actions (`low`) or to the top of the card
 * (`high`), and gives the point to tap on it: as near Send as the option reaches. Nothing where
 * a tap would not land on it. */
async function point(page: Page, index: number, where: "low" | "high") {
  return page.evaluate(
    ([index, where]) => {
      const host = document.querySelector("hub-ask")!;
      const option = host.querySelectorAll<HTMLElement>(
        '[data-testid="ask-option"]',
      )[index]!;
      // A typed answer's own radio, not its field, chooses it.
      const control = option.closest<HTMLElement>(
        "label.opt-pick, label.opt, button",
      )!;
      const card = host.querySelector<HTMLElement>(".ask")!;
      const actions = card.querySelector<HTMLElement>(".ask-actions")!;
      const send = card
        .querySelector(".ask-actions .btn-primary")!
        .getBoundingClientRect();
      const box = () => control.getBoundingClientRect();
      card.scrollTop +=
        where === "low"
          ? box().bottom - actions.getBoundingClientRect().top + 2
          : box().top - card.getBoundingClientRect().top - 48;
      const at = box();
      const x = Math.min(
        Math.max(send.x + send.width / 2, at.left + 4),
        at.right - 4,
      );
      for (const y of where === "low"
        ? [at.bottom - 4, at.top + at.height / 2, at.top + 6]
        : [at.top + 6, at.top + at.height / 2]) {
        const hit = document.elementFromPoint(x, y);
        if (hit && control.contains(hit)) return { x, y };
      }
      return null;
    },
    [index, where] as const,
  );
}

for (const c of cards)
  for (const { size, draft } of layouts)
    for (const input of ["mouse", "touch"] as const)
      test(`${c.name}, ${size.width}x${size.height}${draft && " with a draft"} by ${input}: two taps on an option never send`, async ({
        newPage,
      }) => {
        test.setTimeout(120_000);
        const page = await newPage({
          viewport: size,
          hasTouch: input === "touch",
        });
        await page.goto(c.path);
        const card = page.getByTestId("ask-card");
        await expect(card).toBeVisible();
        await page.evaluate(() => document.fonts.ready);
        if (draft)
          await page.evaluate((draft) => {
            const host = document.querySelector("hub-ask") as unknown as {
              model: { setDraft(text: string): void };
            };
            host.model.setDraft(draft);
          }, draft);
        const count = await card.getByTestId("ask-option").count();
        const typed = await card.locator("textarea.answer").count();
        const earlier: Earlier[] = [
          "none",
          ...Array.from({ length: count }, (_, i) => i),
          ...(typed ? ["typed" as const] : []),
          ...(c.name === "several questions" ? ["answered" as const] : []),
        ];
        const tap = (at: { x: number; y: number }) =>
          input === "touch"
            ? page.touchscreen.tap(at.x, at.y)
            : page.mouse.click(at.x, at.y);
        const tapped = new Set<number>();
        await arrange(page, "none");
        const home = (await read(page)).actions;
        const send = home.at(-1);
        for (const before of earlier)
          for (let target = 0; target < count; target++)
            for (const where of ["low", "high"] as const) {
              await arrange(page, before);
              // Each cell is a new use of the card, but follows the last tap faster than a person
              // could: without this, its first tap is that tap's double (lit/press-guard.ts).
              await page.evaluate(() =>
                window.dispatchEvent(new WheelEvent("wheel")),
              );
              const at = await point(page, target, where);
              if (!at) continue;
              tapped.add(target);
              const cell = `after ${before}, option ${target}, ${where}`;
              const was = await read(page);
              expect(was.actions, `${cell}: before`).toEqual(home);
              await tap(at);
              const one = await read(page);
              // The first tap is an honest one: it chooses, or unchecks a box.
              const box = was.box[target]!;
              expect(one.chosen.includes(target), cell).toBe(
                !(box && was.chosen.includes(target)),
              );
              expect(one.actions, `${cell}: one tap`).toEqual(home);
              await tap(at);
              const two = await read(page);
              expect(two.actions, `${cell}: two taps`).toEqual(home);
              // A box toggles back; a radio stays: the second tap found nothing else there.
              if (!box)
                expect(two.chosen, `${cell}: second tap`).toEqual(one.chosen);
              expect(two.sends, cell).toEqual([]);
            }
        expect(tapped.size, "every option was tapped").toBe(count);

        // What else a choice brings: the hint, and a field that grows with its text.
        for (let chosen = 0; chosen < count; chosen++) {
          await arrange(page, chosen);
          await card.getByTestId("ask-option").nth(chosen).press("Enter");
          expect((await read(page)).actions.at(-1), `hint ${chosen}`).toEqual(
            send,
          );
          for (const field of await card.locator("textarea:visible").all()) {
            await field.fill("a long answer that wraps ".repeat(20));
            expect(
              (await read(page)).actions.at(-1),
              `field with ${chosen}`,
            ).toEqual(send);
          }
        }
        expect((await read(page)).sends).toEqual([]);
      });
