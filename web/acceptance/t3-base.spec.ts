import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// T3 Code's base (docs/decisions.md, Look and feel): its tokens and the measurements of its
// sidebar, header, user message and composer, at both sizes and in both themes.
const boxes = "?mock=1&scenario=boxes";
/** What a CSS value resolves to on this page, for comparing with an element's style. */
const resolve = (page: Page, property: string, value: string) =>
  page.evaluate(
    ([property, value]) => {
      const probe = document.createElement("span");
      probe.style.setProperty(property!, value!);
      document.body.append(probe);
      const computed = getComputedStyle(probe).getPropertyValue(property!);
      probe.remove();
      return computed;
    },
    [property, value],
  );
/** Opaque sRGB of an element's background painted over the given base colour. */
const pixel = (page: Page, selector: string, base: string) =>
  page
    .locator(selector)
    .first()
    .evaluate((el, base) => {
      const canvas = document.createElement("canvas");
      canvas.width = canvas.height = 1;
      const context = canvas.getContext("2d", { willReadFrequently: true })!;
      for (const fill of [base, getComputedStyle(el).backgroundColor]) {
        context.fillStyle = fill;
        context.fillRect(0, 0, 1, 1);
      }
      return [...context.getImageData(0, 0, 1, 1).data.slice(0, 3)];
    }, base);
const near = (actual: number[], expected: number[]) =>
  expect(
    Math.max(...actual.map((v, i) => Math.abs(v - expected[i]!))),
  ).toBeLessThanOrEqual(1);
// T3 Code's sidebar, zinc-50 and black, with an open row of white or 15 % of #f1f3f7. The hover is
// noclip's own, 6 % of zinc-900 or 9 % of white: T3 Code's can hardly be seen.
const sidebar = {
  light: {
    list: [250, 250, 250],
    selected: [255, 255, 255],
    hover: [236, 236, 237],
  },
  dark: { list: [0, 0, 0], selected: [36, 36, 37], hover: [23, 23, 23] },
};
const box = (page: Page, selector: string) =>
  page
    .locator(selector)
    .first()
    .evaluate((el) => {
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right, width: r.width, height: r.height };
    });

for (const colorScheme of ["light", "dark"] as const)
  for (const { width, height, touch } of [
    { width: 390, height: 844, touch: true },
    { width: 1440, height: 900, touch: false },
  ])
    test(`T3 Code's base at ${width}px, ${colorScheme}`, async ({
      newPage,
    }) => {
      const page = await newPage({
        viewport: { width, height },
        colorScheme,
        hasTouch: touch,
      });
      await page.goto(`/${boxes}`);
      await expect(page.getByTestId("app-ready")).toBeVisible();
      // The canvas is zinc-25 in light and true black in dark.
      await expect(page.locator("body")).toHaveCSS(
        "background-color",
        colorScheme === "dark"
          ? "rgb(0, 0, 0)"
          : await resolve(page, "color", "oklch(99.2% 0 0)"),
      );
      const expected = sidebar[colorScheme];
      const base = colorScheme === "dark" ? "#000" : "#fff";
      near(await pixel(page, "[data-testid=agents-list]", base), expected.list);
      const row = page
        .getByTestId("box-group")
        .locator('[data-agent="local/web-claude"]');
      await expect(row).toHaveCSS("border-radius", "8px");
      // A one-line row is T3 Code's 32 px with a mouse: 20 px of text and 6 px of padding. On
      // touch it's as high as a two-line one, 50 px, so that no row moves when a line comes.
      const oneLine = page
        .getByTestId("box-group")
        .locator('[data-agent="local/api-claude"]');
      expect(
        (
          await box(
            page,
            '[data-testid=box-group] [data-agent="local/api-claude"]',
          )
        ).height,
      ).toBe(touch ? 50 : 32);
      await oneLine.hover();
      near(
        await pixel(
          page,
          '[data-testid=box-group] [data-agent="local/api-claude"]',
          `rgb(${expected.list})`,
        ),
        // A finger leaves no hover behind.
        touch ? expected.list : expected.hover,
      );
      await row.click();
      if (!touch) {
        // T3 Code's is 256; from a window of 1100 px on, names have more room here.
        expect((await box(page, ".desktop-agents")).width).toBe(288);
        await page.mouse.move(width - 8, height / 2);
        near(
          await pixel(
            page,
            '[data-testid=box-group] [data-agent="local/web-claude"]',
            `rgb(${expected.list})`,
          ),
          expected.selected,
        );
      }
      expect((await box(page, ".conv-header")).height).toBe(52);
      // The user's turn is a right-aligned bubble with a 16 px radius.
      const bubble = page.locator(".msg-user").first();
      await expect(bubble).toHaveCSS("border-radius", "16px");
      const column = await box(page, ".col");
      const turn = await box(page, ".msg-user");
      expect(Math.round(turn.right)).toBe(Math.round(column.right));
      expect(turn.left).toBeGreaterThan(column.left);
      if (!touch) {
        expect(column.width).toBe(736);
        // The composer and the Ask card share the transcript's 46rem column.
        const dock = await box(page, ".dock-inner");
        expect([dock.left, dock.right]).toEqual([column.left, column.right]);
      }
      // The composer is a 16 px card around the field, with a round Send.
      const composer = page.locator(".composer");
      await expect(composer).toHaveCSS("border-radius", "16px");
      await expect(composer).toHaveCSS(
        "background-color",
        await resolve(page, "background-color", "var(--bg-card)"),
      );
      await expect(page.getByTestId("composer-input")).toHaveCSS(
        "border-top-color",
        "rgba(0, 0, 0, 0)",
      );
      const send = await box(page, "[data-testid=composer-send]");
      expect(send.width).toBe(touch ? 44 : 32);
      await expect(page.getByTestId("composer-send")).toHaveCSS(
        "border-radius",
        "999px",
      );
      // With the cursor in its field, the card's line is darker, without a ring.
      const line = () =>
        composer.evaluate((el) => getComputedStyle(el).borderTopColor);
      await page.getByTestId("composer-input").focus();
      expect(await line()).toBe(
        await resolve(page, "color", "var(--border-focus)"),
      );
      await expect(composer).toHaveCSS("outline-style", "none");
      await page.getByTestId("composer-input").blur();
      expect(await line()).toBe(await resolve(page, "color", "var(--border)"));
    });

