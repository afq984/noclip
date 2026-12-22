import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// "An answer to a question or approval is selected, then sent" (docs/decisions.md), and council
// session 029: Enter and Space on an option only choose; a repeating Enter does nothing; a Space
// release counts only on the control where its press began; a repeating Space or number only types,
// in the field where the press began. No single press, however long it is held, both chooses and
// sends. Every case holds the key through release, then checks the choices and the whole array of
// sends. A second keyboard.down of a key that is already down is a browser repeat.

test.use({ viewport: { width: 1440, height: 900 } });

const sent = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => s.request.payload),
  );

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  return card;
}

/** Which options are chosen, in the card's order: radios, boxes and the typed answer's. */
const chosen = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll("[data-testid=ask-option]")].map((el) =>
      el instanceof HTMLInputElement
        ? el.checked
        : el.getAttribute("aria-checked") === "true",
    ),
  );
const only = (n: number, of: number) =>
  Array.from({ length: of }, (_, i) => i === n);

/** Holds a key down and lets the browser repeat it. The caller releases it. */
async function hold(page: Page, key: string, repeats = 2) {
  for (let i = 0; i <= repeats; i++) await page.keyboard.down(key);
}
/** Moves focus while a key is held, as a user can with the other hand. */
async function tabTo(page: Page, testId: string, key = "Tab") {
  for (let i = 0; i < 10; i++) {
    await page.keyboard.press(key);
    const id = await page.evaluate(
      () => (document.activeElement as HTMLElement).dataset.testid,
    );
    if (id === testId) return;
  }
  throw new Error(`${key} never reached ${testId}`);
}
/** Nothing went out, and nothing is about to. */
async function quiet(page: Page) {
  await page.waitForTimeout(200);
  expect(await sent(page)).toEqual([]);
}
/** The explicit Send then delivers exactly this, once. */
async function sendOnce(page: Page, payload: object) {
  await page
    .getByTestId("ask-card")
    .locator(".ask-actions .btn-primary")
    .click();
  await expect.poll(() => sent(page)).toEqual([payload]);
  await page.waitForTimeout(150);
  expect(await sent(page)).toEqual([payload]);
}

const approval = "/a/devbox/approval?mock=1";
const permission = "/a/devbox/permission?mock=1";
const bash = "/a/devbox/permission?mock=1&scenario=exact-bash";
const single = "/a/devbox/question?mock=1";
const several = "/a/devbox/question?mock=1&scenario=exact-question";

const option = (page: Page, name: string | RegExp) =>
  page.getByTestId("ask-option").filter({ hasText: name });

// Review 4b round 3, finding 1: a held Enter after a modified one.
for (const c of [
  {
    name: "approval",
    path: approval,
    first: "Reject",
    then: "Always approve",
    at: 2,
    of: 3,
    keeps: { option: "3" },
  },
  {
    name: "permission",
    path: permission,
    first: "No, tell Claude",
    then: "Yes, don't ask",
    at: 2,
    of: 3,
    keeps: { option: "3" },
  },
  {
    name: "exact approval with a reason",
    path: bash,
    first: "No",
    then: "Yes",
    at: 1,
    of: 2,
    keeps: { option: "deny" },
  },
] as const)
  test(`${c.name}: Shift+Enter held, Shift released, Enter repeating: the choice stays`, async ({
    page,
  }) => {
    await open(page, c.path);
    const first = option(page, c.first);
    await first.click();
    await option(page, c.then).first().focus();
    await page.keyboard.down("Shift");
    await page.keyboard.down("Enter");
    await page.keyboard.up("Shift");
    await hold(page, "Enter");
    await page.keyboard.up("Enter");
    await quiet(page);
    expect(await chosen(page)).toEqual(only(c.at, c.of));
    await sendOnce(page, c.keeps);
  });

