import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The keyboard matrix for the question cards (council sessions 027 and 028): every control of the
// card that can hold focus, times every key, on both card types, with the typed answer checked and
// unchecked and the other question complete. Each cell asserts the choices, the texts, what was
// sent at once, and what the next Send delivers, in full.
//
// The expectations are written as rules (`expected`). Cells marked "pinned" are ones the state table
// (tasks/ux-lead/typed-answer-state-table.md) and sessions 027/028 do not decide: they assert
// today's behaviour, so that a change to it is seen, and are questions for the UX lead. In every
// cell a key may only choose by editing a field or by activating the control's own choice.

const keys = [
  "Enter",
  "Shift+Enter",
  "Control+Enter",
  "Alt+Enter",
  "Meta+Enter",
  "Space",
  "Shift+Space",
  "Escape",
  "Tab",
  "Shift+Tab",
  "ArrowUp",
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
] as const;
type Key = (typeof keys)[number];
type Kind = "single" | "several";
type Q0 = "astro" | "hugo" | "typed";
const q0Order: Q0[] = ["astro", "hugo", "typed"];
const boxes = ["search", "dark", "versioned", "typed"] as const;
type Box = (typeof boxes)[number];

interface State {
  q0: Q0;
  /** The checked boxes of the second question (empty on the single card). */
  q1: Box[];
  text0: string;
  text1: string;
}
interface Outcome extends State {
  sent: object[];
  /** What pressing Send then delivers; a word when there is nothing to press. */
  next: object[] | "sent" | "disabled" | "no Send";
}

const targets = {
  single: [
    "head",
    "astro",
    "hugo",
    "typed",
    "field0",
    "screen",
    "escape",
    "send",
  ],
  several: [
    "head",
    "astro",
    "hugo",
    "typed",
    "field0",
    "search",
    "dark",
    "versioned",
    "typed1",
    "field1",
    "screen",
    "escape",
    "release",
    "send",
  ],
} as const;
type Target = (typeof targets)[Kind][number];

/** Targets whose "typed answer checked or not" is the second question's. */
const onSecond = (target: Target) =>
  ["search", "dark", "versioned", "typed1", "field1"].includes(target);

/** The Esc button's key press, which is not an answer. */
const escapeSend = { key: "Escape" };
const isAnswer = (p: object) => !("key" in p);

/** The answer the card holds, or undefined while it cannot be sent. */
function payload(kind: Kind, s: State): object | undefined {
  const text0 = s.text0.trim();
  if (s.q0 === "typed" && !text0) return;
  if (kind === "single")
    return s.q0 === "typed"
      ? { option: "3", text: text0 }
      : { option: s.q0 === "hugo" ? "2" : "1" };
  const picks = s.q1.filter((b) => b !== "typed").map((b) => boxes.indexOf(b));
  const text1 = s.q1.includes("typed") ? s.text1.trim() : "";
  if (!picks.length && !text1) return;
  if (s.q1.includes("typed") && !text1) return;
  return {
    answers: [
      s.q0 === "typed"
        ? { q: 0, picks: [], text: text0 }
        : { q: 0, picks: [q0Order.indexOf(s.q0)] },
      { q: 1, picks, ...(text1 ? { text: text1 } : {}) },
    ],
  };
}

