import { test, expect, type Page } from "../shared/browser-test.ts";
import agents from "../shared/fixtures/agents.json" with { type: "json" };
import claude from "../shared/fixtures/claude.json" with { type: "json" };
import screens from "../shared/fixtures/screens.json" with { type: "json" };
import type { TranscriptEvent, Ask, Frame } from "../shared/protocol.ts";
const open = async (page: Page, path = "/a/devbox/permission") => {
  await page.goto(`${path}?mock=1`);
  await expect(page.getByTestId("app-ready")).toBeAttached();
};
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends);
const card = (page: Page) => page.getByTestId("ask-card");
const toggle = (page: Page) => page.getByTestId("ask-toggle");
const notice = (page: Page) => page.getByTestId("input-refusal");
async function screen(page: Page, desktop = false) {
  await page
    .getByTestId(desktop ? "view-screen-desktop" : "view-screen")
    .click();
  await page.getByTestId("screen-keys").click();
}
async function storedInputs(page: Page) {
  return page.evaluate(async () => {
    const request = indexedDB.open("hub-lit-v1", 1);
    const db = await new Promise<IDBDatabase>((resolve) => {
      request.onsuccess = () => resolve(request.result);
    });
    try {
      const rows = await new Promise<{ request: { kind: string } }[]>(
        (resolve) => {
          const read = db
            .transaction("data")
            .objectStore("data")
            .get("pending");
          read.onsuccess = () => resolve(read.result ?? []);
        },
      );
      return rows.filter((p) => ["keys", "interrupt"].includes(p.request.kind));
    } finally {
      db.close();
    }
  });
}

for (const side of ["Send", "Esc"])
  test(`touch double tap on collapsed bar cannot hit ${side}`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: 390, height: 844 },
      hasTouch: true,
      isMobile: true,
    });
    await open(page);
    if (side === "Send") await page.getByTestId("ask-option").nth(1).tap();
    await toggle(page).tap();
    const box = (await toggle(page).boundingBox())!;
    const x = side === "Send" ? box.x + box.width - 30 : box.x + 70,
      y = box.y + box.height / 2;
    await page.touchscreen.tap(x, y);
    await page.waitForTimeout(120);
    await page.touchscreen.tap(x, y);
    await page.waitForTimeout(650);
    expect(await sends(page)).toHaveLength(0);
    await expect(card(page)).toHaveAttribute("data-collapsed", "false");
    await expect(card(page)).toHaveAttribute("data-state", "ready");
    await expect(card(page).getByRole("alert")).toHaveCount(0);
  });

test("desktop double click on bar cannot send its retained widening choice", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await open(page);
  await page.getByTestId("ask-option").nth(1).click();
  await toggle(page).click();
  const box = (await toggle(page).boundingBox())!;
  await page.mouse.dblclick(box.x + box.width - 30, box.y + box.height / 2, {
    delay: 80,
  });
  await page.waitForTimeout(650);
  expect(await sends(page)).toHaveLength(0);
  await expect(card(page)).toHaveAttribute("data-state", "ready");
});

for (const gap of [false, true])
  test(`different dialog ids never reuse typed text, gap=${gap}`, async ({
    page,
  }) => {
    await open(page);
    const question = agents.agents.find((a) => a.term === "question")!
      .ask! as Ask;
    await page.evaluate(
      (q) => window.__mockHub!.patchAsk({ ...q, id: "question-A", hash: "A" }),
      question,
    );
    const field = page.getByTestId("ask-text");
    await field.fill("Kiwi");
    if (gap) {
      await page.evaluate(() => window.__mockHub!.patchAsk(null));
      await expect(card(page)).toHaveCount(0);
    }
    await page.evaluate(
      (q) => window.__mockHub!.patchAsk({ ...q, id: "question-B", hash: "B" }),
      question,
    );
    await expect(field).toHaveValue("");
    await expect(page.getByTestId("ask-send")).toBeDisabled();
    await page.waitForTimeout(650);
    await field.click();
    await field.press("Enter");
    expect(await sends(page)).toHaveLength(0);
  });