test("a plain Enter held on an option chooses it and nothing more", async ({
  page,
}) => {
  await open(page, approval);
  await option(page, "Always approve").focus();
  await hold(page, "Enter", 4);
  await page.keyboard.up("Enter");
  await quiet(page);
  expect(await chosen(page)).toEqual(only(1, 3));
  // A second press on the chosen option sends nothing either.
  await page.keyboard.press("Enter");
  await quiet(page);
  await sendOnce(page, { option: "2" });
});

for (const away of ["Escape", "Shift+Tab"] as const)
  test(`Enter held from an unchecked field, then ${away} to the typed radio: nothing is sent`, async ({
    page,
  }) => {
    const card = await open(page, single);
    const field = card.getByTestId("ask-text");
    await field.fill("Keep this");
    await option(page, "Hugo").click();
    await field.focus();
    await page.keyboard.down("Enter");
    await expect(card.locator(".why")).toHaveText("Select this answer first");
    await page.keyboard.press(away);
    await hold(page, "Enter");
    await page.keyboard.up("Enter");
    await quiet(page);
    expect(await chosen(page)).toEqual(only(1, 3));
    await sendOnce(page, { option: "2" });
  });

for (const c of [
  {
    path: single,
    name: "single question",
    payload: { option: "3", text: "Keep this" },
  },
  {
    path: several,
    name: "several questions",
    payload: {
      answers: [
        { q: 0, picks: [], text: "Keep this" },
        { q: 1, picks: [0] },
      ],
    },
  },
] as const) {
  const prepare = async (page: Page) => {
    const card = await open(page, c.path);
    if (c.path === several)
      await card.getByRole("checkbox", { name: /Search/ }).check();
    const field = card.getByTestId("ask-text").first();
    await field.fill("Keep this");
    return { card, field };
  };

  test(`${c.name}: Shift released while Enter repeats in the checked field sends nothing`, async ({
    page,
  }) => {
    const { field } = await prepare(page);
    await field.focus();
    await page.keyboard.down("Shift");
    await page.keyboard.down("Enter");
    await page.keyboard.up("Shift");
    await hold(page, "Enter");
    await page.keyboard.up("Enter");
    await quiet(page);
    await expect(field).toHaveValue("Keep this");
    // A fresh plain Enter in the checked field does send, once.
    await page.keyboard.press("Enter");
    await expect.poll(() => sent(page)).toEqual([c.payload]);
  });

  test(`${c.name}: Enter held while tabbing to Send sends nothing`, async ({
    page,
  }) => {
    const { card, field } = await prepare(page);
    const hugo =
      c.path === single
        ? option(page, "Hugo")
        : card.getByRole("radio", { name: /Hugo/ });
    await hugo.click();
    const before = await chosen(page);
    await field.focus();
    await page.keyboard.down("Enter");
    await tabTo(page, "ask-send");
    await hold(page, "Enter");
    await page.keyboard.up("Enter");
    await quiet(page);
    expect(await chosen(page)).toEqual(before);
  });
}

// Finding 2: Space released on a control the press did not begin on.
for (const c of [
  { name: "with a repeat", keys: "Space", repeats: 1 },
  { name: "without a repeat", keys: "Space", repeats: 0 },
  { name: "with Shift", keys: "Shift+Space", repeats: 1 },
])
  test(`approval: Space held from Reject to Always approve (${c.name}) keeps the choice`, async ({
    page,
  }) => {
    await open(page, approval);
    await option(page, "Approve once").click();
    await option(page, "Reject").focus();
    if (c.keys === "Shift+Space") await page.keyboard.down("Shift");
    await page.keyboard.down("Space");
    await page.keyboard.press("Shift+Tab");
    await expect(option(page, "Always approve")).toBeFocused();
    await hold(page, "Space", c.repeats - 1);
    await page.keyboard.up("Space");
    if (c.keys === "Shift+Space") await page.keyboard.up("Shift");
    await quiet(page);
    expect(await chosen(page)).toEqual(only(0, 3));
    // Space pressed and released on one control still chooses it.
    await page.keyboard.press("Space");
    expect(await chosen(page)).toEqual(only(1, 3));
    await quiet(page);
    await sendOnce(page, { option: "2" });
  });

