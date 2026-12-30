import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The keyboard matrix for the question card: every control that can hold focus, times
// every key, on both questions, with different answers chosen beforehand. Each cell asserts the
// choices and texts at the moment the key sent, what was sent at once, what the next Send delivers,
// whether the card collapsed, the "Press Send to answer" hint, and where the key leaves focus when
// the table says. The expected values are the UX lead's key table
// (tasks/ux-lead/card-keys.md), under council session 029; `expected` states it as rules.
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
  "1",
  "2",
  "3",
  "y",
  "p",
  "n",
] as const;
type Key = (typeof keys)[number];

const radios = ["first", "secondChoice", "typed"];
const boxes = ["light", "dark", "typed1"];

const fields = ["field0", "field1"];
/** The option a text field belongs to. */
const owner: Record<string, string> = {
  field0: "typed",
  field1: "typed1",
};

interface State {
  /** The chosen option of the pick-one group. */
  q0: string;
  /** The checked boxes of the second question. */
  q1: string[];
  /** The first question's typed text. */
  text0: string;
  text1: string;
}
interface Outcome extends State {
  sent: object[];
  /** What pressing Send then delivers; a word when there is nothing to press. */
  next: object[] | "sent" | "disabled" | "no Send";
  collapsed: boolean;
  hint: boolean;
  focus?: string;
}

/** The answer the card holds, or undefined while it cannot be sent. */
function payload(s: State, multiple: boolean): object | undefined {
  const text0 = s.text0.trim();
  if (s.q0 === "typed" && !text0) return;
  const picks = s.q1.filter((b) => b !== "typed1").map((b) => boxes.indexOf(b));
  const typed = s.q1.includes("typed1");
  const text1 = typed ? s.text1.trim() : "";
  if (multiple && ((typed && !text1) || (!picks.length && !text1))) return;
  return {
    answers: [
      s.q0 === "typed"
        ? { q: 0, picks: [], text: text0 }
        : { q: 0, picks: [radios.indexOf(s.q0)] },
      ...(multiple ? [{ q: 1, picks, ...(text1 ? { text: text1 } : {}) }] : []),
    ],
  };
}

/** The key table, for a fresh press on a focused control of an expanded card. */
function expected(
  multiple: boolean,
  target: string,
  key: Key,
  start: State,
): {
  state: State;
  sent: object[];
  collapsed: boolean;
  hint: boolean;
  focus?: string;
} {
  const same = { state: start, sent: [], collapsed: false, hint: false };
  const send = () => ({ ...same, sent: [payload(start, multiple)!] });
  const collapse = () => ({ ...same, collapsed: true, focus: "head" });
  const choose = (q0: string, focus = q0) => ({
    ...same,
    state: { ...start, q0 },
    focus,
  });
  const toggle = (box: string) => ({
    ...same,
    state: {
      ...start,
      q1: start.q1.includes(box)
        ? start.q1.filter((b) => b !== box)
        : boxes.filter((b) => b === box || start.q1.includes(b)),
    },
    focus: box,
  });
  /** Typing into a field also chooses that field's answer. */
  const typed = (text: string) => {
    if (target === "field0")
      return {
        ...same,
        state: { ...start, q0: "typed", text0: start.text0 + text },
      };
    return {
      ...same,
      state: {
        ...start,
        q1: boxes.filter((b) => b === "typed1" || start.q1.includes(b)),
        text1: start.text1 + text,
      },
    };
  };
  const radio = radios.includes(target);
  const box = boxes.includes(target);
  const field = fields.includes(target);

  if (key.endsWith("+Enter")) return same;
  if (key === "Tab" || key === "Shift+Tab") return same;
  if (key === "Escape")
    return field ? { ...same, focus: owner[target]! } : collapse();
  if (key === "Enter") {
    if (target === "field0") return start.q0 === "typed" ? send() : same;
    if (target === "field1") return start.q1.includes("typed1") ? send() : same;
    if (target === "send") return send();
    if (target === "head") return { ...same, collapsed: true };
    // On an option Enter only chooses; an already chosen one says to press Send.
    if (radio)
      return start.q0 === target
        ? { ...same, hint: true, focus: target }
        : choose(target);
    if (box) return toggle(target);
    return same;
  }
  if (key === "Space" || key === "Shift+Space") {
    if (field) return typed(" ");
    if (target === "send") return send();
    if (target === "head") return { ...same, collapsed: true };
    if (radio) return choose(target);
    if (box) return toggle(target);
    return same;
  }
  if (key.startsWith("Arrow")) {
    if (!radio) return same;
    const group = radios;
    const step = key === "ArrowDown" || key === "ArrowRight" ? 1 : -1;
    return choose(
      group[(group.indexOf(target) + step + group.length) % group.length]!,
    );
  }
  return field ? typed(key) : same;
}