for (const lines of [0, 3, 4, 6])
  test(`on a short touch screen Screen's Keys stay whole with the Ask card open and a ${lines}-line draft`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: 390, height: 568 },
      hasTouch: true,
    });
    await page.goto("/a/devbox/permission?mock=1&view=screen");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const card = page.getByTestId("ask-card");
    if (lines) {
      await page
        .getByTestId("composer-input")
        .fill(
          Array.from({ length: lines }, (_, n) => `line ${n + 1}`).join("\n"),
        );
      // Focusing the composer on touch folds the card; reopen it as the owner would.
      if ((await card.getAttribute("data-collapsed")) === "true")
        await page.getByTestId("ask-toggle").tap();
    }
    await expect(card).toHaveAttribute("data-collapsed", "false");
    const keys = page.getByTestId("screen-keys");
    await expect(keys).toBeVisible();
    const hit = await keys.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const body = el.closest(".conversation-body")!.getBoundingClientRect();
      const centre = document.elementFromPoint(
        r.x + r.width / 2,
        r.y + r.height / 2,
      );
      return {
        height: r.height,
        inside: r.top >= body.top && r.bottom <= body.bottom,
        centre: !!centre && el.contains(centre),
        x: r.x + r.width / 2,
        y: r.y + r.height / 2,
      };
    });
    expect([hit.height, hit.inside, hit.centre]).toEqual([44, true, true]);
    // The composer stays whole below: the Ask card is what gave way.
    const send = await page.getByTestId("composer-send").evaluate((el) => {
      const r = el.getBoundingClientRect();
      const centre = document.elementFromPoint(
        r.x + r.width / 2,
        r.y + r.height / 2,
      );
      return r.bottom <= innerHeight && !!centre && el.contains(centre);
    });
    expect(send).toBe(true);
    // A tap at the physical centre opens the key pad.
    await page.touchscreen.tap(hit.x, hit.y);
    await expect(page.locator("#keypad")).toBeVisible();
  });

for (const viewport of [
  { width: 844, height: 390 },
  { width: 667, height: 375 },
])
  test(`in landscape at ${viewport.width}x${viewport.height} Screen's Ask card scrolls to a choice; Select, then Send`, async ({
    newPage,
  }) => {
    const page = await newPage({ viewport, hasTouch: true });
    await page.goto("/a/devbox/permission?mock=1&view=screen");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const card = page.getByTestId("ask-card");
    await expect(card).toHaveAttribute("data-collapsed", "false");
    const option = card.getByTestId("ask-option").nth(1);
    await option.scrollIntoViewIfNeeded();
    // The whole option row shows: neither the head nor the actions cover it.
    const shown = await option.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const top = document.elementFromPoint(r.x + 12, r.y + 4);
      const bottom = document.elementFromPoint(r.x + 12, r.bottom - 4);
      return !!top && el.contains(top) && !!bottom && el.contains(bottom);
    });
    expect(shown).toBe(true);
    await option.tap();
    await expect(option).toHaveAttribute("aria-checked", "true");
    expect(
      await page.evaluate(() => window.__mockHub!.inspect().sends.length),
    ).toBe(0);
    const send = card.getByTestId("ask-send");
    await send.scrollIntoViewIfNeeded();
    await send.tap();
    await expect
      .poll(() => page.evaluate(() => window.__mockHub!.inspect().sends.length))
      .toBe(1);
  });