/** What a key on a focused control must do. */
function expected(
  kind: Kind,
  target: Target,
  key: Key,
  start: State,
): { state: State; sent: object[] } {
  const same = { state: start, sent: [] as object[] };
  const send = () => ({ state: start, sent: [payload(kind, start)!] });
  const choose = (q0: Q0) => ({ state: { ...start, q0 }, sent: [] });
  const toggle = (box: Box) => ({
    state: {
      ...start,
      q1: start.q1.includes(box)
        ? start.q1.filter((b) => b !== box)
        : boxes.filter((b) => b === box || start.q1.includes(b)),
    },
    sent: [],
  });
  const isQ0 = (t: string): t is Q0 => q0Order.includes(t as Q0);
  const isBox = ["search", "dark", "versioned", "typed1"].includes(target);
  const box = (target === "typed1" ? "typed" : target) as Box;

  // A modified Enter never chooses and never sends, on any control.
  if (key.endsWith("+Enter")) return same;
  // Focus moving, by Tab or anything else, chooses nothing.
  if (key === "Tab" || key === "Shift+Tab") return same;

  if (key === "Enter") {
    if (target === "field0") return start.q0 === "typed" ? send() : same;
    if (target === "field1") return start.q1.includes("typed") ? send() : same;
    if (target === "send") return send();
    if (target === "escape") return { state: start, sent: [escapeSend] };
    // Enter on an option only chooses or toggles it, as Space does (council session 029).
    if (isQ0(target)) return choose(target);
    if (isBox) return toggle(box);
    return same;
  }
  if (key === "Space" || key === "Shift+Space") {
    // Typing in a field chooses that question's typed answer.
    if (target === "field0")
      return {
        state: { ...start, q0: "typed", text0: start.text0 + " " },
        sent: [],
      };
    if (target === "field1")
      return {
        state: {
          ...start,
          q1: boxes.filter((b) => b === "typed" || start.q1.includes(b)),
          text1: start.text1 + " ",
        },
        sent: [],
      };
    if (target === "send") return send();
    if (target === "escape") return { state: start, sent: [escapeSend] };
    // Activating a control's own choice; Shift+Space acts like Space.
    if (isQ0(target)) return choose(target);
    if (isBox) return toggle(box);
    return same;
  }
  // Escape never chooses or sends. Where it moves focus or collapses is checked separately (in
  // a field) or pinned.
  if (key === "Escape") return same;
  // Arrows choose between the radios of one question, and do nothing else.
  if (isQ0(target)) {
    const forward =
      key === "ArrowDown" || (kind === "several" && key === "ArrowRight");
    const back =
      key === "ArrowUp" || (kind === "several" && key === "ArrowLeft");
    // Pinned: the single card ignores Left and Right.
    if (!forward && !back) return same;
    const at = q0Order.indexOf(target);
    return choose(q0Order[(at + (forward ? 1 : 2)) % 3]!);
  }
  return same;
}

const locate = (page: Page, kind: Kind, target: Target): Locator => {
  const card = page.getByTestId("ask-card");
  const block = (n: number) => card.locator(".qblock").nth(n);
  const common: Partial<Record<Target, Locator>> = {
    head: card.locator(".ask-head"),
    screen: card.getByRole("button", { name: "Show screen" }),
    escape: card.getByRole("button", { name: /^Send Escape/ }),
    release: card.getByTestId("ask-release"),
    send: card.locator(".ask-actions .btn-primary"),
  };
  if (common[target]) return common[target]!;
  if (kind === "single") {
    if (target === "field0") return card.getByTestId("ask-text");
    return card.locator(`[data-option="${q0Order.indexOf(target as Q0) + 1}"]`);
  }
  if (target === "field0") return block(0).getByTestId("ask-text");
  if (target === "field1") return block(1).getByTestId("ask-text");
  if (onSecond(target))
    return block(1)
      .getByTestId("ask-option")
      .nth(boxes.indexOf((target === "typed1" ? "typed" : target) as Box));
  return block(0)
    .getByTestId("ask-option")
    .nth(q0Order.indexOf(target as Q0));
};

const read = (page: Page): Promise<State> =>
  page.evaluate(() => {
    const card = document.querySelector("[data-testid=ask-card]")!;
    const q0: ("astro" | "hugo" | "typed")[] = ["astro", "hugo", "typed"];
    const names = ["search", "dark", "versioned", "typed"] as const;
    const checked = (el: Element) =>
      el instanceof HTMLInputElement
        ? el.checked
        : el.getAttribute("aria-checked") === "true";
    const blocks = [...card.querySelectorAll(".qblock")];
    const options = (scope: Element) => [
      ...scope.querySelectorAll("[data-testid=ask-option]"),
    ];
    const first = blocks[0] ?? card;
    const texts = [
      ...card.querySelectorAll<HTMLTextAreaElement>("[data-testid=ask-text]"),
    ].map((t) => t.value);
    return {
      q0: q0[options(first).findIndex(checked)]!,
      q1: blocks[1]
        ? names.filter((_, i) => checked(options(blocks[1]!)[i]!))
        : [],
      text0: texts[0] ?? "",
      text1: texts[1] ?? "",
    };
  });

const sends = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => s.request.payload),
  );

