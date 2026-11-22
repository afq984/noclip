import { test, expect, type Page } from "../shared/browser-test.ts";
const open = async (page: Page, path = "/a/devbox/permission") => {
  await page.goto(`${path}?mock=1`);
  await expect(page.getByTestId("app-ready")).toBeAttached();
};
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
  await page.evaluate(() => window.__mockHub!.replaceAsk());
  await expect(card(page)).not.toHaveAttribute("data-dialog", id);
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await toggle(page).click();
  await page.evaluate((id) => window.__mockHub!.patchAsk({ id }), id);
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await page.getByTestId("back-agents").click();
  await page
    .locator('[data-testid=machine-group] [data-agent="devbox/permission"]')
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
    await open(page, "/a/local/live");
    const field = page.getByTestId("composer-input");
    if (draft) await field.fill("Keep my draft");
    else await field.focus();
    await page.evaluate(() => {
      window.__mockHub!.advance();
      window.__mockHub!.advance();
    });
    await expect(card(page)).toHaveAttribute("data-collapsed", "true");
    if (draft) await expect(field).toHaveValue("Keep my draft");
  });

test("desktop focus stays expanded; a draft collapses a new arrival", async ({
  page,
}) => {
  await open(page, "/a/local/live");
  await page.getByTestId("composer-input").fill("draft");
  await page.evaluate(() => {
    window.__mockHub!.advance();
    window.__mockHub!.advance();
  });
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

test("Esc collapses and digits select only expanded; choices survive collapse", async ({
  page,
}) => {
  await open(page);
  await toggle(page).focus();
  await page.keyboard.press("1");
  await expect(page.getByTestId("ask-option").first()).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await page.keyboard.press("Escape");
  await expect(toggle(page)).toBeFocused();
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
  await page.keyboard.press("2");
  await toggle(page).click();
  await expect(page.getByTestId("ask-option").first()).toHaveAttribute(
    "aria-checked",
    "true",
  );
  expect(await sends(page)).toHaveLength(0);
});

test("typed field is always bordered, input selects, text survives collapse and refusal", async ({
  page,
}) => {
  await open(page, "/a/devbox/question");
  const field = page.getByTestId("ask-text");
  await expect(field).toBeVisible();
  expect(
    await field.evaluate((el) => getComputedStyle(el).borderTopWidth),
  ).toBe("1px");
  await field.focus();
  await field.fill("Keep this answer");
  await expect(page.getByTestId("ask-option").last()).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await field.press("Escape");
  await expect(page.getByTestId("ask-option").last()).toBeFocused();
  await page.keyboard.press("Escape");
  await toggle(page).click();
  await expect(field).toHaveValue("Keep this answer");
  await expect(field).toBeEnabled();
  await field.focus();
  await page.evaluate(() =>
    window.__mockHub!.typedAnswerFailure("answer_field_busy"),
  );
  await field.press("Enter");
  await expect(card(page)).toHaveAttribute("data-state", "refused");
  await expect(field).toHaveValue("Keep this answer");
  await toggle(page).click();
  await expect(bar(page)).toHaveText("Not sent");
  await expect(card(page).getByRole("alert")).toBeAttached();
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
  await expect(card(page)).toHaveCount(0);
  await expect(page.getByTestId("ask-receipt")).toContainText("You chose");
});

test("collapsed status: waiting, held, changed", async ({ page }) => {
  await open(page);
  await toggle(page).click();
  await expect(bar(page)).toContainText("3m");
  await toggle(page).click();
  await page.getByTestId("ask-option").first().click();
  await page.evaluate(() => window.__mockHub!.online(false));
  await page.getByTestId("ask-send").click();
  await toggle(page).click();
  await expect(bar(page)).toHaveText("Held");
  await toggle(page).click();
  await card(page).getByRole("button", { name: "Cancel", exact: true }).click();
  await page.evaluate(() => {
    window.__mockHub!.online(true);
    window.__mockHub!.replaceAsk();
  });
  await toggle(page).click();
  await expect(bar(page)).toHaveText("Changed");
  await expect(card(page).getByRole("alert")).toBeAttached();
});

test("unparsable card offers Screen, Esc and Keys; collapse uses dialog title", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({
      parsed: false,
      title: "A terminal-only prompt",
    }),
  );
  await expect(card(page)).toContainText("Can't show this prompt as buttons.");
  await toggle(page).click();
  await expect(toggle(page)).toContainText("A terminal-only prompt");
  await toggle(page).click();
  await card(page)
    .getByRole("button", { name: "Keys: open the key pad on the screen" })
    .click();
  await expect(page.getByTestId("screen")).toBeVisible();
  await expect(
    page.getByRole("group", { name: "Keys", exact: true }),
  ).toBeVisible();
});