for (const touch of [false, true])
  test(`question cards use T3 Code's rows and the composer keeps one Send arrow, ${touch ? "touch" : "mouse"}`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: touch
        ? { width: 390, height: 844 }
        : { width: 1440, height: 900 },
      hasTouch: touch,
    });
    await page.goto(`/a/local/api-claude${boxes}`);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const card = page.getByTestId("ask-card");
    await card.getByRole("radio", { name: /Astro/ }).check();
    const size = touch ? 18 : 16;
    // Every radio is a true circle at T3 Code's size, the chosen one included.
    for (const radio of await card.locator('input[type="radio"]').all()) {
      const r = (await radio.boundingBox())!;
      expect([r.width, r.height]).toEqual([size, size]);
      await expect(radio).toHaveCSS("border-radius", "999px");
    }
    // Rows sit flush: the label starts 10 px after the radio, with no gutter column.
    const row = card.locator(".opt").first();
    const radio = (await row.locator("input").boundingBox())!;
    const label = (await row.locator(".label").boundingBox())!;
    expect(Math.round(label.x - (radio.x + radio.width))).toBe(10);
    expect((await row.boundingBox())!.height).toBeGreaterThanOrEqual(
      touch ? 44 : 32,
    );
    // The typed-answer radio is level with the middle of its field's first line.
    const line = touch ? 22 : 16;
    const typed = card.locator(".opt--text");
    const pick = (await typed.locator('input[type="radio"]').boundingBox())!;
    const field = (await typed.getByTestId("ask-text").boundingBox())!;
    expect(
      Math.abs(pick.y + pick.height / 2 - (field.y + line)),
    ).toBeLessThanOrEqual(1);
    // The chosen row keeps its rounded ends inside the card: nothing scrolls sideways.
    expect(await card.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(
      true,
    );
    const chosen = (await card
      .locator(".opt:has(input:checked)")
      .boundingBox())!;
    const cardBox = (await card.boundingBox())!;
    expect(chosen.x).toBeGreaterThanOrEqual(cardBox.x);
    expect(chosen.x + chosen.width).toBeLessThanOrEqual(
      cardBox.x + cardBox.width,
    );
    // Everything beside the typed answer's field selects it: the row's padding, the radio and the gap.
    const rowBox = (await typed.boundingBox())!;
    const misses = await typed.evaluate(
      (el, { from, to, y }) => {
        const pick = el.querySelector(".opt-pick")!;
        const out: number[] = [];
        for (let x = Math.ceil(from); x < to; x += 2) {
          const hit = document.elementFromPoint(x, y);
          if (
            !hit ||
            !(pick.contains(hit) || hit.matches("[data-testid=ask-text]"))
          )
            out.push(x);
        }
        return out;
      },
      { from: rowBox.x + 1, to: field.x, y: field.y + line },
    );
    expect(misses).toEqual([]);
    await page.mouse.click(rowBox.x + 3, field.y + line);
    await expect(typed.locator('input[type="radio"]')).toBeChecked();
    // Queue keeps the Send arrow; its state line sits inside the composer card.
    await expect(
      page.locator(".composer .send svg path").first(),
    ).toHaveAttribute("d", "M10 16V4.5M5 9.5l5-5 5 5");
    await expect(page.locator(".composer #composer-hint")).toHaveText(
      /Goes in once the question is answered/i,
    );
  });

test("a box agent's message shows whether noclip held it or the agent took it", async ({
  page,
}) => {
  await page.goto(`/a/local/web-claude${boxes}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  await field.fill("First");
  await page.getByTestId("composer-send").click();
  await expect(page.locator(".conv-header .meta")).toContainText("Working");
  await expect(page.locator("#composer-hint")).toHaveText(
    /Goes in at a safe point, without interrupting/i,
  );
  await field.fill("Second");
  await page.getByTestId("composer-send").click();
  const second = page
    .getByTestId("pending-message")
    .filter({ hasText: "Second" });
  await expect(second).toContainText("Waiting · goes in at a safe point");
  // Once the agent takes it, the agent's own record replaces the pending message.
  await expect(second).toHaveCount(0, { timeout: 10_000 });
  await expect(
    page.getByTestId("transcript").locator(".msg-user", { hasText: "Second" }),
  ).toHaveCount(1);
});

test("in forced colours the chosen radio keeps a distinct shape after focus moves on", async ({
  newPage,
}) => {
  const page = await newPage({ viewport: { width: 1440, height: 900 } });
  await page.emulateMedia({ forcedColors: "active" });
  for (const [path, chosen, other] of [
    [
      `/a/local/api-claude${boxes}`,
      'input[type="radio"]:checked',
      'input[type="radio"]:not(:checked)',
    ],
    [
      "/a/devbox/permission?mock=1",
      '[aria-checked="true"] > .radio',
      '[aria-checked="false"] > .radio',
    ],
  ] as const) {
    await page.goto(path);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const card = page.getByTestId("ask-card");
    await card.getByTestId("ask-option").first().click();
    await card.getByTestId("ask-send").focus();
    const width = (selector: string) =>
      card
        .locator(selector)
        .first()
        .evaluate((el) => parseFloat(getComputedStyle(el).borderTopWidth));
    expect(await width(chosen)).toBeGreaterThanOrEqual(4);
    expect(await width(other)).toBe(1);
  }
});

test("the busy box agent's state line fits a phone", async ({ newPage }) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
  });
  await page.goto(`/a/local/web-claude${boxes}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByTestId("composer-input").fill("First");
  await page.getByTestId("composer-send").tap();
  await expect(page.locator(".conv-header .meta")).toContainText("Working");
  const hint = page.locator("#composer-hint");
  await expect(hint).toHaveText(/without interrupting/i);
  expect(await hint.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(
    true,
  );
});

/** Drags the dock up with a finger, as a user can, then checks the control is whole on screen,
 * clear of the bottom safe area, and on top. Nothing scrolls programmatically, so a dock the user
 * can't scroll fails. */
async function reachable(page: Page, testId: string, inset = 0) {
  const cdp = await page.context().newCDPSession(page);
  const dock = (await page.locator(".conversation-dock").boundingBox())!;
  const bottom = Math.min(dock.y + dock.height, page.viewportSize()!.height);
  for (let drag = 0; drag < 2; drag++) {
    const x = dock.x + 24,
      y = bottom - 24;
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: [{ x, y }],
    });
    for (let step = 1; step <= 10; step++)
      await cdp.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        touchPoints: [{ x, y: y - step * 15 }],
      });
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchEnd",
      touchPoints: [],
    });
  }
  await page.waitForTimeout(200);
  await cdp.detach();
  return page.getByTestId(testId).evaluate((el, inset) => {
    const r = el.getBoundingClientRect();
    const centre = document.elementFromPoint(
      r.x + r.width / 2,
      r.y + r.height / 2,
    );
    return {
      whole: r.top >= 0 && r.bottom <= innerHeight - inset,
      onTop: !!centre && el.contains(centre),
      x: r.x + r.width / 2,
      y: r.y + r.height / 2,
    };
  }, inset);
}

