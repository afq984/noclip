import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };
import codex from "../shared/fixtures/codex.json" with { type: "json" };
import fetches from "../shared/fixtures/fetch.json" with { type: "json" };
import hostile from "../shared/fixtures/hostile.json" with { type: "json" };

test("a task notification is a collapsed Background task step", async ({
  page,
}) => {
  const notice = {
    id: "9000:0",
    kind: "notice",
    code: "task-notification",
    text: "Fixture finished.",
  };
  const other = {
    id: "9001:0",
    kind: "notice",
    code: "non-human-origin",
    target: "scheduled",
    text: "Scheduled fixture.",
  };
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events: [...claude.events, notice, other] },
    }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const event = page.locator('[data-event-id="u-9000:0"]');
  await expect(event).toBeAttached();
  const folded = event.locator(
    "xpath=ancestor::details[contains(@class,'folded-steps')]",
  );
  if (await folded.count()) await folded.locator(":scope > summary").click();
  const step = event.locator("summary");
  await expect(step.locator(".tool")).toHaveText("Background task");
  await expect(event.getByText(notice.text)).toBeHidden();
  await step.click();
  await expect(event.getByText(notice.text)).toBeVisible();
  await expect(event.locator(".msg-user")).toHaveCount(0);
  // The raw origin is inside the fold.
  await expect(
    page.locator('[data-event-id="u-9001:0"] summary .tool'),
  ).toHaveText("Automatic message");
  await page.getByRole("button", { name: "More", exact: true }).click();
  const prompts = page.locator(".prompt-row");
  await expect(prompts.first()).toBeVisible();
  await expect(prompts.filter({ hasText: notice.text })).toHaveCount(0);
  await expect(prompts.filter({ hasText: other.text })).toHaveCount(0);
});

test("hostile agent markup stays text and cannot create executable elements", async ({
  page,
}) => {
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({ json: hostile }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const event = page.getByTestId("event");
  await expect(event).toContainText(
    '<img src=x onerror="window.hostileExecuted=true">',
  );
  await expect(event).toContainText(
    "<script>window.hostileExecuted=true</script>",
  );
  await expect(
    event.locator("img, script, #hostile-button, a[href^='javascript:']"),
  ).toHaveCount(0);
  expect(await page.evaluate(() => "hostileExecuted" in window)).toBe(false);
});

test("Show more fetches clipped output and updates its event immediately", async ({
  page,
}) => {
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({ json: { ...claude, events: codex.events } }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const event = page.locator('[data-event-id="u-308:0"]');
  await expect(event).toBeAttached();
  const folded = event.locator(
    "xpath=ancestor::details[contains(@class,'folded-steps')]",
  );
  if (await folded.count()) await folded.locator(":scope > summary").click();
  const call = event.locator("xpath=ancestor::hub-event[2]");
  if (await call.count()) await call.getByTestId("tool-toggle").click();
  await page.evaluate((entries) => {
    for (const [handle, { text }] of Object.entries(entries)) {
      window.__mockHub!.setFetch(handle, "claude/a-2-idle", text);
    }
  }, fetches);
  await event.getByRole("button", { name: "Show more" }).click();
  await expect(event).toContainText("duplicate output\nsecond block");
  await expect(event.getByRole("button", { name: "Show more" })).toHaveCount(0);
});

test("a hidden tab unsubscribes screen streaming and restores it on return", async ({
  page,
}) => {
  await page.goto("/a/devbox/permission?mock=1");
  await page.getByTestId("view-screen").click();
  const screens = () =>
    page.evaluate(() => window.__mockHub!.inspect().viewingScreens);
  await expect.poll(screens).toHaveLength(1);
  // Chromium's headless visibility is deterministic through the same Page Visibility API.
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", {
      configurable: true,
      value: true,
    });
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      value: "hidden",
    });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect.poll(screens).toEqual([]);
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", {
      configurable: true,
      value: false,
    });
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      value: "visible",
    });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect.poll(screens).toHaveLength(1);
  await expect(page.getByTestId("screen")).toBeVisible();
});

test("Ask is a named group with subject, question, live feedback and T3-sized options", async ({
  page,
}) => {
  await page.goto("/a/devbox/permission?mock=1");
  const card = page.getByRole("group", {
    name: "Allow Bash: go test ./auth/...",
  });
  await expect(card).toBeVisible();
  await expect(card.locator(".ask-subject")).toHaveText("go test ./auth/...");
  await expect(card.locator("p").first()).toHaveText(
    "Allow Bash: go test ./auth/...",
  );
  for (const button of await card.getByTestId("ask-option").all())
    // T3 Code's 32 px rows with a mouse; touch gets 44 px (ask-collapse's target sweep).
    expect((await button.boundingBox())!.height).toBeGreaterThanOrEqual(32);
  await card.getByTestId("ask-option").first().click();
  await card.getByTestId("ask-send").click();
  await expect(page.getByTestId("ask-receipt")).toHaveAttribute(
    "aria-live",
    "polite",
  );
});