test("single question: Space held from Hugo to the typed radio chooses nothing", async ({
  page,
}) => {
  const card = await open(page, single);
  await card.getByTestId("ask-text").fill("Keep this");
  await option(page, "Astro").click();
  await option(page, "Hugo").focus();
  await page.keyboard.down("Space");
  await page.keyboard.press("Tab");
  await expect(option(page, "Type an answer")).toBeFocused();
  await hold(page, "Space", 1);
  await page.keyboard.up("Space");
  await quiet(page);
  expect(await chosen(page)).toEqual(only(0, 3));
  await sendOnce(page, { option: "1" });
});

test("several questions: Space held from one box to the next toggles neither", async ({
  page,
}) => {
  const card = await open(page, several);
  await card.getByRole("radio", { name: /Hugo/ }).check();
  await card.getByRole("checkbox", { name: /Search/ }).check();
  await card.getByRole("checkbox", { name: /Dark mode/ }).focus();
  await page.keyboard.down("Space");
  await page.keyboard.press("Tab");
  await expect(card.getByRole("checkbox", { name: /Versioned/ })).toBeFocused();
  await hold(page, "Space", 1);
  await page.keyboard.up("Space");
  await quiet(page);
  await sendOnce(page, {
    answers: [
      { q: 0, picks: [1] },
      { q: 1, picks: [0] },
    ],
  });
});

for (const c of [
  { name: "approval", path: approval, pick: "Approve once" },
  { name: "single question", path: single, pick: "Hugo" },
])
  test(`${c.name}: Space held while moving to Send sends nothing`, async ({
    page,
  }) => {
    await open(page, c.path);
    await option(page, c.pick).click();
    await option(page, c.pick).focus();
    await page.keyboard.down("Space");
    await tabTo(page, "ask-send");
    await hold(page, "Space", 1);
    await page.keyboard.up("Space");
    await quiet(page);
  });

// The card is replaced while a key is down.
for (const key of ["Space", "Enter"] as const)
  for (const on of ["an option", "Send"] as const)
    test(`${key} held on ${on} while the card is replaced answers nothing`, async ({
      page,
    }) => {
      const card = await open(page, approval);
      if (on === "Send") {
        await option(page, "Approve once").click();
        await page.getByTestId("ask-send").focus();
      } else await option(page, "Always approve").focus();
      // Enter acts on the way down, so the press begins after the replacement for it.
      if (key === "Space") await page.keyboard.down(key);
      else
        await page.keyboard.down("Shift").then(() => page.keyboard.down(key));
      await page.evaluate(() =>
        window.__mockHub!.patchAsk({ id: "dlg_next" }, "devbox", "approval"),
      );
      await expect(card).toHaveAttribute("data-dialog", "dlg_next");
      // A card that appeared under the finger takes no press for a moment; wait it out.
      await page.waitForTimeout(700);
      await page.keyboard.up("Shift");
      if (on === "Send") await page.getByTestId("ask-card").focus();
      await option(page, "Always approve").focus();
      await hold(page, key, 1);
      await page.keyboard.up(key);
      await quiet(page);
      expect(await chosen(page)).toEqual([false, false, false]);
    });

// A hold that began outside the card.
for (const key of ["Enter", "Space", "2"] as const)
  for (const to of ["option", "send"] as const)
    test(`${key} held from the composer onto the card's ${to} answers nothing`, async ({
      page,
    }) => {
      await open(page, approval);
      await option(page, "Approve once").click();
      await page.getByTestId("composer-input").focus();
      await page.keyboard.down(key);
      await (
        to === "send"
          ? page.getByTestId("ask-send")
          : option(page, "Always approve")
      ).focus();
      await hold(page, key, 1);
      await page.keyboard.up(key);
      await quiet(page);
      expect(await chosen(page)).toEqual(only(0, 3));
    });

