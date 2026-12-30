import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import claude from "../shared/fixtures/claude.json" with { type: "json" };
const boot = async (page: Page, path = "/") => {
  await page.goto(`${path}${path.includes("?") ? "&" : "?"}mock=1`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
};
const open = (page: Page) =>
  boot(page, "/a/box:host/a-2-idle?scenario=host-transcript");
test("opening a conversation loads its real parser events", async ({
  page,
}) => {
  await boot(page, "/?scenario=host-transcript");
  await page.locator('[data-agent="box:host/a-2-idle"]').first().click();
  await expect(page).toHaveURL(/a-2-idle/);
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "box:host/a-2-idle",
  );
  await expect(page.getByTestId("transcript")).toHaveAttribute("role", "log");
  await expect(
    page.getByTestId("event").filter({ hasText: "hello back" }),
  ).toBeVisible();
});

/** Turns on "Show unsupported records" in Settings, and comes back. */
async function showRecords(page: Page) {
  const here = page.url();
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { navigate(route: string): void };
    };
    hub.navigate("/settings");
  });
  await page
    .getByRole("checkbox", { name: "Show unsupported records" })
    .check();
  await page.goBack();
  await expect(page).toHaveURL(here);
}
test("each event kind has a display surface, including non-speech records", async ({
  page,
}) => {
  await open(page);
  // Unsupported records are left out until Settings asks for them.
  const unsupported = page
    .getByTestId("event")
    .filter({ hasText: "Unsupported record" });
  await expect(unsupported).toHaveCount(0);
  await showRecords(page);
  for (const kind of new Set(claude.events.map((e) => e.kind)))
    await expect(
      page.locator(`[data-testid="event"][data-kind="${kind}"]`).first(),
    ).toBeAttached();
  await expect(
    page.getByTestId("event").filter({ hasText: "Unsupported record" }).first(),
  ).toBeAttached();
  await expect(page.getByTestId("diff").first()).toBeAttached();
  await expect(page.getByTestId("subagent").first()).toBeAttached();
  await expect(page.getByTestId("thinking").first()).toBeAttached();
});
test("tool disclosure expands and collapses without losing content", async ({
  page,
}) => {
  await open(page);
  const event = page.locator("[data-testid=event][data-kind=call]").first();
  const button = event.getByTestId("tool-toggle");
  await expect(button).toHaveAttribute("aria-expanded", "false");
  await expect(event.getByTestId("tool-body")).toBeHidden();
  const folded = event.locator(
    "xpath=ancestor::details[contains(@class,'folded-steps')]",
  );
  if (await folded.count()) await folded.locator(":scope > summary").click();
  await button.click();
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await expect(event.getByTestId("tool-body")).toBeVisible();
  await button.click();
  await expect(event.getByTestId("tool-body")).toBeHidden();
});
test("jump to latest resumes following the long transcript", async ({
  page,
}) => {
  await boot(page, "/a/box:host/a-2-idle?scenario=host-long");
  const log = page.getByTestId("transcript");
  await expect(log).toHaveAttribute("data-event-count", "2000");
  await log.evaluate((el) => {
    el.scrollTop = 0;
    el.dispatchEvent(new Event("scroll"));
  });
  await expect(page.getByTestId("jump-latest")).toBeVisible();
  await page.getByTestId("jump-latest").click();
  await expect
    .poll(() =>
      log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop),
    )
    .toBeLessThanOrEqual(48);
});
test("notification URL lands on the agent and Back returns to Agents", async ({
  page,
}) => {
  await boot(page, "/a/box:b-scenario/a-scenario?scenario=box-agent-question");
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    "box:b-scenario/a-scenario",
  );
  await expect(page.getByTestId("ask-card")).toBeVisible();
  await page.getByTestId("back-agents").click();
  await expect(page.getByTestId("agents-list")).toBeVisible();
  await expect(page).toHaveURL(/\/\?.*mock=1/);
});
test("opening a working agent delays the spinner and keeps Stop available", async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await boot(page, "/?scenario=box-agent-working");
  await page.evaluate(() => {
    window.__mockHub!.holdPageReplies("conv.page", true);
  });
  await page
    .locator('[data-agent="box:b-scenario/a-scenario"]')
    .first()
    .click();
  const transcript = page.getByTestId("transcript");
  await expect(transcript).toBeVisible();
  await expect(transcript).not.toContainText("Loading conversation");
  const row = transcript.locator(".working-row");
  const opening = transcript.locator(".opening-page");
  await expect(opening).toHaveCSS("animation-name", "wait-for-page");
  await expect(opening).toHaveCSS("animation-duration", "0.3s");
  await expect(page.getByTestId("composer-stop")).toBeVisible();
  const spinner = opening.locator(".spinner");
  await expect(spinner).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", false),
  );
  await expect(row).toBeVisible();
  await expect(spinner).toHaveCount(0);
});
