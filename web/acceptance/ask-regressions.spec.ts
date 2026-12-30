import { test, expect, type Page } from "../shared/browser-test.ts";
const agent = "/a/box:b-scenario/a-scenario";
const open = async (page: Page, path = agent, scenario = "question") => {
  await page.goto(path + "?mock=1&scenario=box-agent-" + scenario);
  await expect(page.getByTestId("app-ready")).toBeAttached();
};
const ask = (page: Page, id = "next") =>
  page.evaluate(
    (id) =>
      window.__mockHub!.boxScene("a-scenario", {
        status: "blocked",
        questions: [
          {
            id,
            kind: "ask",
            since: 0,
            parts: [
              {
                question: "Which?",
                options: [{ label: "One" }, { label: "Two" }],
              },
            ],
          },
        ],
      }),
    id,
  );
const card = (page: Page) => page.getByTestId("ask-card");
const toggle = (page: Page) => page.getByTestId("ask-toggle");

const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends);
for (const side of ["Send", "the left edge"])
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

test("desktop double click on bar cannot send its retained choice", async ({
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
    const field = page.getByTestId("ask-text");
    await field.fill("Kiwi");
    if (gap) {
      await page.evaluate(() =>
        window.__mockHub!.boxScene("a-scenario", { questions: [] }),
      );
      await expect(card(page)).toHaveCount(0);
    }
    await ask(page);
    if (gap) {
      await expect(page.getByTestId("composer-input")).toHaveValue(
        "Which generator? Kiwi",
      );
      await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
      await toggle(page).click();
    }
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
  await open(page, agent);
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
  await expect(page.getByTestId("ask-option").first()).toBeChecked();
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  expect((await sends(page))[0]!.request.payload).toEqual({
    answers: [{ q: 0, picks: [0] }],
  });
});

test("arrows act and wrap only from a focused option radio", async ({
  page,
}) => {
  await open(page, agent);
  for (const key of ["ArrowUp", "ArrowDown"]) await toggle(page).press(key);
  await expect(page.locator("[data-testid=ask-option]:checked")).toHaveCount(0);
  const options = page.getByTestId("ask-option");
  await options.first().focus();
  await page.keyboard.press("ArrowUp");
  await expect(options.last()).toBeFocused();
  await expect(options.last()).toBeChecked();
  await page.keyboard.press("ArrowDown");
  await expect(options.first()).toBeFocused();
  for (const control of [
    page.getByTestId("ask-send"),
    page.getByTestId("ask-text"),
  ]) {
    await control.focus();
    await page.keyboard.press("ArrowDown");
    await expect(options.first()).toBeChecked();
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
      (i) => window.__mockHub!.boxScene("a-scenario", { name: "Name" + i }),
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
    await open(page, agent, "working");
    const name = (await page.locator(".conv-title .name").boundingBox())!;
    expect(name.y).toBeGreaterThanOrEqual(4);
    expect(
      (await page.locator(".conv-title .meta").boundingBox())!.height,
    ).toBe(16);
    if (width >= 900)
      await expect(page.getByTestId("back-agents")).toBeHidden();
  });

test("pasting line breaks selects the typed row and sends a single-line answer", async ({
  page,
  context,
}) => {
  await open(page, agent);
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
    answers: [{ q: 0, picks: [], text: "first second third" }],
  });
});