for (const viewport of [
  { width: 667, height: 375 },
  { width: 844, height: 390 },
])
  test(`in landscape at ${viewport.width}x${viewport.height} with Keys open and a two-line draft, Type stays reachable`, async ({
    newPage,
  }) => {
    const page = await newPage({ viewport, hasTouch: true });
    // A phone's home indicator: the dock must end clear of it, even when it scrolls.
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", {
      insets: { bottom: 21 },
    });
    await page.goto("/a/local/claude?mock=1&view=screen");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.getByTestId("screen-keys").tap();
    await expect(page.locator("#keypad")).toBeVisible();
    const field = page.getByTestId("composer-input");
    // Line breaks, as the review typed them: Type must still be reachable.
    await field.fill("echo 1\necho 2");
    await field.evaluate((el) => el.blur());
    let type = await reachable(page, "composer-send", 21);
    expect([type.whole, type.onTop]).toEqual([true, true]);
    // A long command that wraps to two lines: the mock takes raw input only without line breaks.
    await field.fill(`echo ${"x".repeat(140)}`);
    await field.evaluate((el) => el.blur());
    expect(
      await field.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeGreaterThan(60);
    type = await reachable(page, "composer-send", 21);
    expect([type.whole, type.onTop]).toEqual([true, true]);
    await page.touchscreen.tap(type.x, type.y);
    await expect
      .poll(() =>
        page.evaluate(() =>
          window.__mockHub!.inspect().sends.map((s) => ({
            kind: s.request.kind,
            submit:
              "submit" in s.request.payload
                ? s.request.payload.submit
                : undefined,
          })),
        ),
      )
      .toEqual([{ kind: "raw", submit: false }]);
  });

test("at 667x375 Screen, an open approval and a six-line draft keep the composer's action reachable", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 667, height: 375 },
    hasTouch: true,
  });
  await page.goto("/a/devbox/permission?mock=1&view=screen");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page
    .getByTestId("composer-input")
    .fill(Array.from({ length: 6 }, (_, n) => `line ${n + 1}`).join("\n"));
  const card = page.getByTestId("ask-card");
  if ((await card.getAttribute("data-collapsed")) === "true")
    await page.getByTestId("ask-toggle").tap();
  await expect(card).toHaveAttribute("data-collapsed", "false");
  const action = await reachable(page, "composer-send");
  expect([action.whole, action.onTop]).toEqual([true, true]);
  const keys = await reachable(page, "screen-keys");
  expect([keys.whole, keys.onTop]).toEqual([true, true]);
});

test("a rejected send never loses the draft", async ({ newPage }) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
  });
  const sends = () =>
    page.evaluate(() => window.__mockHub!.inspect().sends.length);
  await page.goto("/a/local/claude?mock=1&view=screen");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  // Type takes one line: a draft with a line break stays, with the reason.
  await page.getByTestId("screen-keys").tap();
  await field.fill("echo 1\necho 2");
  await page.getByTestId("composer-send").tap();
  await expect(page.getByRole("alert")).toContainText("Type sends one line");
  await expect(field).toHaveValue("echo 1\necho 2");
  expect(await sends()).toBe(0);
  // A send the hub rejects outright comes back to the draft.
  await page.getByRole("button", { name: "Dismiss" }).click();
  await page.getByTestId("screen-keys").tap();
  await expect(page.locator("#keypad")).toHaveCount(0);
  await field.fill("bad\u0001text");
  await page.getByTestId("composer-send").tap();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(field).toHaveValue("bad\u0001text");
  expect(await sends()).toBe(0);
});