test("a number held only types in the field where its press began", async ({
  page,
}) => {
  const card = await open(page, single);
  const field = card.getByTestId("ask-text");
  await field.fill("Keep this");
  await option(page, "Hugo").click();
  // From the card's head the digit chooses the typed answer and focuses the field.
  await card.locator(".ask-head").focus();
  await hold(page, "3");
  await page.keyboard.up("3");
  await expect(field).toBeFocused();
  await expect(field).toHaveValue("Keep this");
  await quiet(page);
  // Typed in the field, a held key repeats as usual.
  await page.keyboard.press("End");
  await hold(page, "3");
  await page.keyboard.up("3");
  await expect(field).toHaveValue("Keep this333");
  await quiet(page);
});

test("a letter held in one field does not type into the next", async ({
  page,
}) => {
  const card = await open(page, several);
  const first = card.getByTestId("ask-text").nth(0);
  const second = card.getByTestId("ask-text").nth(1);
  await second.fill("Feeds");
  await first.focus();
  await page.keyboard.down("a");
  await second.focus();
  await hold(page, "a", 1);
  await page.keyboard.up("a");
  await expect(first).toHaveValue("a");
  await expect(second).toHaveValue("Feeds");
  await quiet(page);
});

test("a plan's options only choose, held or not", async ({ page }) => {
  const card = await open(page, approval);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({ kind: "plan" }, "devbox", "approval"),
  );
  await expect(card).toContainText("Plan");
  await option(page, "Approve once").focus();
  await hold(page, "Enter");
  await page.keyboard.up("Enter");
  await quiet(page);
  expect(await chosen(page)).toEqual(only(0, 3));
  await sendOnce(page, { option: "1" });
});

test("a held Enter in the deny reason sends once, and Shift+Enter still adds a line", async ({
  page,
}) => {
  const card = await open(page, bash);
  await option(page, "No").click();
  const reason = card.getByTestId("ask-reason");
  await reason.fill("why");
  await reason.press("Shift+Enter");
  await page.keyboard.type("not");
  await expect(reason).toHaveValue("why\nnot");
  await quiet(page);
  await hold(page, "Enter", 4);
  await page.keyboard.up("Enter");
  await expect
    .poll(() => sent(page))
    .toEqual([{ option: "deny", reason: "why\nnot" }]);
  await page.waitForTimeout(200);
  expect(await sent(page)).toEqual([{ option: "deny", reason: "why\nnot" }]);
});

// Review 4c, note 1: a held Backspace or Delete edits only the field where the press began, since
// an edit chooses that field's answer.
for (const key of ["Backspace", "Delete"] as const)
  for (const from of ["an option", "the composer"] as const)
    test(`${key} held from ${from} into the answer field leaves it and the choice alone`, async ({
      page,
    }) => {
      const card = await open(page, single);
      const field = card.getByTestId("ask-text");
      await field.fill("Keep this");
      // Delete edits from the caret forward, Backspace from it back.
      await field.evaluate(
        (el: HTMLTextAreaElement, at) => el.setSelectionRange(at, at),
        key === "Delete" ? 2 : 9,
      );
      await option(page, "Hugo").click();
      if (from === "an option") await option(page, "Hugo").focus();
      else await page.getByTestId("composer-input").focus();
      await page.keyboard.down(key);
      await field.focus();
      await hold(page, key, 1);
      await page.keyboard.up(key);
      await expect(field).toHaveValue("Keep this");
      expect(await chosen(page)).toEqual(only(1, 3));
      await quiet(page);
      await sendOnce(page, { option: "2" });
    });

