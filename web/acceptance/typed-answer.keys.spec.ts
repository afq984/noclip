import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

// The keyboard matrix for the question and approval cards: every control that can hold focus, times
// every key, on each kind of card, with different answers chosen beforehand. Each cell asserts the
// choices and texts at the moment the key sent, what was sent at once, what the next Send delivers,
// whether the card collapsed, the "Press Send to answer" hint, and where the key leaves focus when
// the table says. The expected values are the UX lead's key table
// (tasks/ux-lead/card-keys.md), under council session 029; `expected` states it as rules.
//
// The cards: `single` is one question read from the screen (keycaps 1-3, a typed answer),
// `several` two exact questions (no keycaps), `approval` a permission read from the screen (keycaps
// y, p, n) and `reason` an exact approval whose "No" takes a reason (no keycaps).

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

const kinds = ["single", "several", "approval", "reason"] as const;
type Kind = (typeof kinds)[number];

/** The pick-one group of each kind, in order, and the Choose-any boxes of the second question. */
const radios: Record<Kind, readonly string[]> = {
  single: ["astro", "hugo", "typed"],
  several: ["astro", "hugo", "typed"],
  approval: ["approve", "always", "reject"],
  reason: ["yes", "no"],
};
const boxes = ["search", "dark", "versioned", "typed1"];
/** Keycaps, by the option each one is printed on. */
const keycaps: Record<Kind, Record<string, string>> = {
  single: { "1": "astro", "2": "hugo", "3": "typed" },
  several: {},
  approval: { y: "approve", p: "always", n: "reject" },
  reason: {},
};
const targets: Record<Kind, readonly string[]> = {
  single: ["head", ...radios.single, "field0", "screen", "escape", "send"],
  several: [
    "head",
    ...radios.several,
    "field0",
    ...boxes,
    "field1",
    "screen",
    "escape",
    "release",
    "send",
  ],
  approval: ["head", ...radios.approval, "screen", "escape", "send"],
  // "Show all" is there for this card's long command.
  reason: [
    "head",
    "showall",
    ...radios.reason,
    "reason",
    "screen",
    "escape",
    "release",
    "send",
  ],
};
const paths: Record<Kind, string> = {
  single: "/a/devbox/question?mock=1",
  several: "/a/devbox/question?mock=1&scenario=exact-question",
  approval: "/a/devbox/approval?mock=1",
  reason: "/a/devbox/permission?mock=1&scenario=exact-bash",
};
const fields = ["field0", "field1", "reason"];
/** The option a text field belongs to. */
const owner: Record<string, string> = {
  field0: "typed",
  field1: "typed1",
  reason: "no",
};