test("a rejection after a reload restores only the rejected send", async ({
  page,
}) => {
  await page.goto("/a/local/live?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  for (const text of ["already queued", "also queued"]) {
    await field.fill(text);
    await page.getByTestId("composer-send").click();
    await expect(field).toHaveValue("");
  }
  const queued = () =>
    page.evaluate(() =>
      window
        .__mockHub!.inspect()
        .sends.filter((s) => s.state.state === "queued")
        .map((s) =>
          "text" in s.request.payload ? s.request.payload.text : "",
        ),
    );
  await expect.poll(queued).toEqual(["already queued", "also queued"]);
  const accepted = () =>
    page.evaluate(() =>
      window
        .__mockHub!.inspect()
        .sends.map((s) => ({ id: s.request.id, rid: s.request.rid })),
    );
  const first = await accepted();
  expect(first).toHaveLength(2);
  // After the reload, hold the replayed sends so they are still in flight when the third fails.
  await page.addInitScript(() => {
    let hub: Window["__mockHub"];
    Object.defineProperty(window, "__mockHub", {
      configurable: true,
      get: () => hub,
      set: (value) => {
        hub = value;
        value.holdSendRequests(true);
      },
    });
  });
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("pending-message")).toHaveCount(2);
  await field.fill("bad\u0001msg");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toHaveCount(3);
  // The hub refuses only the third, while the two replays are still sending. Its request ID is
  // new to this load, so the error cannot name a replay.
  await expect
    .poll(() =>
      page.evaluate(() => window.__mockHub!.rejectHeldSend("bad\u0001msg")),
    )
    .toBe(true);
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(field).toHaveValue("bad\u0001msg");
  const pending = page.getByTestId("pending-message");
  await expect(pending).toHaveCount(2);
  await expect(pending.filter({ hasText: "also queued" })).toHaveCount(1);
  // The replays then go through under their original durable IDs.
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect.poll(queued).toEqual(["already queued", "also queued"]);
  const replayed = await accepted();
  expect(replayed.map((s) => s.rid)).toEqual(first.map((s) => s.rid));
  // An error naming an accepted send's request never undoes it, whatever the ID format.
  await page.evaluate((re) => window.__mockHub!.errorFor(re), replayed[1]!.id);
  await expect(field).toHaveValue("bad\u0001msg");
  await expect(pending).toHaveCount(2);
  await expect.poll(queued).toEqual(["already queued", "also queued"]);
});

for (const move of ["conversation", "agent"] as const)
  test(`a rejected Type returns to the conversation it was typed in when the ${move} ${move === "agent" ? "ends" : "moves on"}`, async ({
    page,
  }) => {
    await page.goto("/a/local/claude?mock=1&view=screen");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const field = page.getByTestId("composer-input");
    await page.getByTestId("screen-keys").click();
    await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
    await field.fill("bad\u0001text");
    await page.getByTestId("composer-send").click();
    await expect(field).toHaveValue("");
    await field.fill("new A");
    const journal = () =>
      page.evaluate(
        () =>
          JSON.parse(
            localStorage.getItem("hub-lit-draft-recovery") ?? "{}",
          ) as Record<string, string>,
      );
    if (move === "conversation") {
      await page.evaluate(() =>
        window.__mockHub!.setConversation("local", "claude", "codex/fixture"),
      );
      await expect(field).toHaveValue("");
      await field.fill("new B");
    } else
      await page.evaluate(() =>
        window.__mockHub!.removeAgent("local", "claude"),
      );
    await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
    await expect(page.getByRole("alert")).toBeVisible();
    await expect
      .poll(async () => (await journal())["local/claude/fixture"])
      .toBe("new A\nbad\u0001text");
    if (move === "conversation") {
      expect((await journal())["local/codex/fixture"]).toBe("new B");
      await page.evaluate(() =>
        window.__mockHub!.setConversation("local", "claude", "claude/fixture"),
      );
      await expect(field).toHaveValue("new A\nbad\u0001text");
    }
  });

test("Type's line-break advice offers closing Keys only when that would help", async ({
  page,
}) => {
  await page.goto("/a/sandbox-2/unknown?mock=1&view=screen");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByTestId("composer-input").fill("a\nb");
  await page.getByTestId("composer-send").click({ force: true });
  const alert = page.getByRole("alert");
  await expect(alert).toContainText(
    "Type sends one line. Remove the line breaks.",
  );
  await expect(alert).not.toContainText("close Keys");
  await expect(page.getByTestId("composer-input")).toHaveValue("a\nb");
});

// In a list narrower than 320 px, line 1 is the name and the time; the state word leads line 2.
const rowFacts = (page: Page) =>
  page.locator('[data-testid="agent-row"]').evaluateAll((rows) =>
    // A row in a folded group is not rendered, and has no layout to check.
    rows
      .filter((row) => row.getClientRects().length > 0)
      .map((row) => {
        const line1 = row.querySelector<HTMLElement>(".row-name")!;
        const name = line1.querySelector<HTMLElement>("bdi")!;
        const state = row.querySelector<HTMLElement>(".row-state")!;
        const line2 = row.querySelector<HTMLElement>(".row-line2");
        return {
          text: name.textContent ?? "",
          clipped: name.scrollWidth - name.clientWidth,
          nameTop: line1.getBoundingClientRect().top,
          stateTop: state.getBoundingClientRect().top,
          rowText: row.textContent ?? "",
          line1: state.innerText,
          line2: line2?.innerText ?? "",
        };
      }),
  );
const stateWord =
  /Needs approval|Has a question|Outcome unknown|Working|Idle|Done|Waiting|Unknown/;