test("Tab through the typed field to Send keeps the ordinary selected option", async ({
  page,
}) => {
  await open(page, "/a/devbox/question");
  await page.getByTestId("ask-text").fill("Kiwi");
  await page.getByTestId("ask-option").first().click();
  for (let i = 0; i < 12; i++) {
    if (
      await page
        .getByTestId("ask-send")
        .evaluate((e) => e === document.activeElement)
    )
      break;
    await page.keyboard.press("Tab");
  }
  await expect(page.getByTestId("ask-send")).toBeFocused();
  await expect(page.getByTestId("ask-option").first()).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({ option: "1" });
});

test("arrows act and wrap only from a focused option radio", async ({
  page,
}) => {
  await open(page, "/a/devbox/question");
  for (const key of ["ArrowUp", "ArrowDown"]) await toggle(page).press(key);
  await expect(
    page.locator("[data-testid=ask-option][aria-checked=true]"),
  ).toHaveCount(0);
  const options = page.getByTestId("ask-option");
  await options.first().focus();
  await page.keyboard.press("ArrowUp");
  await expect(options.last()).toBeFocused();
  await expect(options.last()).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("ArrowDown");
  await expect(options.first()).toBeFocused();
  for (const control of [
    page.getByTestId("ask-send"),
    page.getByRole("button", { name: "Show screen" }),
    page.getByRole("button", { name: "Send Escape: cancel the prompt" }),
    page.getByTestId("ask-text"),
  ]) {
    await control.focus();
    await page.keyboard.press("ArrowDown");
    await expect(options.first()).toHaveAttribute("aria-checked", "true");
  }
  expect(await sends(page)).toHaveLength(0);
});

test("touch expansion survives re-renders while the composer keeps focus", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
  });
  await open(page);
  await page.getByTestId("composer-input").focus();
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await toggle(page).dispatchEvent("click");
  for (let i = 0; i < 3; i++) {
    await page.evaluate(
      (i) => window.__mockHub!.patchAsk({ asOf: 1794016800000 + i }),
      i,
    );
    await expect(card(page)).toHaveAttribute("data-collapsed", "false");
  }
  await page.waitForTimeout(1100);
  await expect(page.getByTestId("composer-input")).toBeFocused();
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
});