async function setUp(
  page: Page,
  kind: Kind,
  target: Target,
  checked: boolean,
): Promise<State> {
  await page.goto(
    kind === "single"
      ? "/a/devbox/question?mock=1"
      : "/a/devbox/question?mock=1&scenario=exact-question",
  );
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  const second = onSecond(target);
  const q0: Q0 = !second && checked ? "typed" : "hugo";
  if (kind === "single") {
    await card.getByTestId("ask-text").fill("Keep this");
    if (q0 === "hugo") await locate(page, kind, "hugo").click();
    return { q0, q1: [], text0: "Keep this", text1: "" };
  }
  const blocks = card.locator(".qblock");
  await blocks
    .nth(1)
    .getByRole("checkbox", { name: /Search/ })
    .check();
  await blocks.nth(0).getByTestId("ask-text").fill("Keep this");
  await blocks.nth(1).getByTestId("ask-text").fill("Feeds");
  if (!(second && checked))
    await blocks.nth(1).locator("label.opt-pick").click();
  if (q0 === "hugo")
    await blocks.nth(0).getByRole("radio", { name: /Hugo/ }).click();
  return {
    q0,
    q1: second && checked ? ["search", "typed"] : ["search"],
    text0: "Keep this",
    text1: "Feeds",
  };
}

async function press(
  page: Page,
  kind: Kind,
  target: Target,
  key: Key,
  checked: boolean,
): Promise<{ got: Outcome; want: Outcome; focus: string }> {
  const start = await setUp(page, kind, target, checked);
  const control = locate(page, kind, target);
  await expect(control).toBeVisible();
  await control.focus();
  if (target === "field0" || target === "field1")
    await control.evaluate((el: HTMLTextAreaElement) =>
      el.setSelectionRange(el.value.length, el.value.length),
    );
  const want = expected(kind, target, key, start);
  // Hold delivery, so the choices are read as they were when the key sent.
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await page.keyboard.press(key);
  await page.waitForTimeout(150);
  const card = page.getByTestId("ask-card");
  const gone = !(await card.count());
  const state = gone ? ({} as State) : await read(page);
  const focus = await page.evaluate(() => {
    const el = document.activeElement as HTMLElement | null;
    if (el instanceof HTMLInputElement) {
      const block = el.closest(".qblock");
      return el.closest(".opt-pick")
        ? `typed radio ${[...document.querySelectorAll(".qblock")].indexOf(block!)}`
        : "";
    }
    return el?.dataset.option === "3" ? "typed radio 0" : "";
  });
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  // A send is written to the outbox before it goes: wait for the ones expected, then a moment more
  // for any that should not be there.
  if (want.sent.length)
    await expect
      .poll(async () => (await sends(page)).length)
      .toBeGreaterThanOrEqual(want.sent.length)
      .catch(() => {});
  await page.waitForTimeout(150);
  const sent = await sends(page);
  let next: Outcome["next"] = "sent";
  if (!sent.some(isAnswer)) {
    const send = card.locator(".ask-actions .btn-primary");
    if (!gone && (await card.getAttribute("data-collapsed")) === "true") {
      await card.locator(".ask-head").click();
      // An expanded card takes no press for a moment.
      await page.waitForTimeout(700);
    }
    if (gone || !(await send.count())) next = "no Send";
    else if (await send.isDisabled()) next = "disabled";
    else {
      const before = sent.length;
      await send.click();
      await expect
        .poll(async () => (await sends(page)).length)
        .toBeGreaterThan(before)
        .catch(() => {});
      await page.waitForTimeout(150);
      next = (await sends(page)).slice(before);
    }
  }
  const activates = key === "Enter" || key.endsWith("Space");
  // Releasing the prompt replaces the question with the screen's card: nothing is chosen there.
  if (target === "release" && activates)
    return {
      got: { ...state, sent, next },
      want: {
        q0: undefined as unknown as Q0,
        q1: [],
        text0: "",
        text1: "",
        sent: [],
        next: "disabled",
      },
      focus,
    };
  const delivers = payload(kind, want.state);
  const after = want.sent.some(isAnswer)
    ? "sent"
    : delivers
      ? [delivers]
      : "disabled";
  return {
    got: { ...state, sent, next },
    want: { ...want.state, sent: want.sent, next: after },
    focus,
  };
}

