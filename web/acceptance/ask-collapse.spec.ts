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
const bar = (page: Page) => page.getByTestId("ask-bar-status");
const sends = (page: Page) =>
  page.evaluate(() => window.__mockHub!.inspect().sends);
test("new dialog expands; successors and returning dialog ids keep collapse, navigation resets", async ({
  page,
}) => {
  await open(page);
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
  const id = (await card(page).getAttribute("data-dialog"))!;
  await toggle(page).click();
  await ask(page);
  await expect(card(page)).not.toHaveAttribute("data-dialog", id);
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await toggle(page).click();
  await ask(page, id);
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await page.getByTestId("back-agents").click();
  await page
    .locator('[data-testid=box-group] [data-agent="box:b-scenario/a-scenario"]')
    .click();
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
});

for (const draft of [true, false])
  test(`new arrival respects ${draft ? "draft" : "touch composer focus"}`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: 390, height: 844 },
      hasTouch: true,
    });
    await open(page, agent, "working");
    const field = page.getByTestId("composer-input");
    if (draft) await field.fill("Keep my draft");
    else await field.focus();
    await ask(page);
    await expect(card(page)).toHaveAttribute("data-collapsed", "true");
    if (draft) await expect(field).toHaveValue("Keep my draft");
  });

test("desktop focus stays expanded; a draft collapses a new arrival", async ({
  page,
}) => {
  await open(page, agent, "working");
  await page.getByTestId("composer-input").fill("draft");
  await ask(page);
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await toggle(page).click();
  await page.getByTestId("composer-input").focus();
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
});

test("touch composer focus collapses without reopening on blur", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
  });
  await open(page);
  await page.getByTestId("composer-input").focus();
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await page.getByTestId("composer-input").blur();
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
});

test("Esc collapses and choices survive collapse", async ({ page }) => {
  await open(page);
  await page.getByTestId("ask-option").first().check();
  await page.keyboard.press("Escape");
  await expect(toggle(page)).toBeFocused();
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await page.keyboard.press("2");
  await toggle(page).click();
  await expect(page.getByTestId("ask-option").first()).toBeChecked();
  expect(await sends(page)).toHaveLength(0);
});

test("typed field is always bordered, input selects, text survives collapse and refusal", async ({
  page,
}) => {
  await open(page, agent);
  const field = page.getByTestId("ask-text");
  await expect(field).toBeVisible();
  expect(
    await field.evaluate((el) => getComputedStyle(el).borderTopWidth),
  ).toBe("1px");
  await field.focus();
  await field.fill("Keep this answer");
  await expect(page.getByTestId("ask-option").last()).toBeChecked();
  await field.press("Escape");
  await expect(page.getByTestId("ask-option").last()).toBeFocused();
  await page.keyboard.press("Escape");
  await toggle(page).click();
  await expect(field).toHaveValue("Keep this answer");
  await expect(field).toBeEnabled();
  await field.focus();
  await page.evaluate(() => window.__mockHub!.failNextBox("not_written"));
  await field.press("Enter");
  await expect(card(page)).toHaveAttribute("data-state", "refused");
  await expect(field).toHaveValue("Keep this answer");
  await toggle(page).click();
  await expect(bar(page)).toHaveText("Not sent");
});

test("collapsed status: ready, sending, answered", async ({ page }) => {
  await open(page);
  await page.getByTestId("ask-option").first().click();
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await page.getByTestId("ask-send").click();
  await expect(card(page)).toHaveAttribute("data-state", "sending");
  await toggle(page).click();
  await expect(bar(page)).toHaveText("Sending…");
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect(card(page)).toContainText("Which theme?");
  await expect(page.getByTestId("ask-receipt")).toContainText("You chose");
});

test("destinations omit quick reply controls", async ({ page }) => {
  for (const path of ["/", agent, "/settings", "/history"]) {
    await open(page, path);
    await expect(page.locator("hub-quick, .quick-replies")).toHaveCount(0);
    await expect(page.getByRole("button", { name: /Quick/ })).toHaveCount(0);
  }
});

test("every visible interactive target is at least 44px across touch screens", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 390, height: 844 },
    deviceScaleFactor: 2,
    hasTouch: true,
    isMobile: true,
  });
  const check = async (name: string) => {
    const failures = await page
      .locator(
        'button, a[href], input, textarea, select, summary, [role="button"], [tabindex="0"]',
      )
      .evaluateAll((els) =>
        els.flatMap((el) => {
          // The label is the tap target. Its pseudo-element fills the
          // gap up to the typed answer as well as the left padding.
          const target = el.closest("label.opt, label.opt-pick") ?? el;
          const r = target.getBoundingClientRect(),
            s = getComputedStyle(target);
          const extra = target.matches(".opt-pick")
            ? getComputedStyle(target, "::after")
            : null;
          const width = extra
            ? r.width - parseFloat(extra.left) - parseFloat(extra.right)
            : r.width;
          if (
            !r.width ||
            !r.height ||
            s.visibility === "hidden" ||
            r.bottom <= 0 ||
            r.top >= innerHeight ||
            r.right <= 0 ||
            r.left >= innerWidth ||
            el.closest("[hidden],details:not([open]) > :not(summary)")
          )
            return [];
          return width < 44 || r.height < 44
            ? [
                `${el.tagName} ${el.getAttribute("aria-label") || el.textContent?.trim().slice(0, 50)}: ${width}×${r.height}`,
              ]
            : [];
        }),
      );
    expect(failures, name).toEqual([]);
  };
  await open(page, "/");
  await check("agents");
  await open(page, agent, "working");
  await check("conversation");
  await open(page, agent);
  await check("question empty");
  // The last pixel of the 44 px target belongs to the radio, not the field.
  const pick = page.locator("label.opt-pick").first();
  await pick.scrollIntoViewIfNeeded();
  expect(
    await pick.evaluate((label) => {
      const { left } = label.parentElement!.getBoundingClientRect();
      const { top, height } = label.getBoundingClientRect();
      return label.contains(
        document.elementFromPoint(left + 43.5, top + height / 2),
      );
    }),
  ).toBe(true);
  await page
    .getByTestId("ask-text")
    .fill("A wrapped answer that stays visible and bordered");
  await check("question typed");
  await toggle(page).click();
  await check("question collapsed");
});
test("navigating to the same conversation clears collapse memory", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await open(page);
  await toggle(page).click();
  await page
    .locator(
      '.desktop-agents [data-testid=needs-you] [data-agent="box:b-scenario/a-scenario"]',
    )
    .click();
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
});