interface State {
  /** The chosen option of the pick-one group. */
  q0: string;
  /** The checked boxes of the second question. */
  q1: string[];
  /** The first question's typed text, or the deny reason. */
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

/** The Esc button's key press, which is not an answer. */
const escapeSend = { key: "Escape" };
const isAnswer = (p: object) => !("key" in p);

/** The answer the card holds, or undefined while it cannot be sent. */
function payload(kind: Kind, s: State): object | undefined {
  const text0 = s.text0.trim();
  if (kind === "approval")
    return { option: String(radios.approval.indexOf(s.q0) + 1) };
  if (kind === "reason")
    return s.q0 === "yes"
      ? { option: "allow" }
      : { option: "deny", ...(text0 ? { reason: text0 } : {}) };
  if (s.q0 === "typed" && !text0) return;
  if (kind === "single")
    return s.q0 === "typed"
      ? { option: "3", text: text0 }
      : { option: s.q0 === "hugo" ? "2" : "1" };
  const picks = s.q1.filter((b) => b !== "typed1").map((b) => boxes.indexOf(b));
  const typed = s.q1.includes("typed1");
  const text1 = typed ? s.text1.trim() : "";
  if ((typed && !text1) || (!picks.length && !text1)) return;
  return {
    answers: [
      s.q0 === "typed"
        ? { q: 0, picks: [], text: text0 }
        : { q: 0, picks: [radios.several.indexOf(s.q0)] },
      { q: 1, picks, ...(text1 ? { text: text1 } : {}) },
    ],
  };
}

/** The key table, for a fresh press on a focused control of an expanded card. */
function expected(
  kind: Kind,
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
  const send = () => ({ ...same, sent: [payload(kind, start)!] });
  const escButton = () => ({ ...same, sent: [escapeSend] });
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
    if (target === "reason")
      return {
        ...same,
        state: { ...start, text0: start.text0 + text },
      };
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
  const radio = radios[kind].includes(target);
  const box = kind === "several" && boxes.includes(target);
  const field = fields.includes(target);

  // Ctrl, Alt or Meta+Enter does nothing; Shift+Enter only adds a line in the deny reason.
  if (key.endsWith("+Enter"))
    return key === "Shift+Enter" && target === "reason" ? typed("\n") : same;
  if (key === "Tab" || key === "Shift+Tab") return same;
  if (key === "Escape")
    return field ? { ...same, focus: owner[target]! } : collapse();
  if (key === "Enter") {
    if (target === "field0") return start.q0 === "typed" ? send() : same;
    if (target === "field1") return start.q1.includes("typed1") ? send() : same;
    if (target === "reason" || target === "send") return send();
    if (target === "escape") return escButton();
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
    if (target === "escape") return escButton();
    if (target === "head") return { ...same, collapsed: true };
    if (radio) return choose(target);
    if (box) return toggle(target);
    return same;
  }
  if (key.startsWith("Arrow")) {
    if (!radio) return same;
    const group = radios[kind];
    const step = key === "ArrowDown" || key === "ArrowRight" ? 1 : -1;
    return choose(
      group[(group.indexOf(target) + step + group.length) % group.length]!,
    );
  }
  // A number or letter: it types in a field, and elsewhere chooses the row that prints it.
  if (field) return typed(key);
  const printed = keycaps[kind][key];
  if (!printed) return same;
  // The typed answer's number also goes to its field.
  return choose(printed, printed === "typed" ? "field0" : printed);
}

const locate = (page: Page, kind: Kind, target: string): Locator => {
  const card = page.getByTestId("ask-card");
  const block = (n: number) => card.locator(".qblock").nth(n);
  if (target === "head") return card.locator(".ask-head");
  if (target === "screen")
    return card.getByRole("button", { name: "Show screen" });
  if (target === "escape")
    return card.getByRole("button", { name: /^Send Escape/ });
  if (target === "release") return card.getByTestId("ask-release");
  if (target === "send") return card.locator(".ask-actions .btn-primary");
  if (target === "showall") return card.getByTestId("ask-show-all");
  if (target === "reason") return card.getByTestId("ask-reason");
  if (target === "field0") return card.getByTestId("ask-text").first();
  if (target === "field1") return block(1).getByTestId("ask-text");
  if (boxes.includes(target))
    return block(1).getByTestId("ask-option").nth(boxes.indexOf(target));
  if (kind === "several")
    return block(0)
      .getByTestId("ask-option")
      .nth(radios.several.indexOf(target));
  const at = radios[kind].indexOf(target);
  const n = kind === "reason" ? (at === 0 ? "allow" : "deny") : String(at + 1);
  return card.locator(`[data-option="${n}"]`);
};

/** The card's choices and texts, and which control has focus, by the names above. */
const read = (page: Page, kind: Kind) =>
  page.evaluate(
    ({ kind, radios, boxes }) => {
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
              "[data-testid=ask-text], [data-testid=ask-reason]",
            ),
          ].map((t) => t.value)
        : [];
      // Both cards with a deny reason keep it while "No" is chosen.
      const group = first ? options(first) : [];
      let focus = "";
      if (active?.matches(".ask-head")) focus = "head";
      else if (active?.matches("textarea.reason")) focus = "reason";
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
    { kind, radios: radios[kind], boxes },
  );

const sends = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().sends.map((s) => s.request.payload),
  );