test.describe("the desktop list gives the name line 1", () => {
  test.use({ viewport: { width: 1440, height: 900 } });
  for (const online of [true, false])
    test(`names are not clipped ${online ? "" : "offline, "}and every row keeps its state word`, async ({
      page,
    }) => {
      await page.goto("/?mock=1");
      await expect(page.getByTestId("app-ready")).toBeVisible();
      if (!online) {
        await page.evaluate(() => window.__mockHub!.online(false));
        await expect(
          page.locator(".machine-groups .stale").first(),
        ).toBeVisible();
      }
      const rows = await rowFacts(page);
      expect(rows.length).toBeGreaterThan(4);
      for (const row of rows) {
        expect(row.clipped, `${row.text} is clipped`).toBeLessThanOrEqual(1);
        expect(row.rowText).toMatch(stateWord);
        // Line 1 holds only the time and the word leads line 2. A one-line row keeps the word out of
        // sight, for assistive technology.
        if (row.line2) {
          expect(row.line1).not.toMatch(stateWord);
          expect(row.line2).toMatch(stateWord);
        }
      }
      expect(rows.map((r) => r.text)).toEqual(
        expect.arrayContaining([expect.stringContaining("permission")]),
      );
    });
});
test("on a phone line 1 still carries the state word beside the name", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const rows = await rowFacts(page);
  expect(rows.length).toBeGreaterThan(4);
  for (const row of rows) {
    expect(Math.abs(row.stateTop - row.nameTop)).toBeLessThanOrEqual(1);
    expect(row.line1).toMatch(stateWord);
  }
});

// The connection strip is solid and covers nothing: the transcript starts below it. Offline and
// slow share one element; only the offline state can be driven from the mock hub.
for (const size of [
  { name: "phone", width: 390, height: 844 },
  { name: "desktop", width: 1440, height: 700 },
] as const)
  for (const scheme of ["light", "dark"] as const)
    test.describe(`the connection strip at ${size.name}, ${scheme}`, () => {
      test.use({
        viewport: { width: size.width, height: size.height },
        colorScheme: scheme,
      });
      const open = async (page: Page) => {
        await page.goto("/a/local/claude?mock=1");
        await expect(page.getByTestId("app-ready")).toBeVisible();
        await expect(page.getByTestId("transcript")).toContainText("work done");
      };
      const strip = (page: Page) => page.getByTestId("connection-state");
      /** Scrolls like a user and lets the scroll event reach the app before anything else happens. */
      const scrollTo = (page: Page, to: number | "end" | "third") =>
        page.getByTestId("transcript").evaluate(
          (el, to) =>
            new Promise<void>((done) => {
              const room = el.scrollHeight - el.clientHeight;
              el.scrollTop =
                to === "end" ? room : to === "third" ? room / 3 : to;
              requestAnimationFrame(() => requestAnimationFrame(() => done()));
            }),
          to,
        );
      const offline = async (page: Page, value: boolean) => {
        await page.evaluate((v) => window.__mockHub!.online(!v), value);
        if (value) await expect(strip(page)).toBeVisible();
        else await expect(strip(page)).toHaveCount(0);
      };
      test("is opaque, and the transcript starts below it", async ({
        page,
      }) => {
        await open(page);
        await scrollTo(page, 0);
        await offline(page, true);
        const alpha = await strip(page).evaluate((el) => {
          const c = getComputedStyle(el).backgroundColor;
          const slash = c.match(/\/\s*([\d.]+)(%?)\)$/);
          if (slash) return parseFloat(slash[1]!) / (slash[2] ? 100 : 1);
          const rgba = c.match(/^rgba\(.*,\s*([\d.]+)\)$/);
          return rgba ? parseFloat(rgba[1]!) : 1;
        });
        expect(alpha).toBe(1);
        const bar = (await strip(page).boundingBox())!;
        const log = (await page.getByTestId("transcript").boundingBox())!;
        // The strip's border may lie on the first pixel.
        expect(log.y).toBeGreaterThanOrEqual(bar.y + bar.height - 1);
        // A point on the strip's text lands on the strip, not on the transcript behind it.
        const onStrip = await strip(page).evaluate((el) => {
          const range = document.createRange();
          const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
          let words = walker.nextNode()!;
          while (!words.textContent!.trim()) words = walker.nextNode()!;
          range.selectNodeContents(words);
          const box = range.getBoundingClientRect();
          const target = document.elementFromPoint(
            box.x + box.width / 2,
            box.y + box.height / 2,
          );
          return !!target && el.contains(target);
        });
        expect(onStrip).toBe(true);
      });
      test("the text stays where it was when it comes and goes", async ({
        page,
      }) => {
        await open(page);
        const log = page.getByTestId("transcript");
        const fromEnd = () =>
          log.evaluate(
            (el) => el.scrollHeight - el.clientHeight - el.scrollTop,
          );
        for (const where of ["third", "end"] as const) {
          await scrollTo(page, where);
          // The first row that begins in the lower half of what's read.
          const line = await log.evaluateHandle((el) => {
            const { top, height } = el.getBoundingClientRect();
            const rows = [...el.querySelectorAll("[data-event-id]")];
            return rows.find((row) => {
              const at = row.getBoundingClientRect();
              return at.height > 0 && at.top > top + height / 3;
            })!;
          });
          const y = () =>
            line.evaluate((row) => row.getBoundingClientRect().top);
          const before = await y();
          for (const value of [true, false, true, false]) {
            await offline(page, value);
            // Also after the transcript's own look at what has changed size.
            await page.evaluate(
              () =>
                new Promise((done) =>
                  requestAnimationFrame(() => requestAnimationFrame(done)),
                ),
            );
            expect(Math.abs((await y()) - before), where).toBeLessThan(1);
          }
        }
        // Pinned to the end, it stays pinned.
        expect(await fromEnd()).toBeLessThanOrEqual(1);
      });
    });

