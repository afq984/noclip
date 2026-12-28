import { test, expect, type Page } from "../shared/browser-test.ts";

async function open(page: Page, scenario: "bash" | "question") {
  const agent = scenario === "bash" ? "permission" : "question";
  await page.goto(`/a/devbox/${agent}?mock=1&scenario=exact-${scenario}`);
  await expect(page.getByTestId("app-ready")).toBeAttached();
}

for (const [width, height] of [
  [390, 844],
  [390, 450],
  [1440, 900],
] as const) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`exact Ask pins Send at ${width}×${height} in ${colorScheme}`, async ({
      newPage,
    }) => {
      const page = await newPage({ viewport: { width, height }, colorScheme });
      await open(page, "bash");
      const card = page.getByTestId("ask-card");
      await expect(card).not.toContainText("From the screen");
      const showAll = page.getByTestId("ask-show-all");
      await expect(showAll).toHaveText("Show all · 12 lines");
      await showAll.click();
      await expect(card).toContainText("git diff --stat");
      await expect(showAll).toHaveText("Show less");
      const send = page.getByTestId("ask-send");
      const actions = page.getByTestId("ask-actions");
      await expect(actions).toHaveCSS("position", "sticky");
      await expect(send).toBeInViewport();
      await expect(send).toBeDisabled();
      expect(
        await send.evaluate((el) => {
          const box = el.getBoundingClientRect();
          const card = el.closest(".ask")!.getBoundingClientRect();
          const composer = document
            .querySelector(".composer")!
            .getBoundingClientRect();
          const center = document.elementFromPoint(
            box.x + box.width / 2,
            box.y + box.height / 2,
          );
          return (
            box.top >= card.top &&
            box.bottom <= card.bottom &&
            box.bottom <= composer.top &&
            box.bottom <= window.innerHeight &&
            (center === el || el.contains(center))
          );
        }),
      ).toBe(true);
    });
  }
}

test("held approval sends the selected semantic option with the reason", async ({
  page,
}) => {
  await open(page, "bash");
  const no = page.getByRole("radio", { name: "No", exact: true });
  await no.click();
  const reason = page.getByTestId("ask-reason");
  await reason.fill("Use the local fixture.");
  await page.getByRole("radio", { name: "Yes", exact: true }).click();
  await expect(reason).toHaveCount(0);
  await page.getByRole("radio", { name: "No", exact: true }).click();
  await expect(reason).toHaveValue("Use the local fixture.");
  await reason.press("Enter");
  await expect(page.getByTestId("ask-receipt")).toContainText("No");
  const [sent] = await page.evaluate(() => window.__mockHub!.inspect().sends);
  expect(sent?.request.payload).toMatchObject({
    option: "deny",
    reason: "Use the local fixture.",
  });
});

test("exact questions use previews, typed answers, and indexed choices", async ({
  page,
}) => {
  await open(page, "question");
  const card = page.getByTestId("ask-card");
  await expect(card.locator(".qblock kbd")).toHaveCount(0);
  await expect(page.getByTestId("ask-preview")).toContainText(
    "astro.config.mjs",
  );
  await card.getByRole("radio", { name: /Hugo/ }).check();
  await expect(page.getByTestId("ask-preview")).toContainText("hugo.toml");
  await expect(card.getByText("1 of 2 answered")).toBeVisible();
  await card.getByRole("checkbox", { name: /Search/ }).check();
  await card.getByRole("checkbox", { name: /Dark mode/ }).check();
  await card.getByTestId("ask-text").last().fill("Feeds");
  await page.getByRole("button", { name: "Send answers" }).click();
  // The hub's "your answers" label names nothing; the receipt lists the options picked and never
  // the typed text ("Feeds"), which is still in what was sent.
  await expect(page.getByTestId("ask-receipt")).toHaveText(
    /^✓You chose Hugo, Search, Dark mode · \d\d:\d\d$/,
  );
  await expect(page.getByTestId("ask-receipt")).not.toContainText("Feeds");
  const [sent] = await page.evaluate(() => window.__mockHub!.inspect().sends);
  expect(sent?.request.payload).toMatchObject({
    answers: [
      { q: 0, picks: [1] },
      { q: 1, picks: [0, 1], text: "Feeds" },
    ],
  });
});