const locate = (page: Page, target: string): Locator => {
  const card = page.getByTestId("ask-card");
  const block = (n: number) => card.locator(".qblock").nth(n);
  if (target === "head") return card.locator(".ask-head");
  if (target === "send") return card.locator(".ask-actions .btn-primary");
  if (target === "field0") return card.getByTestId("ask-text").first();
  if (target === "field1") return block(1).getByTestId("ask-text");
  if (boxes.includes(target))
    return block(1).getByTestId("ask-option").nth(boxes.indexOf(target));
  return block(0).getByTestId("ask-option").nth(radios.indexOf(target));
};

/** The card's choices and texts, and which control has focus, by the names above. */
const read = (page: Page) =>
  page.evaluate(
    ({ radios, boxes }) => {
      const card = document.querySelector("[data-testid=ask-card]");
      const checked = (el: Element) =>
        el instanceof HTMLInputElement
          ? el.checked
          : el.getAttribute("aria-checked") === "true";
      const active = document.activeElement as HTMLElement | null;
      const blocks = card ? [...card.querySelectorAll(".qblock")] : [];
      const options = (scope: Element) => [
        ...scope.querySelectorAll("[data-testid=ask-option]"),
      ];
      const first = blocks[0] ?? card;
      const texts = card
        ? [
            ...card.querySelectorAll<HTMLTextAreaElement>(
              "[data-testid=ask-text]",
            ),
          ].map((t) => t.value)
        : [];
      const group = first ? options(first) : [];
      let focus = "";
      if (active?.matches(".ask-head")) focus = "head";
      else if (active?.matches("[data-testid=ask-text]"))
        focus = `field${Math.max(
          0,
          blocks.findIndex((b) => b.contains(active)),
        )}`;
      else if (active?.matches("[data-testid=ask-option]")) {
        const at = blocks.findIndex((b) => b.contains(active));
        const index = options(at < 0 ? card! : blocks[at]!).indexOf(active);
        focus = at === 1 ? boxes[index]! : radios[index]!;
      }
      return {
        state: {
          q0: radios[group.findIndex(checked)] ?? "",
          q1: blocks[1]
            ? boxes.filter((_, i) => checked(options(blocks[1]!)[i]!))
            : [],
          text0: texts[0] ?? "",
          text1: texts[1] ?? "",
        },
        focus,
        collapsed: card?.getAttribute("data-collapsed") === "true",
        hint: !!card?.textContent?.includes("Press Send to answer"),
      };
    },
    { radios, boxes },
  );

const sends = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => s.request.payload),
  );