for (const width of [390, 1440])
  test(`working header name and meta fit at ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await open(page, "/a/local/live");
    const name = (await page.locator(".conv-title .name").boundingBox())!;
    expect(name.y).toBeGreaterThanOrEqual(4);
    expect(
      (await page.locator(".conv-title .meta").boundingBox())!.height,
    ).toBe(16);
    if (width >= 900)
      await expect(page.getByTestId("back-agents")).toBeHidden();
  });

test("fresh dialogs do not inherit Changed or an abandoned wizard's collapse", async ({
  page,
}) => {
  await open(page);
  const original = await page.evaluate(
    () =>
      window.__mockHub!.inspect().agents.find((a) => a.term === "permission")!
        .ask!,
  );
  await page.evaluate(() => window.__mockHub!.replaceAsk());
  await expect(card(page)).toHaveAttribute("data-state", "changed");
  await page.evaluate(() => window.__mockHub!.patchAsk({ multi: [1, 2] }));
  await toggle(page).click();
  await page.evaluate(() => window.__mockHub!.patchAsk(null));
  await expect(card(page)).toHaveCount(0);
  await page.evaluate(
    (q) =>
      window.__mockHub!.patchAsk({
        ...q,
        id: "unrelated-dialog",
        hash: "fresh",
      }),
    original,
  );
  await expect(card(page)).toHaveAttribute("data-state", "ready");
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
  await expect(card(page).getByRole("alert")).toHaveCount(0);
});

test("same-conversation navigation clears the persistent Changed notice", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await open(page);
  await page.evaluate(() => window.__mockHub!.replaceAsk());
  await expect(card(page)).toHaveAttribute("data-state", "changed");
  await page
    .locator(
      '.desktop-agents [data-testid=needs-you] [data-agent="devbox/permission"]',
    )
    .click();
  await expect(card(page)).toHaveAttribute("data-state", "ready");
  await expect(card(page).getByRole("alert")).toHaveCount(0);
});

test("navigation discards old per-dialog collapse memory even when that id returns", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await open(page);
  const original = await page.evaluate(
    () =>
      window.__mockHub!.inspect().agents.find((a) => a.term === "permission")!
        .ask!,
  );
  await toggle(page).click();
  await page
    .locator(
      '.desktop-agents [data-testid=needs-you] [data-agent="devbox/permission"]',
    )
    .click();
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
  await page.evaluate(() => window.__mockHub!.replaceAsk());
  await page.evaluate((q) => window.__mockHub!.patchAsk(q), original);
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
});

test("Stop is inert again when a new working period appears without navigation", async ({
  page,
}) => {
  await page.clock.install();
  await open(page, "/a/local/live");
  await page.clock.fastForward(700);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "live", "done"),
  );
  await expect(page.getByTestId("stop")).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "live", "working"),
  );
  await expect(page.getByTestId("stop")).toBeVisible();
  await page.getByTestId("stop").dispatchEvent("click");
  expect(await sends(page)).toHaveLength(0);
  await page.clock.fastForward(601);
  await page.getByTestId("stop").click();
  await expect.poll(async () => (await sends(page)).length).toBe(1);
});

test("composer behind a dialog queues text even with Keys open", async ({
  page,
}) => {
  await open(page);
  await screen(page);
  await page.getByTestId("composer-input").fill("Queue these words");
  await page.getByTestId("composer-send").click();
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  const row = (await sends(page))[0]!;
  expect(row.request.kind).toBe("text");
  expect(row.request.aim).toHaveProperty("dialog", "dlg_permission");
  expect(row.state.state).toBe("queued");
});

test("pasting line breaks selects the typed row and sends a single-line answer", async ({
  page,
  context,
}) => {
  await open(page, "/a/devbox/question");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate(() =>
    navigator.clipboard.writeText("first\nsecond\r\nthird"),
  );
  await page.getByTestId("ask-text").focus();
  await page.keyboard.press("Control+V");
  await expect(page.getByTestId("ask-text")).toHaveValue("first second third");
  await page.getByTestId("ask-text").press("Enter");
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({
    option: "3",
    text: "first second third",
  });
});

test("Esc shares Stop's pending guard, including rapid taps after an ack", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  const esc = page.getByRole("button", {
    name: "Send Escape: cancel the prompt",
  });
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await esc.click();
  await esc.dispatchEvent("click");
  await expect(esc).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  await page.clock.fastForward(120);
  await esc.dispatchEvent("click");
  expect(await sends(page)).toHaveLength(1);
  await page.clock.fastForward(5001);
  await expect(esc).toBeEnabled();
});

test("Stop refusals replace, clear on next input/status, dismiss and never persist", async ({
  page,
}) => {
  await open(page, "/a/local/live");
  await page.waitForTimeout(650);
  await page.evaluate(() => window.__mockHub!.inputFailure("input_busy"));
  const stop = page.getByTestId("stop");
  await stop.click();
  await expect(notice(page)).toHaveCount(1);
  await expect(notice(page)).toContainText("Stop wasn't sent.");
  await expect(notice(page)).not.toContainText(/text is kept/i);
  expect((await notice(page).boundingBox())!.y).toBeGreaterThanOrEqual(
    (await page.locator(".working-row").boundingBox())!.y + 44,
  );
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await stop.click();
  await expect(notice(page)).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect(notice(page)).toHaveCount(1);
  await notice(page).getByRole("button", { name: "Dismiss" }).click();
  await expect(notice(page)).toHaveCount(0);
  // Stop moves into Dismiss's place; a click there this soon is a double click on Dismiss.
  await page.waitForTimeout(500);
  await stop.click();
  await expect(notice(page)).toHaveCount(1);
  await expect.poll(() => storedInputs(page)).toEqual([]);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "live", "idle"),
  );
  await expect(notice(page)).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "live", "working"),
  );
  await page.waitForTimeout(650);
  await stop.click();
  await expect(notice(page)).toHaveCount(1);
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await expect(notice(page)).toHaveCount(0);
  expect(await storedInputs(page)).toEqual([]);
});

test("key-pad refusals appear above the pad, never in the transcript, and are per agent", async ({
  page,
}) => {
  await open(page, "/a/local/live");
  await page.waitForTimeout(650);
  await page.evaluate(() => window.__mockHub!.inputFailure("input_busy"));
  await page.getByTestId("stop").click();
  await expect(notice(page)).toContainText("Stop wasn't sent.");
  await screen(page);
  await page
    .locator("#keypad")
    .getByRole("button", { name: "Tab", exact: true })
    .click();
  await expect(notice(page)).toHaveCount(1);
  await expect(notice(page)).toContainText("Tab wasn't sent.");
  await expect(notice(page)).not.toContainText(/text is kept/i);
  expect((await notice(page).boundingBox())!.y).toBeLessThan(
    (await page.locator("#keypad").boundingBox())!.y,
  );
  await expect(
    page.locator("hub-transcript [data-testid=input-refusal]"),
  ).toHaveCount(0);
  await page.getByTestId("back-agents").click();
  await page
    .locator('[data-testid=machine-group] [data-agent="local/claude"]')
    .click();
  await expect(notice(page)).toHaveCount(0);
  await screen(page);
  await page
    .locator("#keypad")
    .getByRole("button", { name: "Esc", exact: true })
    .click();
  await expect(notice(page)).toContainText("Esc wasn't sent.");
  await page.getByTestId("back-agents").click();
  await page
    .locator('[data-testid=machine-group] [data-agent="local/live"]')
    .click();
  await screen(page);
  await expect(notice(page)).toContainText("Tab wasn't sent.");
  await expect.poll(() => storedInputs(page)).toEqual([]);
});

test("tool-group tally uses ordered nonzero kinds, plural forms, chevron and failure count", async ({
  page,
}) => {
  const tools = [
    "exec",
    "exec",
    "edit",
    "read",
    "search",
    "search",
    "fetch",
    "delete",
    "move",
    "task",
    "plan",
    "other",
  ] as const;
  const events: TranscriptEvent[] = tools.map((tool, i) => ({
    kind: "call",
    id: `${i}:0`,
    callId: `call-${i}`,
    tool,
    name: tool,
    title: tool,
  }));
  events.push(
    { kind: "thinking", id: "20:0", text: "one" },
    { kind: "thinking", id: "21:0", text: "two" },
  );
  events.push(
    {
      kind: "result",
      id: "22:0",
      callId: "call-0",
      status: "error",
      exit: 1,
      lines: 1,
      text: "failed",
    },
    {
      kind: "result",
      id: "23:0",
      callId: "call-1",
      status: "error",
      exit: 1,
      lines: 1,
      text: "failed",
    },
  );
  await page.route("**/fixtures/claude.json", (r) =>
    r.fulfill({ json: { ...claude, events } }),
  );
  await open(page, "/a/local/claude");
  const summary = page.locator("summary.step--summary");
  await expect(summary.locator(".tool")).toHaveText("14 steps");
  await expect(summary.locator(".target")).toHaveText(
    "2 commands, 1 edit, 1 read, 2 searches, 1 fetch, 1 delete, 1 move, 1 subagent, 2 others, 2 thoughts",
  );
  // Once, whole at any width, and quiet: a failed step is red on its own row.
  await expect(summary.locator(".chip")).toHaveText("2 failed");
  await expect(summary.locator(".chip--danger")).toHaveCount(0);
  await summary.click();
  expect(
    await summary.evaluate((e) => getComputedStyle(e).borderBottomWidth),
  ).toBe("1px");
  expect(
    await summary
      .locator(".chev")
      .evaluate((e) => getComputedStyle(e).transform),
  ).not.toBe("none");
  // Each row has a picture of its kind in the colour of its words, and its arrow at the end.
  const rows = page.locator(".folded-steps .step");
  await expect(rows).toHaveCount(15);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(rows.last().locator(".chev")).toBeVisible();
  const looks = await rows.evaluateAll((all) =>
    all.map((row) => {
      const picture = row.querySelector(".step-icon svg")!;
      const arrow = row.querySelector(".chev")!.getBoundingClientRect();
      return {
        size: picture.getBoundingClientRect().width,
        colour: getComputedStyle(picture).color === getComputedStyle(row).color,
        // Turned or not, it's as far from the end.
        end: Math.round(
          row.getBoundingClientRect().right - (arrow.left + arrow.right) / 2,
        ),
        last: row.lastElementChild!.classList.contains("chev"),
      };
    }),
  );
  for (const look of looks)
    expect(look).toEqual({ size: 16, colour: true, end: 15, last: true });
  const count = summary.locator(".chip");
  await expect(count).toBeInViewport({ ratio: 1 });
  expect(await count.evaluate((e) => e.scrollWidth - e.clientWidth)).toBe(0);
});

/** Turns on "Show unsupported records" in the conversation's ⋯ sheet. */
async function showRecords(page: Page) {
  await page.getByRole("button", { name: "More", exact: true }).click();
  const control = page.getByRole("switch", {
    name: "Show unsupported records",
  });
  // A sheet takes no press at first.
  await expect(async () => {
    await control.click();
    await expect(control).toBeChecked({ timeout: 100 });
  }).toPass();
  await page.getByRole("button", { name: "Close dialog" }).click();
}

test("system and orphan-result disclosures use step rows", async ({ page }) => {
  await page.route("**/fixtures/claude.json", (r) =>
    r.fulfill({
      json: {
        ...claude,
        events: [
          {
            id: "0:0",
            kind: "notice",
            code: "background",
            text: "background output",
          },
          {
            id: "1:0",
            kind: "result",
            callId: "missing",
            status: "ok",
            lines: 1,
            text: "orphan output",
          },
        ],
      },
    }),
  );
  await open(page, "/a/local/claude");
  await expect(
    page.locator("summary.step").filter({ hasText: "Background task" }),
  ).toBeVisible();
  // A result whose call isn't loaded is left out until ⋯ asks for it.
  const orphan = page.locator("summary.step").filter({ hasText: "Result" });
  await expect(orphan).toHaveCount(0);
  await showRecords(page);
  await orphan.click();
  await expect(page.getByText("orphan output")).toBeVisible();
});

test("an oversized record is a plain system note", async ({ page }) => {
  const events: TranscriptEvent[] = [
    { id: "0:0", kind: "notice", code: "row-too-large", text: "" },
  ];
  await page.route("**/fixtures/claude.json", (r) =>
    r.fulfill({ json: { ...claude, events } }),
  );
  await open(page, "/a/local/claude");
  await expect(page.locator("p.system-note")).toHaveText(
    "Record too large to show",
  );
  await expect(page.locator("p.system-note")).toBeVisible();
  await expect(page.locator("summary.step, .step.tool-toggle")).toHaveCount(0);
});

for (const touch of [true, false])
  test(`Screen zoom steps strictly and Fit picks the largest fitting size, ${touch ? "touch" : "mouse"}`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: touch
        ? { width: 390, height: 844 }
        : { width: 1440, height: 900 },
      hasTouch: touch,
    });
    const frames = structuredClone(screens) as unknown as Frame[];
    // Wide enough that some sizes fit and some don't, at both widths.
    for (const f of frames) f.lines = [[["X".repeat(touch ? 34 : 110), 0]]];
    await page.route("**/fixtures/screens.json", (r) =>
      r.fulfill({ json: frames }),
    );
    await open(page);
    await page
      .getByTestId(touch ? "view-screen" : "view-screen-desktop")
      .click();
    const term = page.getByTestId("screen");
    await expect(term).toBeVisible();
    const smaller = page.getByRole("button", { name: "Smaller terminal text" });
    const larger = page.getByRole("button", { name: "Larger terminal text" });
    const state = () =>
      term.evaluate((el) => {
        const p = el.parentElement!,
          s = getComputedStyle(p);
        return {
          size: parseFloat(getComputedStyle(el).fontSize),
          fits:
            el.getBoundingClientRect().width <=
            p.clientWidth -
              parseFloat(s.paddingLeft) -
              parseFloat(s.paddingRight) +
              0.5,
        };
      });
    for (let i = 0; i < 6; i++) await smaller.click();
    const up = [await state()];
    for (let i = 0; i < 5; i++) {
      await larger.click();
      up.push(await state());
    }
    const sizes = up.map((s) => s.size);
    expect(sizes).toEqual([11, 12, 13, 14, 16, 18]);
    const down = [sizes.at(-1)!];
    for (let i = 0; i < 5; i++) {
      await smaller.click();
      down.push((await state()).size);
    }
    expect(down).toEqual([...sizes].reverse());
    const fitting = up.filter((s) => s.fits).map((s) => s.size);
    expect(fitting.length).toBeGreaterThan(0);
    expect(fitting.length).toBeLessThan(6);
    await page.getByRole("button", { name: "Fit", exact: true }).click();
    expect((await state()).size).toBe(Math.max(...fitting));
  });

for (const width of [390, 900])
  test(`Screen fits token zoom and preserves inverse video at ${width}`, async ({
    page,
  }) => {
    const frames = structuredClone(screens) as unknown as Frame[];
    for (const f of frames) {
      f.lines = [[["X".repeat(60), 0]], [["inverse", 1]], [["custom", 2]]];
      f.styles = [{}, { r: 1, d: 1, fg: 2, bg: 3 }, { fg: 196 }];
    }
    await page.route("**/fixtures/screens.json", (r) =>
      r.fulfill({ json: frames }),
    );
    await page.setViewportSize({ width, height: 900 });
    await open(page);
    await page
      .getByTestId(width >= 900 ? "view-screen-desktop" : "view-screen")
      .click();
    const term = page.getByTestId("screen");
    await expect(term).toBeVisible();
    // Phones open at --text-sm, 12px on T3 Code's scale.
    if (width === 390) await expect(term).toHaveCSS("font-size", "12px");
    await page.getByRole("button", { name: "Fit", exact: true }).click();
    const fits = () =>
      term.evaluate((el) => {
        const p = el.parentElement!,
          s = getComputedStyle(p);
        return (
          el.getBoundingClientRect().width <=
          p.clientWidth -
            parseFloat(s.paddingLeft) -
            parseFloat(s.paddingRight) +
            0.5
        );
      });
    if ((await term.evaluate((e) => getComputedStyle(e).fontSize)) !== "11px") {
      expect(await fits()).toBe(true);
      await page.getByRole("button", { name: "Larger terminal text" }).click();
      expect(await fits()).toBe(false);
    }
    const inverse = page
      .getByTestId("screen-run")
      .filter({ hasText: "inverse" });
    // Inverse video is the selected background with accent text, whatever the tokens' values.
    const token = (property: string, value: string) =>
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
    await expect(inverse).toHaveCSS(
      "background-color",
      await token("background-color", "var(--bg-selected)"),
    );
    await expect(inverse).toHaveCSS(
      "color",
      await token("color", "var(--accent-text)"),
    );
    // And it stands apart: a real fill, and a colour other than ordinary text.
    const look = await inverse.evaluate((el) => {
      const style = getComputedStyle(el);
      return { backgroundColor: style.backgroundColor, color: style.color };
    });
    expect(look.backgroundColor).not.toBe("rgba(0, 0, 0, 0)");
    expect(look.backgroundColor).not.toBe(
      await token("background-color", "var(--bg-content)"),
    );
    expect(look.color).not.toBe(await token("color", "var(--text)"));
    await expect(inverse).toHaveCSS("font-weight", "600");
    await expect(
      page.getByTestId("screen-run").filter({ hasText: "custom" }),
    ).toHaveCSS("color", await token("color", "var(--text)"));
  });