test("held Ask releases to a fresh screen prompt and locks while unknown", async ({
  page,
}) => {
  await open(page, "bash");
  const card = page.getByTestId("ask-card");
  await page.getByRole("radio", { name: "Yes", exact: true }).click();
  await page.evaluate(() => window.__mockHub!.patchAsk({ state: "unknown" }));
  await expect(card).toHaveAttribute("data-state", "unknown");
  await expect(
    card.getByText("This prompt may already be answered.", { exact: true }),
  ).toBeVisible();
  await expect(
    card.getByRole("radio", { name: "Yes", exact: true }),
  ).toBeDisabled();
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  await expect(page.getByTestId("ask-release")).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.patchAsk({ state: "pending" }));
  await page.getByTestId("ask-release").click();
  await expect(card).toContainText(
    "The hub lost its direct link to this prompt",
  );
  await expect(card).toContainText("From the screen");
  await expect(page.getByTestId("ask-send")).toBeDisabled();
  await expect(card.getByRole("radio", { checked: true })).toHaveCount(0);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({ fallbackCause: "interrupted" }),
  );
  await expect(
    card.getByText(
      "The hub lost its direct link to this prompt. Answer through the screen now.",
      { exact: true },
    ),
  ).toBeVisible();
});

test("conversation sheet toggles Hold approvals", async ({ page }) => {
  await open(page, "bash");
  await page.getByRole("button", { name: "More", exact: true }).click();
  const hold = page.getByTestId("hold-switch");
  await expect(hold).toHaveAttribute("aria-checked", "true");
  await hold.click();
  await expect(hold).toHaveAttribute("aria-checked", "false");
});

test("an Unknown prompt disables dialog keys in Screen", async ({ page }) => {
  await open(page, "bash");
  await page.evaluate(() => window.__mockHub!.patchAsk({ state: "unknown" }));
  await expect(page.getByTestId("ask-card")).toContainText(
    "This prompt may already be answered.",
  );
  await page.getByRole("button", { name: "Show screen" }).click();
  await page.getByTestId("screen-keys").click();
  const keys = page.getByRole("group", { name: "Keys", exact: true });
  for (const name of ["1", "2", "3", "Enter", "↑", "↓"]) {
    await expect(
      keys.getByRole("button", { name, exact: true }),
    ).toBeDisabled();
  }
});

test("an unknown harness can hold approvals and send typed answers", async ({
  page,
}) => {
  await page.goto("/a/devbox/question?mock=1&scenario=unknown-harness");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await expect(page.locator(".conv-title")).toContainText("example");
  await page.getByRole("button", { name: "More", exact: true }).click();
  const hold = page.getByTestId("hold-switch");
  await hold.click();
  await expect(hold).toHaveAttribute("aria-checked", "true");
  await page.getByRole("button", { name: "Close dialog" }).click();

  await page.getByTestId("ask-text").fill("A custom answer");
  await page.getByTestId("ask-send").click();
  await expect(page.getByTestId("ask-receipt")).toContainText(
    "You typed an answer",
  );
});

test("Antigravity has no Hold approvals switch", async ({ page }) => {
  await page.goto("/a/local/claude?mock=1&scenario=agy");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const sheet = page.getByRole("dialog", { name: "Conversation" });
  await expect(
    sheet.getByText("Not available for Antigravity agents yet."),
  ).toBeVisible();
  await expect(sheet.getByTestId("hold-switch")).toHaveCount(0);
  await expect(
    sheet.getByRole("combobox", { name: "Managed by" }),
  ).toBeVisible();
});

test("missing capabilities disable Hold and typed screen answers", async ({
  page,
}) => {
  await page.goto("/a/devbox/question?mock=1&capabilities=missing");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await expect(page.getByTestId("ask-text")).toBeDisabled();
  await page.getByRole("button", { name: "More", exact: true }).click();
  await expect(
    page.getByRole("dialog", { name: "Conversation" }),
  ).toBeVisible();
  await expect(page.getByTestId("hold-switch")).toHaveCount(0);
});