test("Keys belongs to Screen footer; closes on leaving and navigation; raw Type without dialog", async ({
  page,
}) => {
  await open(page, "/a/local/claude");
  await expect(
    page.locator("#composer").getByRole("button", { name: /Keys/ }),
  ).toHaveCount(0);
  await page.getByTestId("view-screen").click();
  await page.getByTestId("screen-keys").click();
  await expect(page.getByTestId("screen-keys")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(page.getByTestId("composer-send")).toHaveText("Type");
  await page.getByTestId("composer-input").fill("raw words");
  await page.getByTestId("composer-send").click();
  await expect
    .poll(async () => (await sends(page))[0]?.request.kind)
    .toBe("raw");
  await page.getByTestId("view-screen").click();
  await expect(page.locator("#keypad")).toHaveCount(0);
  await page.getByTestId("view-screen").click();
  await expect(page.getByTestId("screen-keys")).toHaveAttribute(
    "aria-pressed",
    "false",
  );
  await page.getByTestId("back-agents").click();
  await page
    .locator('[data-testid=machine-group] [data-agent="devbox/permission"]')
    .click();
  await page.getByTestId("view-screen").click();
  await page.getByTestId("screen-keys").click();
  await expect(card(page)).toBeHidden();
  await expect(page.getByTestId("composer-send")).toHaveText("Queue");
});

test("Stop is online-working only, inert 600 ms, sends Esc and waits for ack", async ({
  page,
}) => {
  await page.clock.install();
  await open(page, "/a/local/live");
  const stop = page.getByTestId("stop");
  await expect(stop).toBeVisible();
  await stop.click();
  expect(await sends(page)).toHaveLength(0);
  await page.clock.fastForward(601);
  await page.evaluate(() => window.__mockHub!.holdSendRequests(true));
  await stop.click();
  await expect(stop).toHaveText("Stopping…");
  await stop.dispatchEvent("click");
  await page.evaluate(() => window.__mockHub!.holdSendRequests(false));
  await expect.poll(async () => (await sends(page)).length).toBe(1);
  const request = (await sends(page))[0]!.request;
  expect(request.kind).toBe("interrupt");
  expect(request.payload).toEqual({ key: "Escape" });
  expect(request.aim).toHaveProperty("conv");
  await page.clock.fastForward(5001);
  await expect(stop).toHaveText("Stop");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(stop).toHaveCount(0);
  await page.evaluate(() => {
    window.__mockHub!.online(true);
    window.__mockHub!.advance();
    window.__mockHub!.advance();
  });
  await expect(stop).toHaveCount(0);
});

test("destinations omit quick reply controls", async ({ page }) => {
  for (const path of [
    "/",
    "/a/local/claude",
    "/a/devbox/permission",
    "/settings",
    "/history",
  ]) {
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
          const r = el.getBoundingClientRect(),
            s = getComputedStyle(el);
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
          return r.width < 44 || r.height < 44
            ? [
                `${el.tagName} ${el.getAttribute("aria-label") || el.textContent?.trim().slice(0, 50)}: ${r.width}×${r.height}`,
              ]
            : [];
        }),
      );
    expect(failures, name).toEqual([]);
  };
  await open(page, "/");
  await check("agents");
  await open(page, "/a/local/claude");
  await check("conversation");
  await open(page);
  await check("approval expanded");
  await toggle(page).click();
  await check("approval collapsed");
  await open(page, "/a/devbox/question");
  await check("question empty");
  await page
    .getByTestId("ask-text")
    .fill("A wrapped answer that stays visible and bordered");
  await check("question typed");
  await toggle(page).click();
  await check("question collapsed");
  await page.getByTestId("view-screen").click();
  await page.getByTestId("screen-keys").click();
  await check("Screen with keys");
});

test("wizard successor keeps collapse across an update with no card", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.patchAsk({ multi: [1, 2] }));
  const ask = await page.evaluate(
    () =>
      window.__mockHub!.inspect().agents.find((a) => a.term === "permission")!
        .ask!,
  );
  await toggle(page).click();
  await page.evaluate(() => window.__mockHub!.patchAsk(null));
  await expect(card(page)).toHaveCount(0);
  await page.evaluate(
    (ask) =>
      window.__mockHub!.patchAsk({
        ...ask,
        id: `${ask.id}_next`,
        multi: [2, 2],
      }),
    ask,
  );
  await expect(card(page)).toHaveAttribute("data-collapsed", "true");
});

test("navigating to the same conversation clears collapse memory", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await open(page);
  await toggle(page).click();
  await page
    .locator(
      '.desktop-agents [data-testid=needs-you] [data-agent="devbox/permission"]',
    )
    .click();
  await expect(card(page)).toHaveAttribute("data-collapsed", "false");
});

test("Codex question offers typing only for a notes option", async ({
  page,
}) => {
  await open(page, "/a/devbox/codex");
  await page.evaluate(() => {
    const hub = window.__mockHub!;
    hub.setStatus("devbox", "codex", "blocked");
    hub.patchAsk(
      {
        id: "codex-question",
        kind: "question",
        parsed: true,
        hash: "codex-question",
        title: "Which option?",
        options: [
          { n: "1", label: "First", role: "answer" },
          { n: "2", label: "Second", role: "answer" },
        ],
        openedAt: 1794016800000,
        asOf: 1794016800000,
      },
      "devbox",
      "codex",
    );
  });
  await expect(card(page)).toBeVisible();
  if ((await card(page).getAttribute("data-collapsed")) === "true")
    await toggle(page).click();
  await expect(page.getByTestId("ask-option")).toHaveCount(2);
  await expect(page.getByTestId("ask-text")).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk(
      {
        options: [
          { n: "1", label: "First", role: "answer" },
          { n: "2", label: "Second", role: "answer" },
          {
            n: "3",
            label: "None of the above",
            role: "answer",
            needsText: true,
          },
        ],
      },
      "devbox",
      "codex",
    ),
  );
  const field = page.getByTestId("ask-text");
  await expect(field).toBeEnabled();
  await field.fill("Write a different answer");
  await field.press("Enter");
  await expect(page.getByTestId("ask-receipt")).toContainText(
    "typed an answer",
  );
});
