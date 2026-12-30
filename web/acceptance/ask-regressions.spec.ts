import { test, expect, type Page } from "../shared/browser-test.ts";
import agents from "../shared/fixtures/agents.json" with { type: "json" };
import type { Ask } from "../shared/protocol.ts";
const open = async (page: Page, path = "/a/devbox/permission") => {
  await page.goto(`${path}?mock=1`);
  await expect(page.getByTestId("app-ready")).toBeAttached();
};
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends);
const card = (page: Page) => page.getByTestId("ask-card");
const toggle = (page: Page) => page.getByTestId("ask-toggle");
const notice = (page: Page) => page.getByTestId("input-refusal");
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