test("a Backspace held in the field where it was pressed still deletes", async ({
  page,
}) => {
  const card = await open(page, single);
  const field = card.getByTestId("ask-text");
  await field.fill("Keep this");
  await field.press("End");
  await hold(page, "Backspace");
  await page.keyboard.up("Backspace");
  await expect(field).toHaveValue("Keep t");
});

/** Notes each Space release as it arrives, and whether the card's field still receives it. */
async function watchReleases(page: Page) {
  await page.evaluate(() => {
    const seen = window as unknown as {
      releases: KeyboardEvent[];
      reached: number;
    };
    seen.releases = [];
    seen.reached = 0;
    window.addEventListener(
      "keyup",
      (e) => {
        if (e.key !== " ") return;
        seen.releases.push(e);
        e.target!.addEventListener("keyup", () => seen.reached++, {
          once: true,
        });
      },
      true,
    );
  });
}
/** For each release so far: was its default cancelled; and how many reached their target. */
const releases = (page: Page) =>
  page.evaluate(() => {
    const seen = window as unknown as {
      releases: KeyboardEvent[];
      reached: number;
    };
    return {
      cancelled: seen.releases.map((e) => e.defaultPrevented),
      reached: seen.reached,
    };
  });

// Review 4c, note 3: the release guard itself, not only what the browser would do anyway.
test("a Space release off the control where it was pressed is cancelled", async ({
  page,
}) => {
  await open(page, approval);
  await watchReleases(page);
  await option(page, "Reject").focus();
  await page.keyboard.down("Space");
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.up("Space");
  await expect(option(page, "Always approve")).toBeFocused();
  // Pressed and released on one control, it is left alone.
  await page.keyboard.press("Space");
  expect(await releases(page)).toMatchObject({ cancelled: [true, false] });
});

test("a release on a replaced card's Send does nothing", async ({ page }) => {
  const card = await open(page, approval);
  await option(page, "Approve once").click();
  await page.getByTestId("ask-send").focus();
  await watchReleases(page);
  await page.keyboard.down("Space");
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({ id: "dlg_next" }, "devbox", "approval"),
  );
  await expect(card).toHaveAttribute("data-dialog", "dlg_next");
  await page.waitForTimeout(700);
  // The new card has an answer chosen, so its Send is ready when the finger lifts over it.
  await option(page, "Reject").click();
  await page.getByTestId("ask-send").focus();
  await expect(page.getByTestId("ask-send")).toBeEnabled();
  await page.keyboard.up("Space");
  expect(await releases(page)).toMatchObject({ cancelled: [true] });
  await quiet(page);
  await expect(page.getByTestId("ask-send")).toBeFocused();
  // A fresh press on it sends.
  await page.keyboard.press("Space");
  await expect.poll(() => sent(page)).toEqual([{ option: "3" }]);
});

// Review 4c, note 2: a composing Space belongs to the input method, both halves.
test("a composing Space reaches its field, and ends the saved press", async ({
  page,
}) => {
  const card = await open(page, single);
  const field = card.getByTestId("ask-text");
  await field.focus();
  const composing = (type: "keydown" | "keyup", target: typeof field) =>
    target.evaluate((el, type) => {
      let reached = false;
      el.addEventListener(type, () => (reached = true), { once: true });
      const event = new KeyboardEvent(type, {
        key: " ",
        code: "Space",
        isComposing: true,
        bubbles: true,
        cancelable: true,
      });
      el.dispatchEvent(event);
      return { reached, cancelled: event.defaultPrevented };
    }, type);
  for (const type of ["keydown", "keyup"] as const)
    expect(await composing(type, field), type).toEqual({
      reached: true,
      cancelled: false,
    });
  // A composing release also forgets a press: a later release of it is not taken for that press.
  const hugo = option(page, "Hugo");
  await hugo.focus();
  await page.keyboard.down("Space");
  await composing("keyup", hugo);
  await page.keyboard.up("Space");
  await expect(hugo).toHaveAttribute("aria-checked", "false");
});