// A rejected send says so at the composer, in its hint line, and puts nothing above the header.
test("a rejected send is reported in the composer's hint line, until the next edit or switch", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  const hint = page.locator("#composer-hint");
  const notSent = page.locator("#composer-hint", { hasText: "Not sent" });
  const reject = async () => {
    await field.fill("bad\u0001text");
    await page.getByTestId("composer-send").click();
    await expect(hint).toHaveText(
      "Not sent (bad_request). Your text is back in the box.",
    );
    await expect(field).toHaveValue("bad\u0001text");
  };
  await reject();
  await expect(hint).toHaveAttribute("role", "alert");
  // Nothing sits above the header or pushes the page.
  await expect(page.locator(".app-error")).toHaveCount(0);
  expect(
    await page.evaluate(
      () => document.querySelector("header")!.getBoundingClientRect().top,
    ),
  ).toBe(0);
  // The next edit clears it.
  await field.press("End");
  await page.keyboard.type("x");
  await expect(notSent).toHaveCount(0);
  // A switch clears it: away to the next agent and back.
  await field.fill("");
  await reject();
  await page.keyboard.press("Alt+ArrowDown");
  await expect(page.getByTestId("conversation")).not.toHaveAttribute(
    "data-agent",
    "local/claude",
  );
  await expect(notSent).toHaveCount(0);
  await page.keyboard.press("Alt+ArrowUp");
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "local/claude",
  );
  await expect(notSent).toHaveCount(0);
  await expect(field).toHaveValue("bad\u0001text");
});

// The recovery sentence wraps rather than being cut, at the width a 44 px touch Send leaves.
for (const viewport of [
  { width: 390, height: 844 },
  { width: 375, height: 667 },
])
  test(`a rejected send's note is whole on a touch phone, ${viewport.width}x${viewport.height}`, async ({
    newPage,
  }) => {
    const page = await newPage({ viewport, hasTouch: true });
    await page.goto("/a/local/claude?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(() => document.fonts.ready);
    await page.getByTestId("composer-input").fill("bad\u0001text");
    await page.getByTestId("composer-send").tap();
    const hint = page.locator("#composer-hint");
    await expect(hint).toHaveText(
      "Not sent (bad_request). Your text is back in the box.",
    );
    const send = (await page.getByTestId("composer-send").boundingBox())!;
    expect(send.width).toBeGreaterThanOrEqual(44);
    const fit = await hint.evaluate((el) => {
      const box = el.getBoundingClientRect();
      const line = parseFloat(getComputedStyle(el).lineHeight);
      return {
        across: el.scrollWidth - el.clientWidth,
        down: el.scrollHeight - el.clientHeight,
        lines: Math.round(box.height / line),
        right: box.right,
      };
    });
    // Nothing is cut: not sideways, not below, and at most two lines.
    expect(fit.across).toBeLessThanOrEqual(1);
    expect(fit.down).toBeLessThanOrEqual(1);
    expect(fit.lines).toBeLessThanOrEqual(2);
    expect(fit.right).toBeLessThanOrEqual(send.x);
    await expect(page.locator(".app-error")).toHaveCount(0);
  });

// A rejection can only be said at the composer when the composer is on screen with that draft.
for (const away of ["ended", "read-only"] as const)
  test(`a rejection with the composer gone (${away}) keeps the banner`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto("/a/local/claude?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
    await page.getByTestId("composer-input").fill("bad\u0001text");
    await page.getByTestId("composer-send").click();
    await expect(page.getByTestId("pending-message")).toHaveCount(1);
    if (away === "ended")
      await page.evaluate(() =>
        window.__mockHub!.setConversation(
          "local",
          "claude",
          "claude/fixture",
          "exited",
        ),
      );
    else
      await page.evaluate(() => {
        history.pushState({}, "", "/c/local/claude/fixture?mock=1");
        dispatchEvent(new PopStateEvent("popstate"));
      });
    await expect(page.getByTestId("composer-input")).toHaveCount(0);
    await expect
      .poll(() =>
        page.evaluate(() => window.__mockHub!.rejectHeldSend("bad\u0001text")),
      )
      .toBe(true);
    // Said on the page, since there is no composer to say it at; the text is in its draft.
    await expect(page.locator(".app-error")).toContainText(
      "Not sent (bad_request)",
    );
    await expect(page.getByRole("alert")).toHaveCount(1);
    await expect.poll(() => draftOf(page)).toBe("bad\u0001text");
  });

const draftOf = (page: Page) =>
  page.evaluate(
    () =>
      (
        JSON.parse(
          localStorage.getItem("hub-lit-draft-recovery") ?? "{}",
        ) as Record<string, string>
      )["local/claude/fixture"] ?? "",
  );

// The other order: the hub refuses the send, and in the same moment the conversation ends. The
// rejection is said whichever comes first, and a later return to live brings no stale note.
for (const gone of ["exited", "missing"] as const)
  test(`a rejection just before the composer goes (${gone}) is not silent`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto("/a/local/claude?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
    const field = page.getByTestId("composer-input");
    await field.fill("bad\u0001text");
    await page.getByTestId("composer-send").click();
    await expect(page.getByTestId("pending-message")).toHaveCount(1);
    await page.evaluate((gone) => {
      const hub = window.__mockHub!;
      hub.holdSendRequests(false);
      hub.setConversation("local", "claude", "claude/fixture", gone);
    }, gone);
    await expect(page.getByTestId("composer-input")).toHaveCount(0);
    await expect(page.locator(".app-error")).toContainText(
      "Not sent (bad_request)",
    );
    await expect(page.getByRole("alert")).toHaveCount(1);
    await expect.poll(() => draftOf(page)).toBe("bad\u0001text");
    // Back to live: the draft is there and the old note is not.
    await page.evaluate(() =>
      window.__mockHub!.setConversation("local", "claude", "claude/fixture"),
    );
    await expect(field).toHaveValue("bad\u0001text");
    await expect(
      page.locator("#composer-hint", { hasText: "Not sent" }),
    ).toHaveCount(0);
  });

// The note belongs to one draft: a same-pane change of conversation ends it for good.
test("a rejection note does not come back after the pane's conversation changes and returns", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  await field.fill("bad\u0001text");
  await page.getByTestId("composer-send").click();
  const notSent = page.locator("#composer-hint", { hasText: "Not sent" });
  await expect(notSent).toHaveCount(1);
  await page.evaluate(() =>
    window.__mockHub!.setConversation("local", "claude", "codex/fixture"),
  );
  await expect(notSent).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.setConversation("local", "claude", "claude/fixture"),
  );
  await expect(field).toHaveValue("bad\u0001text");
  await expect(notSent).toHaveCount(0);
});