/** Which variant of the card a cell starts from, as the state it holds. */
async function setUp(
  page: Page,

  multiple: boolean,
  target: string,
  variant: boolean,
): Promise<State> {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question" +
      (multiple ? "-long" : ""),
  );
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  const state: State = { q0: "", q1: [], text0: "", text1: "" };
  if (!multiple) {
    state.q0 = variant ? "typed" : "secondChoice";
    state.text0 = "Keep this";
    await card.getByTestId("ask-text").fill(state.text0);
    if (!variant) await locate(page, state.q0).click();
  } else {
    // The variant is the typed answer of the question the control belongs to.
    const second = [...boxes, "field1"].includes(target);
    const blocks = card.locator(".qblock");
    await blocks.nth(1).getByRole("checkbox", { name: /Light/ }).check();
    await blocks.nth(0).getByTestId("ask-text").fill("Keep this");
    await blocks.nth(1).getByTestId("ask-text").fill("Feeds");
    if (!(second && variant))
      await blocks.nth(1).locator("label.opt-pick").click();
    state.q0 = !second && variant ? "typed" : "secondChoice";
    if (state.q0 === "secondChoice")
      await blocks
        .nth(0)
        .getByRole("radio", { name: /Docusaurus/ })
        .click();
    state.q1 = second && variant ? ["light", "typed1"] : ["light"];
    state.text0 = "Keep this";
    state.text1 = "Feeds";
  }
  return state;
}

async function press(
  page: Page,

  multiple: boolean,
  target: string,
  key: Key,
  variant: boolean,
): Promise<{ got: Outcome; want: Outcome }> {
  const start = await setUp(page, multiple, target, variant);
  const control = locate(page, target);
  await expect(control).toBeVisible();
  await control.focus();
  if (fields.includes(target))
    await control.evaluate((el: HTMLTextAreaElement) =>
      el.setSelectionRange(el.value.length, el.value.length),
    );
  const want = expected(multiple, target, key, start);
  // Hold delivery, so the card is read as it was when the key sent.
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await page.keyboard.press(key);
  await page.waitForTimeout(150);
  const seen = await read(page);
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
  const card = page.getByTestId("ask-card");
  let next: Outcome["next"] = "sent";
  if (!sent.length) {
    const button = card.locator(".ask-actions .btn-primary");
    if (seen.collapsed) {
      await card.locator(".ask-head").click();
      // An expanded card takes no press for a moment.
      await page.waitForTimeout(700);
    }
    if (!(await button.count())) next = "no Send";
    else if (await button.isDisabled()) next = "disabled";
    else {
      const before = sent.length;
      await button.click();
      await expect
        .poll(async () => (await sends(page)).length)
        .toBeGreaterThan(before)
        .catch(() => {});
      await page.waitForTimeout(150);
      next = (await sends(page)).slice(before);
    }
  }
  const got: Outcome = {
    ...seen.state,
    sent,
    next,
    collapsed: seen.collapsed,
    hint: seen.hint,
    ...(want.focus ? { focus: seen.focus } : {}),
  };
  const delivers = payload(want.state, multiple);
  return {
    got,
    want: {
      ...want.state,
      sent: want.sent,
      next: want.sent.length ? "sent" : delivers ? [delivers] : "disabled",
      collapsed: want.collapsed,
      hint: want.hint,
      ...(want.focus ? { focus: want.focus } : {}),
    },
  };
}

for (const multiple of [false, true])
  test.describe(multiple ? "several questions" : "one question", () => {
    const targets = [
      "head",
      ...radios,
      "field0",
      ...(multiple ? [...boxes, "field1"] : []),
      "send",
    ];
    test.use({ viewport: { width: 1440, height: 900 } });
    for (const target of targets)
      for (const variant of [true, false]) {
        test(`question card, ${target}, variant ${variant ? "A" : "B"}`, async ({
          page,
        }) => {
          test.setTimeout(180_000);
          for (const key of keys) {
            const { got, want } = await press(
              page,
              multiple,
              target,
              key,
              variant,
            );
            expect.soft(got, `${key}`).toEqual(want);
          }
        });
      }

    // Nothing Tab reaches on a card is missing from the matrix.
    test(`question card: every control Tab reaches is in the matrix`, async ({
      page,
    }) => {
      await setUp(page, multiple, "head", true);
      for (const target of targets)
        await locate(page, target).evaluate((el) =>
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
  });