test.describe("keyboard matrix", () => {
  test.use({ viewport: { width: 1440, height: 900 } });
  for (const kind of ["single", "several"] as const)
    for (const target of targets[kind])
      for (const checked of [true, false])
        test(`${kind} card, ${target}, typed answer ${checked ? "checked" : "unchecked"}`, async ({
          page,
        }) => {
          test.setTimeout(180_000);
          for (const key of keys) {
            const { got, want, focus } = await press(
              page,
              kind,
              target,
              key,
              checked,
            );
            expect.soft(got, `${key}`).toEqual(want);
            // Escape in a field goes to that question's typed radio.
            if (key === "Escape" && target.startsWith("field"))
              expect
                .soft(focus, `${key} focus`)
                .toBe(`typed radio ${target === "field1" ? 1 : 0}`);
          }
        });

  // Nothing Tab reaches on a card is missing from the matrix.
  for (const kind of ["single", "several"] as const)
    test(`${kind} card: every control Tab reaches is in the matrix`, async ({
      page,
    }) => {
      await setUp(page, kind, "head", false);
      for (const target of targets[kind])
        await locate(page, kind, target).evaluate((el) =>
          el.setAttribute("data-in-matrix", ""),
        );
      await page.getByTestId("ask-card").locator(".ask-head").focus();
      for (let i = 0; i < 30; i++) {
        const inside = await page.evaluate(() => {
          const el = document.activeElement!;
          return el.closest("[data-testid=ask-card]")
            ? el.hasAttribute("data-in-matrix")
              ? "listed"
              : el.outerHTML.slice(0, 120)
            : "left";
        });
        if (inside === "left") break;
        expect(inside).toBe("listed");
        await page.keyboard.press("Tab");
      }
    });

  // Controls that only some states show: none of them chooses or sends an answer. Retry (a push
  // waiting to be confirmed) needs a push the mock hub cannot produce here; the card's key guard
  // covers it as it does any control, and it is not in this traversal.
  const conditional = [
    {
      name: "Cancel",
      reach: async (page: Page) => {
        await page.evaluate(() => window.__mockHub!.online(false));
        await page
          .getByTestId("ask-option")
          .filter({ hasText: "Approve once" })
          .click();
        await page.getByTestId("ask-send").click();
        return page
          .getByTestId("ask-card")
          .getByRole("button", { name: "Cancel" });
      },
    },
    {
      name: "Dismiss",
      reach: async (page: Page) => {
        await page.evaluate(() =>
          window.__mockHub!.inputFailure("screen_changed"),
        );
        await page
          .getByTestId("ask-card")
          .getByRole("button", { name: /^Send Escape/ })
          .click();
        return page
          .getByTestId("ask-card")
          .getByRole("button", { name: "Dismiss" });
      },
    },
    {
      name: "Keys",
      reach: async (page: Page) => {
        await page.evaluate(() =>
          window.__mockHub!.patchAsk({ parsed: false }, "devbox", "approval"),
        );
        return page
          .getByTestId("ask-card")
          .getByRole("button", { name: /^Keys/ });
      },
    },
  ];
  for (const c of conditional)
    test(`${c.name}: its keys never choose or send an answer`, async ({
      newPage,
    }) => {
      test.setTimeout(120_000);
      for (const key of [
        "Enter",
        "Shift+Enter",
        "Control+Enter",
        "Alt+Enter",
        "Meta+Enter",
        "Space",
        "Shift+Space",
      ]) {
        // A fresh page: a held answer is kept in the outbox across loads.
        const page = await newPage({ viewport: { width: 1440, height: 900 } });
        await page.goto("/a/devbox/approval?mock=1");
        const answers = async () => (await sends(page)).filter(isAnswer);
        await expect(page.getByTestId("ask-card")).toBeVisible();
        const control = await c.reach(page);
        await expect(control).toBeVisible();
        const before = await answers();
        const marks = () =>
          page
            .getByTestId("ask-option")
            .evaluateAll((els) =>
              els.map((el) => el.getAttribute("aria-checked")),
            );
        const chosen = await marks();
        await control.focus();
        await page.keyboard.press(key);
        await page.waitForTimeout(150);
        expect(await answers(), key).toEqual(before);
        if (await page.getByTestId("ask-option").count())
          expect(await marks(), key).toEqual(chosen);
        await page.context().close();
      }
    });
});