/** Which variant of the card a cell starts from, as the state it holds. */
async function setUp(
  page: Page,
  kind: Kind,
  target: string,
  variant: boolean,
): Promise<State> {
  await page.goto(paths[kind]);
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  const state: State = { q0: "", q1: [], text0: "", text1: "" };
  if (kind === "approval") {
    state.q0 = variant ? "reject" : "approve";
    await locate(page, kind, state.q0).click();
  } else if (kind === "reason") {
    state.q0 = variant ? "no" : "yes";
    await locate(page, kind, state.q0).click();
    if (variant) {
      await card.getByTestId("ask-reason").fill("why");
      state.text0 = "why";
    }
  } else if (kind === "single") {
    state.q0 = variant ? "typed" : "hugo";
    state.text0 = "Keep this";
    await card.getByTestId("ask-text").fill("Keep this");
    if (!variant) await locate(page, kind, "hugo").click();
  } else {
    // The variant is the typed answer of the question the control belongs to.
    const second = [...boxes, "field1"].includes(target);
    const blocks = card.locator(".qblock");
    await blocks
      .nth(1)
      .getByRole("checkbox", { name: /Search/ })
      .check();
    await blocks.nth(0).getByTestId("ask-text").fill("Keep this");
    await blocks.nth(1).getByTestId("ask-text").fill("Feeds");
    if (!(second && variant))
      await blocks.nth(1).locator("label.opt-pick").click();
    state.q0 = !second && variant ? "typed" : "hugo";
    if (state.q0 === "hugo")
      await blocks.nth(0).getByRole("radio", { name: /Hugo/ }).click();
    state.q1 = second && variant ? ["search", "typed1"] : ["search"];
    state.text0 = "Keep this";
    state.text1 = "Feeds";
  }
  return state;
}

async function press(
  page: Page,
  kind: Kind,
  target: string,
  key: Key,
  variant: boolean,
): Promise<{ got: Outcome; want: Outcome }> {
  const start = await setUp(page, kind, target, variant);
  const control = locate(page, kind, target);
  await expect(control).toBeVisible();
  await control.focus();
  if (fields.includes(target))
    await control.evaluate((el: HTMLTextAreaElement) =>
      el.setSelectionRange(el.value.length, el.value.length),
    );
  const want = expected(kind, target, key, start);
  // Hold delivery, so the card is read as it was when the key sent.
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await page.keyboard.press(key);
  await page.waitForTimeout(150);
  const activates = key === "Enter" || key.endsWith("Space");
  // Releasing the prompt replaces the card: read the replacement, not the one that was there.
  if (target === "release" && activates)
    await expect(page.getByTestId("ask-card")).toHaveAttribute(
      "data-dialog",
      /_fallback$/,
    );
  const seen = await read(page, kind);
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
  if (!sent.some(isAnswer)) {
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
  // The screen's card that replaces it has nothing chosen or typed.
  if (target === "release" && activates)
    return {
      got,
      want: {
        q0: "",
        q1: [],
        text0: "",
        text1: "",
        sent: [],
        next: "disabled",
        collapsed: false,
        hint: false,
      },
    };
  // The reason field shows, with what was typed, only while "No" is chosen.
  if (kind === "reason" && want.state.q0 === "yes")
    want.state = { ...want.state, text0: "" };
  const delivers = payload(kind, want.state);
  return {
    got,
    want: {
      ...want.state,
      sent: want.sent,
      next: want.sent.some(isAnswer)
        ? "sent"
        : delivers
          ? [delivers]
          : "disabled",
      collapsed: want.collapsed,
      hint: want.hint,
      ...(want.focus ? { focus: want.focus } : {}),
    },
  };
}

test.describe("keyboard matrix", () => {
  test.use({ viewport: { width: 1440, height: 900 } });
  for (const kind of kinds)
    for (const target of targets[kind])
      for (const variant of [true, false]) {
        // The reason field is there only while "No" is chosen.
        if (target === "reason" && !variant) continue;
        test(`${kind} card, ${target}, variant ${variant ? "A" : "B"}`, async ({
          page,
        }) => {
          test.setTimeout(180_000);
          for (const key of keys) {
            const { got, want } = await press(page, kind, target, key, variant);
            expect.soft(got, `${key}`).toEqual(want);
          }
        });
      }

  // Nothing Tab reaches on a card is missing from the matrix.
  for (const kind of kinds)
    test(`${kind} card: every control Tab reaches is in the matrix`, async ({
      page,
    }) => {
      await setUp(page, kind, "head", true);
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
        await page.goto(paths.approval);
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