test("typedAnswers false hides exact text inputs and disables screen text", async ({
  page,
}) => {
  await page.goto("/a/devbox/question?mock=1&capabilities=no-typed-answers");
  await expect(page.getByTestId("ask-text")).toBeDisabled();
  await page.goto(
    "/a/devbox/question?mock=1&scenario=exact-question&capabilities=no-typed-answers",
  );
  await expect(page.getByTestId("ask-card")).toContainText("Question · 2");
  await expect(page.getByTestId("ask-text")).toHaveCount(0);
});

test("holdShowsDialog false omits the dialog caveat while keeping Hold", async ({
  page,
}) => {
  await page.goto("/a/devbox/approval?mock=1");
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const hold = page.getByTestId("hold-switch");
  await expect(hold).toContainText("command approvals wait up to");
  await expect(hold).not.toContainText("may show a dialog during the hold");
  await hold.click();
  await expect(hold).toHaveAttribute("aria-checked", "true");
});

test("tool input shows visible escapes and counts mixed line endings", async ({
  page,
}) => {
  await open(page, "bash");
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({
      tool: { name: "Write", kind: "write" },
      input: {
        path: "fixture.txt",
        content: { text: "one\rtwo\r\nthree\nfour\u202e\u001b" },
      },
      more: true,
      lines: 12,
    }),
  );
  const card = page.getByTestId("ask-card");
  await expect(card.locator(".dl--code")).toHaveCount(4);
  await expect(card).toContainText("four\\u202e␛");
  await expect(card.locator(".diff-file")).toContainText("12 lines");
  await expect(page.getByTestId("ask-show-all")).toHaveText(
    "Show all · 12 lines",
  );
  await expect(card.locator(".xs")).toHaveCSS("unicode-bidi", "isolate");
});

test("unparsed patch keeps its original text visible", async ({ page }) => {
  await open(page, "bash");
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({
      tool: { name: "apply_patch", kind: "codex_patch" },
      input: { patch: "unrecognized patch text" },
    }),
  );
  const card = page.getByTestId("ask-card");
  await expect(card).toContainText("Apply this patch?");
  await expect(card).toContainText("Couldn't parse this patch");
  await expect(card).toContainText("unrecognized patch text");
});

test("line numbers of a held file and change stay whole", async ({ page }) => {
  await open(page, "bash");
  const card = page.getByTestId("ask-card");
  const heights = () =>
    card
      .locator(".dl:not(.h)")
      .evaluateAll((all) => [
        ...new Set(all.map((line) => line.getBoundingClientRect().height)),
      ]);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({
      tool: { name: "Write", kind: "write" },
      input: { path: "a.txt", content: { text: "a\n".repeat(1200) } },
    }),
  );
  await expect(card.locator(".dl--code")).toHaveCount(1200);
  expect(await heights()).toHaveLength(1);
  await page.evaluate(() =>
    window.__mockHub!.patchAsk({
      tool: { name: "Edit", kind: "edit" },
      input: {
        path: "a.txt",
        diff: {
          path: "a.txt",
          op: "modify",
          added: 1,
          removed: 1,
          hunks: [98, 998, 1200].map((at) => ({
            old: [at, 3] as [number, number],
            new: [at, 3] as [number, number],
            lines: [" a", "-b", "+c", " d"],
          })),
        },
      },
    }),
  );
  await expect(card.locator(".dl:not(.h)")).toHaveCount(12);
  expect(await heights()).toHaveLength(1);
});

test("a held file's line isn't indented as the one before it was", async ({
  page,
}) => {
  await open(page, "bash");
  const text = page.getByTestId("ask-card").locator(".dl-text");
  const held = (content: string) =>
    page.evaluate((content) => {
      window.__mockHub!.patchAsk({
        tool: { name: "Write", kind: "write" },
        input: { path: "a.txt", content: { text: content } },
      });
    }, content);
  const hangs = () =>
    text.evaluate((el: HTMLElement) =>
      ["--indent", "--tabs", "--stop"].map((name) =>
        el.style.getPropertyValue(name),
      ),
    );
  await held("\t\t  indented\n");
  await expect(text).toHaveText("\t\t  indented", { useInnerText: false });
  expect(await hangs()).toEqual(["2", "2", "var(--tab)"]);
  await held("flush\n");
  await expect(text).toHaveText("flush");
  expect(await hangs()).toEqual(["0", "0", ""]);
});