// Sending again takes the note down at once, before the hub's reply.
test("sending again clears the note before the hub answers", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  await field.fill("bad\u0001text");
  await page.getByTestId("composer-send").click();
  const notSent = page.locator("#composer-hint", { hasText: "Not sent" });
  await expect(notSent).toHaveCount(1);
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toHaveCount(1);
  await expect(notSent).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect(notSent).toHaveCount(1);
});

// A question card that scrolls fades the edge that has more behind it (T3 Code's scrollFade).
test("a question card that scrolls marks and fades its edges", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 844, height: 390 },
    hasTouch: true,
  });
  await page.goto("/a/devbox/question?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  const scrolls = await card.evaluate(
    (el) => el.scrollHeight > el.clientHeight,
  );
  expect(scrolls).toBe(true);
  await expect(card).toHaveAttribute("data-fade-bottom", "true");
  await expect(card).toHaveAttribute("data-fade-top", "false");
  const fades = (selector: string, pseudo: string) =>
    card
      .locator(selector)
      .evaluate(
        (el, pseudo) => getComputedStyle(el, pseudo).backgroundImage,
        pseudo,
      );
  expect(await fades(".ask-actions", "::before")).toContain("linear-gradient");
  expect(await fades(".ask-head", "::after")).toBe("none");
  await card.evaluate((el) => {
    el.scrollTop = el.scrollHeight;
  });
  await expect(card).toHaveAttribute("data-fade-bottom", "false");
  await expect(card).toHaveAttribute("data-fade-top", "true");
  expect(await fades(".ask-head", "::after")).toContain("linear-gradient");
  expect(await fades(".ask-actions", "::before")).toBe("none");
});
test("a question card that fits shows no fade", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/a/devbox/question?mock=1");
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  await expect(card).toHaveAttribute("data-fade-top", "false");
  await expect(card).toHaveAttribute("data-fade-bottom", "false");
});

// A card too short to pin its head masks its top edge; the fade over the pinned actions stays.
test("a short question card masks its edges as it scrolls: start, middle, end", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 667, height: 375 },
    hasTouch: true,
  });
  await page.goto("/a/devbox/question?mock=1&view=screen");
  const card = page.getByTestId("ask-card");
  await expect(card).toBeVisible();
  await expect(card).toHaveAttribute("data-tight", "true");
  // The top edge's mask, and the fade over the actions.
  const edges = () =>
    card.evaluate((el) => {
      const style = getComputedStyle(el);
      const below = getComputedStyle(
        el.querySelector(".ask-actions")!,
        "::before",
      ).backgroundImage;
      return [
        (style.maskImage || style.webkitMaskImage || "none") !== "none",
        below !== "none",
      ];
    });
  const scrollTo = (at: "start" | "middle" | "end") =>
    card.evaluate((el, at) => {
      const room = el.scrollHeight - el.clientHeight;
      el.scrollTop = at === "start" ? 0 : at === "end" ? room : room / 2;
    }, at);
  for (const [at, top, bottom] of [
    ["start", false, true],
    ["middle", true, true],
    ["end", true, false],
  ] as const) {
    await scrollTo(at);
    await expect(card).toHaveAttribute("data-fade-top", String(top));
    await expect(card).toHaveAttribute("data-fade-bottom", String(bottom));
    expect(await edges(), at).toEqual([top, bottom]);
  }
});

// The compact one-line row keeps its state word for assistive technology, online and offline.
for (const online of [true, false])
  test(`a one-line row's accessible name carries its state, ${online ? "online" : "offline"}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto("/?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    if (!online) {
      await page.evaluate(() => window.__mockHub!.online(false));
      await expect(
        page.locator(".machine-groups .stale").first(),
      ).toBeVisible();
    }
    const row = page.locator(
      '.machine-groups [data-agent="devbox/permission"]',
    );
    await expect(row.locator(".row-line2")).toHaveCount(0);
    // Offline too: the strip says since when nothing is new.
    await expect(row).toHaveAccessibleName(
      /^permission Needs approval · \d+m$/,
    );
  });
