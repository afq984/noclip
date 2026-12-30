import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import { boxIDs } from "../shared/mock-boxes.ts";

const sizes = [
  { name: "phone", width: 390, height: 844 },
  { name: "desktop", width: 1440, height: 900 },
];
const boot = async (page: Page, path = "/", extra = "") => {
  await page.goto(`${path}?mock=1&scenario=boxes${extra}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
};
const row = (page: Page, term: string) =>
  page.getByTestId("box-group").locator(`[data-agent="local/${term}"]`);
const needsRow = (page: Page, term: string) =>
  page.getByTestId("needs-you").locator(`[data-agent="local/${term}"]`);
/** Opens an agent from its box group, going Back first on a phone. */
async function open(page: Page, term: string) {
  const back = page.getByTestId("back-agents");
  if (await back.isVisible()) await back.click();
  await row(page, term).click();
  await expect(page.getByTestId("conversation")).toHaveAttribute(
    "data-agent",
    `local/${term}`,
  );
}
const reply = { timeout: 10_000 };
const screens = (page: Page) =>
  page.evaluate(() =>
    window.__mockHub!.inspect().viewingScreens.map((v) => v.agent),
  );
async function answerAstro(page: Page) {
  const card = page.getByTestId("ask-card");
  await expect(card).not.toContainText("From the screen");
  await card.getByRole("radio", { name: /Astro/ }).check();
  await card.getByTestId("ask-send").click();
  await expect(page.getByTestId("transcript")).toContainText(
    "Going with Astro",
    reply,
  );
  // The receipt names the answer, and "You" is this client's own send, not a device name.
  const receipt = page.getByTestId("ask-receipt");
  await expect(receipt).toHaveText(/^✓You chose Astro · \d\d:\d\d$/);
  await expect(receipt).not.toContainText("your answers");
  await expect(receipt).not.toContainText("this phone");
}

for (const size of sizes)
  test.describe(size.name, () => {
    test.use({ viewport: { width: size.width, height: size.height } });
    const phone = size.width < 900;

    test("one Needs you above stable box groups, apart from machines", async ({
      page,
    }) => {
      await boot(page);
      const needs = page.getByTestId("needs-you").getByTestId("agent-row");
      await expect(needs).toHaveCount(2);
      await expect(needs.nth(0)).toHaveAttribute(
        "data-agent",
        "local/web-docs",
      );
      await expect(needs.nth(0)).toContainText("Cut off");
      await expect(needs.nth(0)).toContainText("Box web · Last seen");
      await expect(needs.nth(1)).toContainText(
        "Box api · Which site generator",
      );
      const groups = page.getByTestId("box-group");
      expect(
        await groups.evaluateAll((all) => all.map((g) => g.dataset.box)),
      ).toEqual(Object.values(boxIDs));
      await expect(groups.locator(".note--box")).toHaveText([
        "",
        "",
        "Recovering",
        "Needs a restart",
        "Starting…",
      ]);
      await expect(row(page, "api-claude").locator(".row-name")).toHaveText(
        "claude",
      );
      await expect(row(page, "web-claude").locator(".row-name")).toHaveText(
        "claude",
      );
      await expect(row(page, "api-review")).toContainText("Managed by claude");
      await expect(page.getByTestId("managed-group")).toHaveCount(0);
      await expect(groups.nth(2).getByTestId("agent-row")).toContainText(
        "as of",
      );
      // The heading's note says the state; no paragraph repeats it.
      await expect(groups.nth(3)).toContainText("Needs a restart");
      await expect(groups.nth(3).locator(".box-notice")).toHaveCount(0);
      // Starting: the heading says it, and there is nothing to press.
      await expect(groups.nth(4).locator(".box-notice, .box-act")).toHaveCount(
        0,
      );
      const machine = page.getByTestId("machine-group");
      await expect(machine).toHaveCount(1);
      await expect(machine.getByTestId("agent-row")).toHaveText(/notes/);
      await needs.nth(1).click();
      const where = page.locator(".conv-header .where");
      await expect(where).toContainText("Box api");
      await expect(where).not.toContainText("Local");
      await expect(page.getByTestId("view-screen")).toBeHidden();
      await expect(page.getByTestId("view-screen-desktop")).toBeHidden();
      await open(page, "data-etl");
      await expect(page.locator(".conv-header .where")).toContainText(
        "Box data (Recovering)",
      );
      await page.getByTestId("composer-input").fill("Status?");
      await expect(page.getByTestId("composer-send")).toBeDisabled();
      await expect(page.locator("#composer-hint")).toHaveText(
        "Can't send yet: box data · Recovering",
      );
    });

    test("Back focuses the visible row the agent was opened from", async ({
      page,
    }) => {
      await boot(page);
      await open(page, "web-claude");
      await expect(page).toHaveURL(
        /\/a\/local\/web-claude\?mock=1&scenario=boxes$/,
      );
      await page.goBack();
      await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
      await expect(page.getByTestId("agents-list").first()).toBeVisible();
      await expect(row(page, "web-claude")).toBeFocused();
      await page.getByTestId("box-group").first().locator("h2 button").click();
      await expect(row(page, "api-claude")).toBeHidden();
      await needsRow(page, "api-claude").click();
      if (phone) {
        await page.getByTestId("back-agents").click();
        await expect(needsRow(page, "api-claude")).toBeFocused();
        await needsRow(page, "api-claude").click();
      }
      // The need clears and the group is folded: its heading takes focus.
      await answerAstro(page);
      await page.goBack();
      await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
      await expect(needsRow(page, "api-claude")).toHaveCount(0);
      await expect(
        page.getByTestId("box-group").first().locator("h2 button"),
      ).toBeFocused();
      if (!phone) {
        // The group's first row: the one above it is the box before.
        await open(page, "web-docs");
        await page.keyboard.press("Alt+ArrowUp");
        await expect(page.locator(".conv-header .where")).toContainText(
          "Box api",
        );
        await expect(page).toHaveURL(
          /\/a\/local\/api-claude\?mock=1&scenario=boxes$/,
        );
      }
    });

    test("a cancelled choice never names the receipt", async ({ page }) => {
      await boot(page, "/a/local/api-claude");
      const card = page.getByTestId("ask-card");
      await page.evaluate(() => window.__mockHub!.online(false));
      await card.getByRole("radio", { name: /Astro/ }).check();
      await card.getByTestId("ask-send").click();
      await card.getByRole("button", { name: "Cancel" }).click();
      await page.evaluate(() => window.__mockHub!.online(true));
      await card.getByRole("radio", { name: /Hugo/ }).check();
      await card.getByTestId("ask-send").click();
      await expect(page.getByTestId("ask-receipt")).toHaveText(
        /^✓You chose Hugo · \d\d:\d\d$/,
        reply,
      );
    });

    test("a long choice wraps in the receipt without widening the transcript", async ({
      page,
    }) => {
      await boot(page, "/a/local/api-claude");
      const long = "W".repeat(48);
      await page.evaluate((label) => {
        const hub = window.__mockHub!;
        const ask = hub
          .inspect()
          .agents.find((a) => a.term === "api-claude")!.ask!;
        hub.patchAsk(
          {
            questions: ask.questions!.map((q) => ({
              ...q,
              options: q.options.map((o) =>
                o.label === "Astro" ? { ...o, label } : o,
              ),
            })),
          },
          "local",
          "api-claude",
        );
      }, long);
      const card = page.getByTestId("ask-card");
      await card.getByRole("radio", { name: new RegExp(long) }).check();
      await card.getByTestId("ask-send").click();
      await expect(page.getByTestId("ask-receipt")).toContainText(long, reply);
      const log = page.getByTestId("transcript");
      expect(
        await log.evaluate((el) => el.scrollWidth - el.clientWidth),
      ).toBeLessThanOrEqual(0);
    });

    test("drafts stay with their agent across boxes", async ({ page }) => {
      await boot(page);
      await open(page, "web-claude");
      const field = page.getByTestId("composer-input");
      await field.fill("Also shrink the logo");
      await open(page, "api-claude");
      await expect(field).toHaveValue("");
      await answerAstro(page);
      await expect(
        page.getByTestId("needs-you").getByTestId("agent-row"),
      ).toHaveCount(1);
      if (phone) await page.getByTestId("back-agents").click();
      await expect(
        row(page, "web-claude").getByLabel("Draft saved"),
      ).toBeVisible();
      await open(page, "web-claude");
      await expect(field).toHaveValue("Also shrink the logo");
      await field.fill("Also shrink the logo on phones");
      await page.getByTestId("composer-send").click();
      await expect(page.getByTestId("transcript")).toContainText(
        "Simulated reply to “Also shrink the logo on phones”",
        reply,
      );
      await expect(field).toHaveValue("");
    });

    test("a reply arrives after a delay; Resume leaves what was cut off unknown", async ({
      page,
    }) => {
      await boot(page, "/a/local/web-claude");
      const transcript = page.getByTestId("transcript");
      const meta = page.locator(".conv-header .meta");
      await page.getByTestId("composer-input").fill("Check the footer too");
      await page.getByTestId("composer-send").click();
      await expect(transcript).toContainText("Check the footer too");
      await expect(meta).toContainText("Working");
      await expect(transcript).not.toContainText("Simulated reply");
      await expect(transcript).toContainText(
        "(Simulated reply to “Check the footer too”.)",
        reply,
      );
      await expect(meta).toContainText("Idle");
      await open(page, "web-docs");
      const card = page.getByTestId("outcome-unknown");
      await expect(card.locator("p")).toHaveText(
        "Cut off while it was working. Some of the work may be done. Resume to go on.",
      );
      if (phone)
        expect(
          await card.locator("p").evaluate((el) => {
            const line = parseFloat(getComputedStyle(el).lineHeight);
            return el.getBoundingClientRect().height <= 3 * line + 0.5;
          }),
        ).toBe(true);
      await expect(meta).toContainText("Cut off");
      await expect(page.locator("main > p.sr-only[role=status]")).toHaveText(
        "docs: Cut off",
      );
      await page.getByTestId("composer-input").fill("Carry on");
      await expect(page.getByTestId("composer-send")).toBeDisabled();
      await card.getByRole("button", { name: "Resume" }).click();
      await expect(card).toHaveCount(0);
      await expect(page.getByTestId("composer-send")).toBeEnabled();
      await expect(
        page.getByTestId("needs-you").getByTestId("agent-row"),
      ).toHaveCount(1);
      if (phone) await page.getByTestId("back-agents").click();
      await expect(row(page, "web-docs")).toContainText(
        "earlier turn's outcome stays unknown",
      );
    });

    test("box agents stay on the transcript; Local keeps Screen", async ({
      page,
    }) => {
      await boot(page, "/a/local/web-claude");
      await page.keyboard.press("Control+.");
      await expect(page.getByTestId("transcript")).toBeVisible();
      await expect(page.locator("hub-screen")).toHaveCount(0);
      await expect(page).not.toHaveURL(/view=screen/);
      expect(await screens(page)).toEqual([]);
      await boot(page, "/a/local/web-claude", "&view=screen");
      await expect(page).not.toHaveURL(/view=screen/);
      await expect(page.getByTestId("transcript")).toBeVisible();
      await expect(page.locator("hub-screen")).toHaveCount(0);
      expect(await screens(page)).toEqual([]);
      // History arriving at a Screen URL for a box agent.
      await page.evaluate(() => {
        history.pushState(
          null,
          "",
          "/a/local/web-docs?mock=1&scenario=boxes&view=screen",
        );
        dispatchEvent(new PopStateEvent("popstate"));
      });
      await expect(page.getByTestId("conversation")).toHaveAttribute(
        "data-agent",
        "local/web-docs",
      );
      await expect(page).not.toHaveURL(/view=screen/);
      await expect(page.locator("hub-screen")).toHaveCount(0);
      expect(await screens(page)).toEqual([]);
      if (phone) await page.getByTestId("back-agents").click();
      await page
        .getByTestId("machine-group")
        .locator('[data-agent="local/claude"]')
        .click();
      await page.keyboard.press("Control+.");
      await expect(page.locator("hub-screen")).toBeVisible();
      await expect(page).toHaveURL(/view=screen/);
      await expect.poll(() => screens(page)).toEqual(["local/claude"]);
    });

    test("managers come only from the agent's own box", async ({ page }) => {
      const options = async () => {
        await page.getByRole("button", { name: "More", exact: true }).click();
        const values = await page
          .getByTestId("manager-select")
          .locator("option")
          .evaluateAll((all) => all.map((o) => (o as HTMLOptionElement).value));
        await page.keyboard.press("Escape");
        return values;
      };
      await boot(page, "/a/local/api-review");
      expect(await options()).toEqual(["", "local/api-claude"]);
      await boot(page, "/a/local/claude");
      expect(await options()).toEqual([""]);
      // docs has no running driver, so it can't manage until it resumes.
      await boot(page, "/a/local/web-claude");
      expect(await options()).toEqual([""]);
      // Assigning within a box moves docs out of Needs you, still marked.
      await boot(page, "/a/local/web-docs");
      expect(await options()).toEqual(["", "local/web-claude"]);
      await page.getByRole("button", { name: "More", exact: true }).click();
      await page.getByTestId("manager-select").selectOption("local/web-claude");
      await expect(page.locator(".conv-header .meta")).toContainText(
        "managed by claude",
      );
      if (phone) await page.getByTestId("back-agents").click();
      await expect(needsRow(page, "web-docs")).toHaveCount(0);
      await expect(row(page, "web-docs")).toContainText("Managed by claude");
      if (!phone)
        await expect(row(page, "web-docs")).toHaveAttribute(
          "aria-current",
          "page",
        );
    });

    test("the selected row is the one the agent was opened from", async ({
      page,
    }) => {
      test.skip(phone, "the list sits beside the conversation on desktop");
      const current = page
        .getByTestId("agents-list")
        .locator('[aria-current="page"]');
      await boot(page);
      await row(page, "web-docs").click();
      await expect(row(page, "web-docs")).toHaveAttribute(
        "aria-current",
        "page",
      );
      await expect(needsRow(page, "web-docs")).not.toHaveAttribute(
        "aria-current",
      );
      await expect(current).toHaveCount(1);
      await needsRow(page, "web-docs").click();
      await expect(needsRow(page, "web-docs")).toHaveAttribute(
        "aria-current",
        "page",
      );
      await expect(row(page, "web-docs")).not.toHaveAttribute("aria-current");
      await expect(current).toHaveCount(1);
      // No recorded origin: the Needs you row while it shows.
      await boot(page, "/a/local/web-docs");
      await expect(needsRow(page, "web-docs")).toHaveAttribute(
        "aria-current",
        "page",
      );
      await expect(current).toHaveCount(1);
      // Alt+↑/↓ walk the groups: whichever agent opens, its group row is selected.
      await row(page, "web-claude").click();
      await page.keyboard.press("Alt+ArrowDown");
      await expect(page).not.toHaveURL(/web-claude/);
      const opened = new URL(page.url()).pathname.split("/").at(-1)!;
      await expect(row(page, opened)).toHaveAttribute("aria-current", "page");
      if (await needsRow(page, opened).count())
        await expect(needsRow(page, opened)).not.toHaveAttribute(
          "aria-current",
        );
      await expect(current).toHaveCount(1);
      // Alt+N opens the longest wait from Needs you.
      await page.keyboard.press("Alt+n");
      await expect(page).toHaveURL(/\/a\/local\/web-docs/);
      await expect(needsRow(page, "web-docs")).toHaveAttribute(
        "aria-current",
        "page",
      );
      await expect(current).toHaveCount(1);
    });

    test("Back brings back the row each history entry was opened from", async ({
      page,
    }) => {
      const current = page
        .getByTestId("agents-list")
        .locator('[aria-current="page"]');
      if (!phone) {
        await boot(page);
        await row(page, "web-docs").click();
        await needsRow(page, "web-docs").click();
        await expect(needsRow(page, "web-docs")).toHaveAttribute(
          "aria-current",
          "page",
        );
        await page.goBack();
        await expect(row(page, "web-docs")).toHaveAttribute(
          "aria-current",
          "page",
        );
        await expect(current).toHaveCount(1);
        await page.goBack();
        await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
        await expect(row(page, "web-docs")).toBeFocused();
        return;
      }
      await boot(page);
      await needsRow(page, "web-docs").click();
      await page.getByTestId("back-agents").click();
      await expect(needsRow(page, "web-docs")).toBeFocused();
      await row(page, "web-claude").click();
      await page.goBack();
      await page.goBack();
      await expect(page.getByTestId("conversation")).toHaveAttribute(
        "data-agent",
        "local/web-docs",
      );
      await page.getByTestId("back-agents").click();
      await expect(needsRow(page, "web-docs")).toBeFocused();
    });

    test("Back returns to the group row when the entry was opened from it", async ({
      page,
    }) => {
      test.skip(!phone, "app Back is the phone's way back");
      // Both rows of web-docs are on screen: the group row is not the fallback.
      await boot(page);
      await expect(needsRow(page, "web-docs")).toBeVisible();
      await row(page, "web-docs").click();
      await page.getByTestId("back-agents").click();
      await expect(row(page, "web-docs")).toBeFocused();
      await row(page, "web-claude").click();
      await page.goBack();
      await page.goBack();
      await expect(page.getByTestId("conversation")).toHaveAttribute(
        "data-agent",
        "local/web-docs",
      );
      await page.getByTestId("back-agents").click();
      await expect(row(page, "web-docs")).toBeFocused();
    });

    test("with no recorded origin, Back focuses the Needs you row", async ({
      page,
    }) => {
      await boot(page, "/a/local/web-docs");
      await expect(needsRow(page, "web-docs")).toHaveAttribute(
        "aria-current",
        "page",
      );
      await expect(row(page, "web-docs")).not.toHaveAttribute("aria-current");
      if (!phone) return;
      await page.getByTestId("back-agents").click();
      await expect(needsRow(page, "web-docs")).toBeFocused();
    });

    test("More's close button sits on the first line's middle; box agents get no hold switch", async ({
      page,
    }) => {
      await boot(page, "/a/local/api-claude");
      await page.getByRole("button", { name: "More", exact: true }).click();
      await expect(page.getByTestId("hold-switch")).toHaveCount(0);
      const close = page.getByRole("button", { name: "Close dialog" });
      // At a desk it's a menu, which has none.
      if (!phone) return void (await expect(close).toBeHidden());
      const middle = async (locator: ReturnType<Page["locator"]>) => {
        const r = (await locator.first().boundingBox())!;
        return r.y + r.height / 2;
      };
      expect(
        Math.abs(
          (await middle(close)) -
            // The agent's name and Rename stand above the prompts.
            (await middle(page.locator(".sheet-name .btn"))),
        ),
      ).toBeLessThanOrEqual(2);
      expect(
        Math.abs(
          (await middle(close)) -
            (await middle(page.locator(".sheet-name bdi"))),
        ),
      ).toBeLessThanOrEqual(2);
    });

    test("Back after a reload still finds the visible need", async ({
      page,
    }) => {
      test.skip(!phone, "app Back is the phone's way back after a reload");
      await boot(page);
      await page.getByTestId("box-group").first().locator("h2 button").click();
      await needsRow(page, "api-claude").click();
      await page.reload();
      await expect(page.getByTestId("app-ready")).toBeVisible();
      await page.getByTestId("back-agents").click();
      await expect(needsRow(page, "api-claude")).toBeFocused();
    });

    test("Reset in one tab reloads the others before they can save", async ({
      page,
    }) => {
      await boot(page, "/a/local/web-claude");
      await page.getByTestId("composer-input").fill("Old draft");
      await page.waitForTimeout(500);
      const other = await page.context().newPage();
      await other.setViewportSize({ width: size.width, height: size.height });
      await other.goto("/a/local/web-claude?mock=1&scenario=boxes");
      await expect(other.getByTestId("composer-input")).toHaveValue(
        "Old draft",
      );
      await page
        .getByTestId("preview-banner")
        .getByRole("button", { name: "Reset" })
        .click();
      await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
      await expect(other.getByTestId("composer-input")).toHaveValue("");
      await open(other, "api-claude");
      await other.getByTestId("composer-input").fill("New text");
      await other.waitForTimeout(500);
      await page.reload();
      await open(page, "web-claude");
      await expect(page.getByTestId("composer-input")).toHaveValue("");
      await other.close();
    });

    test("an edit in progress in another tab can't undo Reset", async ({
      page,
    }) => {
      await boot(page, "/a/local/web-claude");
      await page.getByTestId("composer-input").fill("Old draft");
      await page.waitForTimeout(500);
      // B is opened by A, so B can reach A's page through window.opener.
      const [other] = await Promise.all([
        page.waitForEvent("popup"),
        page.evaluate(() => {
          window.open("/a/local/api-claude?mock=1&scenario=boxes");
        }),
      ]);
      await expect(other.getByTestId("composer-input")).toBeVisible();
      // A's Reset starts inside B's input event, before B's own handler
      // saves its old drafts: the two always overlap.
      await other.evaluate(() => {
        const input = document.querySelector('[data-testid="composer-input"]');
        input?.addEventListener(
          "input",
          () => {
            const opener = window.opener as Window;
            const reset = Array.from(
              opener.document.querySelectorAll<HTMLButtonElement>(
                '[data-testid="preview-banner"] button',
              ),
            ).find((button) => button.textContent?.trim() === "Reset");
            reset?.click();
          },
          { capture: true, once: true },
        );
      });
      await other.getByTestId("composer-input").fill("x");
      await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
      await expect(page.getByTestId("app-ready")).toBeVisible();
      await page.reload();
      await open(page, "web-claude");
      await expect(page.getByTestId("composer-input")).toHaveValue("");
      await other.close();
    });

    test("health is simulated; stale box work is dated", async ({ page }) => {
      await boot(page, "/a/local/data-etl");
      if (phone) await page.getByTestId("back-agents").click();
      const health = page.locator(".health").first();
      await expect(health).toHaveText("Simulated");
      await health.click();
      await expect(page.getByTestId("simulated-health")).toContainText(
        "no hub connection",
      );
      await expect(page.getByText("Connected to the hub")).toHaveCount(0);
      await page.getByRole("button", { name: "Close dialog" }).click();
      if (phone) await row(page, "data-etl").click();
      const meta = page.locator(".conv-header .meta");
      await expect(meta).toContainText("Working · as of");
      await expect(meta.locator("hub-age")).toHaveCount(0);
      const working = page.locator(".working-row");
      await expect(working).toContainText("Working · as of");
      await expect(working.locator("hub-age")).toHaveCount(0);
      await expect(page.getByTestId("stop")).toHaveCount(0);
    });

    test("the preview makes no hub connections", async ({ page }) => {
      const requests: string[] = [];
      const sockets: string[] = [];
      page.on("request", (request) =>
        requests.push(`${request.method()} ${request.url()}`),
      );
      page.on("websocket", (socket) => sockets.push(socket.url()));
      await boot(page, "/a/local/web-claude");
      await expect(page.getByTestId("preview-banner")).toHaveText(
        /Preview · simulated boxes\s*Reset/,
      );
      await page.getByTestId("composer-input").fill("Ping");
      await page.getByTestId("composer-send").click();
      await expect(page.getByTestId("transcript")).toContainText(
        "Simulated reply",
        reply,
      );
      const origin = new URL(page.url()).origin;
      expect(sockets).toEqual([]);
      // Only the app's own files: no API, WebSocket or other origin.
      expect(
        requests.filter((request) => {
          const [method, url] = request.split(" ");
          const { origin: from, pathname } = new URL(url!);
          return (
            method !== "GET" || from !== origin || pathname.startsWith("/v1/")
          );
        }),
      ).toEqual([]);
      expect(
        await page.evaluate(
          async () => (await navigator.serviceWorker.getRegistrations()).length,
        ),
      ).toBe(0);
    });

    test("the scenario and drafts survive reload; Reset clears them", async ({
      page,
    }) => {
      await boot(page);
      await open(page, "web-claude");
      await page.getByTestId("composer-input").fill("Keep me");
      await page.reload();
      await expect(page).toHaveURL(
        /\/a\/local\/web-claude\?mock=1&scenario=boxes$/,
      );
      await expect(page.getByTestId("preview-banner")).toBeVisible();
      await expect(page.getByTestId("composer-input")).toHaveValue("Keep me");
      await expect(page.locator(".conv-header .where")).toContainText(
        "Box web",
      );
      await page
        .getByTestId("preview-banner")
        .getByRole("button", { name: "Reset" })
        .click();
      await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
      await expect(page.getByTestId("box-group")).toHaveCount(5);
      await open(page, "web-claude");
      await expect(page.getByTestId("composer-input")).toHaveValue("");
      await page.goto("/?mock=1");
      await expect(page.getByTestId("app-ready")).toBeVisible();
      await expect(page.getByTestId("preview-banner")).toHaveCount(0);
      await expect(page.getByTestId("box-group")).toHaveCount(0);
      await expect(page.getByTestId("machine-group")).toHaveCount(3);
    });
  });

/** Records every IndexedDB open or delete and Web Storage call from now on. */
async function watchStorage(page: Page) {
  const touched: string[] = [];
  await page.exposeFunction("reportStorage", (use: string) => {
    touched.push(use);
  });
  await page.addInitScript(() => {
    const report = (use: string) =>
      void (
        window as unknown as { reportStorage(u: string): void }
      ).reportStorage(use);
    const open = IDBFactory.prototype.open,
      remove = IDBFactory.prototype.deleteDatabase;
    IDBFactory.prototype.open = function (name: string, version?: number) {
      report(`open ${name}`);
      return open.call(this, name, version);
    };
    IDBFactory.prototype.deleteDatabase = function (name: string) {
      report(`delete ${name}`);
      return remove.call(this, name);
    };
    for (const method of ["getItem", "setItem", "removeItem"] as const) {
      const original = Storage.prototype[method] as (...a: string[]) => unknown;
      Storage.prototype[method] = function (this: Storage, ...args: string[]) {
        report(`${method} ${args[0]}`);
        return original.apply(this, args);
      } as never;
    }
  });
  return touched;
}
/** Seeds the app's normal Lit records, push hand-off and draft journal. */
async function seedNormal(page: Page, url: string) {
  await page.evaluate(async (url) => {
    const seed = (
      name: string,
      version: number,
      rows: [string, string, unknown][],
    ) =>
      new Promise<void>((resolve, reject) => {
        const request = indexedDB.open(name, version);
        request.onupgradeneeded = () => {
          for (const store of new Set(rows.map(([store]) => store)))
            if (!request.result.objectStoreNames.contains(store))
              request.result.createObjectStore(store);
        };
        request.onerror = () => reject(request.error);
        request.onsuccess = () => {
          const stores = [...new Set(rows.map(([store]) => store))];
          const tx = request.result.transaction(stores, "readwrite");
          for (const [store, key, value] of rows)
            tx.objectStore(store).put(value, key);
          tx.oncomplete = () => {
            request.result.close();
            resolve();
          };
        };
      });
    await seed("hub-lit-v1", 1, [["data", "drafts", { "local/x": "normal" }]]);
    await seed("hub-client", 2, [
      ["push-open", location.origin + url, { t: "push.open", url }],
    ]);
    localStorage.setItem("hub-lit-draft-recovery", '{"local/x":"normal"}');
  }, url);
}
const normal = (touched: string[]) =>
  touched.filter((use) =>
    /hub-lit-v1|hub-client|hub-lit-draft-recovery/.test(use),
  );

test("the preview never touches the app's own storage", async ({ page }) => {
  await page.goto("/icon.svg");
  await seedNormal(page, "/a/local/web-claude?mock=1&scenario=boxes");
  const touched = await watchStorage(page);
  await boot(page, "/a/local/web-claude");
  // A push hand-off message for this very page must not open the push store.
  await page.evaluate(() =>
    navigator.serviceWorker.dispatchEvent(
      new MessageEvent("message", {
        data: { t: "push.open", url: location.href },
      }),
    ),
  );
  await page.getByTestId("composer-input").fill("Preview draft");
  await page.reload();
  await expect(page.getByTestId("composer-input")).toHaveValue("Preview draft");
  await page
    .getByTestId("preview-banner")
    .getByRole("button", { name: "Reset" })
    .click();
  await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
  await expect(page.getByTestId("box-group")).toHaveCount(5);
  expect(touched).toContain("open hub-lit-preview");
  expect(touched).toContain("delete hub-lit-preview");
  expect(normal(touched)).toEqual([]);
});

test("without the preview server's opt-in, the boxes URL starts nothing", async ({
  page,
}) => {
  // An ordinary mock session leaves a send held in the app's normal outbox.
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await page.getByTestId("composer-input").fill("Held while offline");
  await page.getByTestId("composer-send").click();
  const outbox = () =>
    page.evaluate(
      () =>
        new Promise<string[]>((resolve) => {
          const request = indexedDB.open("hub-lit-v1");
          request.onsuccess = () => {
            const get = request.result
              .transaction("data")
              .objectStore("data")
              .get("pending");
            get.onsuccess = () => {
              request.result.close();
              resolve(
                ((get.result ?? []) as { state: string }[]).map((p) => p.state),
              );
            };
          };
        }),
    );
  await expect.poll(outbox).toEqual(["held"]);
  await page.goto("/icon.svg");
  await seedNormal(page, "/?mock=1&scenario=boxes");
  const touched = await watchStorage(page);
  await page.route(/\/(\?|a\/)/, async (route) => {
    const response = await route.fetch();
    const body = (await response.text()).replace(
      /<meta name="noclip-preview"[^>]*>/,
      "",
    );
    await route.fulfill({ response, body });
  });
  const sockets: string[] = [];
  page.on("websocket", (socket) => sockets.push(socket.url()));
  for (const path of ["/", "/a/local/claude"]) {
    await page.goto(`${path}?mock=1&scenario=boxes`);
    await expect(
      page.getByRole("heading", {
        name: "Open this preview on its preview server",
      }),
    ).toBeVisible();
    await page.reload();
    await expect(
      page.getByRole("heading", {
        name: "Open this preview on its preview server",
      }),
    ).toBeVisible();
    await page.waitForTimeout(300);
  }
  await expect(page.locator("hub-app")).toHaveCount(0);
  expect(touched).toEqual([]);
  expect(sockets).toEqual([]);
  await page.goto("/icon.svg");
  expect(await outbox()).toEqual(["held"]);
});

test("plain mock Back and announcements stay as they were", async ({
  page,
}) => {
  await page.goto("/a/devbox/question?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator("main > p.sr-only[role=status]")).toHaveText(
    "question: Needs you",
  );
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByTestId("back-agents").click();
  await expect(page.getByTestId("machine-group").first()).toBeVisible();
  await page.waitForTimeout(300);
  expect(await page.evaluate(() => document.activeElement?.tagName)).toBe(
    "BODY",
  );
});

test("Reset survives unavailable and blocked storage", async ({ page }) => {
  await boot(page, "/a/local/web-claude");
  await page.getByTestId("composer-input").fill("Keep me");
  const other = await page.context().newPage();
  await other.goto("/icon.svg");
  await other.evaluate(
    () =>
      new Promise((resolve) => {
        const request = indexedDB.open("hub-lit-preview");
        request.onsuccess = () => {
          (window as unknown as { held: IDBDatabase }).held = request.result;
          resolve(null);
        };
      }),
  );
  const reset = page
    .getByTestId("preview-banner")
    .getByRole("button", { name: "Reset" });
  await reset.click();
  await expect(page.getByRole("alert")).toContainText(
    "Reset couldn't clear this preview's saved data",
  );
  await expect(page.getByTestId("composer-input")).toHaveValue("Keep me");
  await expect(page.getByTestId("composer-input")).toBeEditable();
  await other.close();
  await reset.click();
  await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
  await expect(page.getByTestId("box-group")).toHaveCount(5);

  await page.addInitScript(() =>
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      get() {
        throw new DOMException("Storage is off", "SecurityError");
      },
    }),
  );
  await boot(page, "/a/local/web-claude");
  await page.getByTestId("composer-input").fill("No journal");
  await reset.click();
  await expect(page).toHaveURL(/\/\?mock=1&scenario=boxes$/);
  await expect(page.getByTestId("box-group")).toHaveCount(5);
});

/** A running box, and an idle agent in it, as a delta would send them. */
const boxed = (id: string, box: object = {}, agent: object = {}) => ({
  box: { box: id, label: id, harnesses: ["claude"], phase: "running", ...box },
  agent: {
    m: `box:${id}`,
    term: `a-${id}`,
    box: { box: id, agent: `a-${id}` },
    kind: "claude",
    name: `in ${id}`,
    status: "idle",
    completionSeq: 0,
    queued: 0,
    stale: false,
    ...agent,
  },
});

test("values the app doesn't know leave the list and the terminals drawn", async ({
  page,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const terminals = page.getByTestId("machine-group").getByTestId("agent-row");
  await expect(terminals.first()).toBeVisible();
  const before = await terminals.count();
  const machine = (await page
    .getByTestId("machine-group")
    .first()
    .getAttribute("data-machine"))!;
  // Every field the hub fills from a list of names, each with a name a newer hub might add.
  const agent = {
    kind: "new-kind",
    agyMode: "new-mode",
    status: "new-status",
    outcome: "new-outcome",
    driver: { state: "new-state", run: "j-1", reason: "new-reason" },
    conv: { key: "new-kind/1", liveness: "new-liveness" },
    line2: { text: "Last words", src: "new-source" },
    chat: { state: "new-chat", reason: "new-chat-reason", idleWake: false },
  };
  const unknown = [
    boxed("b-phase", { phase: "new-phase" }, agent),
    boxed("b-reason", { reason: "new-reason" }, agent),
    boxed("b-stopped", { phase: "stopped", reason: "new-reason" }, agent),
    boxed("b-router", { router: "new-router" }, agent),
    boxed(
      "b-both",
      { phase: "new-phase", reason: "new-reason", harnesses: ["new-harness"] },
      agent,
    ),
    boxed("b-check", { phase: "new-phase", reason: "check_failed" }, agent),
  ];
  const empty = boxed("b-empty", { phase: "new-phase" }).box;
  // An agent of a box the hub didn't list, and a terminal's agent.
  const others = [
    boxed("b-gone", {}, agent).agent,
    {
      ...agent,
      m: machine,
      term: "new-terminal",
      name: "new terminal",
      completionSeq: 0,
      queued: 0,
      stale: false,
    },
  ];
  await page.evaluate(
    ([agents, boxes]) => window.__mockHub!.upsert(agents!, boxes!),
    [
      [...unknown.map((u) => u.agent), ...others],
      [...unknown.map((u) => u.box), empty],
    ],
  );
  const groups = page.getByTestId("box-group");
  await expect(groups.locator(".note--box")).toHaveText([
    "Unknown",
    "",
    "Stopped",
    "Recovering",
    "Unknown",
    "Unknown",
    "Unknown",
  ]);
  // Only a reason the app knows adds a sentence; an unknown phase claims nothing about agents.
  await expect(groups.locator(".box-notice")).toHaveText([
    "Couldn't check this box.",
  ]);
  await expect(groups.getByTestId("agent-row")).toHaveCount(6);
  await expect(terminals).toHaveCount(before + 1);
  await expect(
    page.locator(`[data-agent="${machine}/new-terminal"] .row-state`),
  ).toHaveText("Unknown");
  await groups.first().getByTestId("agent-row").click();
  await expect(page.locator(".conv-header .status")).toHaveText("Unknown");
  await expect(page.locator(".conv-header .where")).toContainText(
    "Box b-phase (Unknown)",
  );
  await expect(page.locator("body")).not.toContainText("undefined", {
    useInnerText: true,
  });
  expect(errors).toEqual([]);
});

// app-boxes-states-ux.md: orange is for a box that waits for the user, and an unfinished turn in a
// box the user stopped doesn't.
test("only a box that waits is orange, and a stopped box's agents aren't in Needs you", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const needs = page.getByTestId("needs-you").getByTestId("agent-row");
  await expect(needs.first()).toBeVisible();
  const before = await needs.count();
  const unfinished = { status: "unknown", outcome: "unknown" };
  const states: [object, string, boolean, boolean][] = [
    // The box, its word, whether that is orange, and whether its agent waits.
    [{ phase: "stopping" }, "Stopping…", false, false],
    [{ phase: "stopped" }, "Stopped", false, false],
    [{ phase: "starting" }, "Starting…", false, false],
    [{}, "", false, true],
    [{ phase: "stopped", reason: "exited" }, "Failed", true, true],
    [{ phase: "stopped", reason: "start_failed" }, "Failed", true, true],
    [{ phase: "creating", reason: "incomplete" }, "Setup failed", false, true],
    [
      { phase: "stopped", reason: "pending_install" },
      "Not installed",
      true,
      true,
    ],
    [{ reason: "settings_changed" }, "Needs a restart", true, true],
    [
      { router: "recovering", reason: "stalled" },
      "Needs a restart",
      true,
      true,
    ],
    [
      { phase: "starting", reason: "start_unconfirmed" },
      "Not confirmed",
      true,
      false,
    ],
    [{ phase: "stopped", reason: "unit_active" }, "Still running", true, true],
    [{ router: "recovering", reason: "closed" }, "Closed", true, true],
  ];
  const boxes = states.map(([box], i) => boxed(`b-${i}`, box, unfinished));
  const send = (sent: typeof boxes) =>
    page.evaluate(
      ([agents, sent]) => window.__mockHub!.upsert(agents!, sent!),
      [sent.map((b) => b.agent), sent.map((b) => b.box)],
    );
  await send(boxes);
  const groups = page.getByTestId("box-group");
  await expect(groups).toHaveCount(states.length);
  // Every agent is in its box's group, whether or not it waits.
  await expect(groups.getByTestId("agent-row")).toHaveCount(states.length);
  const orange = await page
    .locator(".group-h--attention")
    .evaluate((e) => getComputedStyle(e).color);
  for (const [i, [, word, waits, inNeeds]] of states.entries()) {
    const note = groups.nth(i).locator(".note--box");
    await expect(note).toHaveText(word);
    const color = await note.evaluate((e) => getComputedStyle(e).color);
    expect(color === orange, `${word} colour`).toBe(waits);
    await expect(
      page
        .getByTestId("needs-you")
        .locator(`[data-agent="box:b-${i}/a-b-${i}"]`),
    ).toHaveCount(inNeeds ? 1 : 0);
    // The agent's own words are orange only while it waits.
    const state = groups.nth(i).locator(".row-state");
    await expect(state).toContainText("Cut off");
    const tone = await state.evaluate((e) => getComputedStyle(e).color);
    const stopped = [
      "Stopping…",
      "Stopped",
      "Starting…",
      "Not confirmed",
    ].includes(word);
    expect(tone === orange, `${word} agent colour`).toBe(!stopped);
  }
  const waiting = before + states.filter((s) => s[3]).length;
  await expect(needs).toHaveCount(waiting);
  // The screen reader's count, on a screen with no agent open. The desktop's empty pane says it
  // too.
  await expect(page.locator("p.sr-only[role=status]")).toHaveText(
    `${waiting} agents need you`,
  );
  // A stopped box that then exits by itself: now its agent waits.
  await send([
    boxed("b-1", { phase: "stopped", reason: "exited" }, unfinished),
  ]);
  await expect(needs).toHaveCount(waiting + 1);
});

test("a long folder never cuts a short box name", async ({ page }) => {
  const short = boxed(
    "b-short",
    { label: "sandbox", router: "restart" },
    { cwd: `~/src/${"deep/".repeat(20)}` },
  );
  for (const width of [360, 390, 430]) {
    await page.setViewportSize({ width, height: 844 });
    await page.goto("/?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(
      ([agents, sent]) => window.__mockHub!.upsert(agents!, sent!),
      [[short.agent], [short.box]],
    );
    await page.getByTestId("box-group").getByTestId("agent-row").click();
    const name = page.locator(".conv-header .where-label");
    await expect(name).toHaveText("· Box sandbox");
    expect(
      await name.evaluate((e) => e.scrollWidth <= e.clientWidth),
      `${width}`,
    ).toBe(true);
  }
});

// The hub allows a label of 64 characters (api.md §2.9).
test("a long box label is cut, and the box's state never is", async ({
  page,
}) => {
  const labels = [
    "payments service move to the new ledger 2026",
    "x".repeat(64),
  ];
  const boxes = labels.map((label, i) =>
    boxed(
      `b-long-${i}`,
      { label, router: "restart" },
      { cwd: "~/src/payments/ledger-migration" },
    ),
  );
  // Whole inside the line that holds it. The header's parts have a parent with no box of its own.
  const whole = (e: Element) => {
    const own = e.getBoundingClientRect(),
      around = e.closest(".meta, button")!.getBoundingClientRect();
    return (
      e.scrollWidth <= e.clientWidth &&
      own.width > 0 &&
      own.right <= around.right + 0.5
    );
  };
  const cut = (e: Element) =>
    e.scrollWidth > e.clientWidth &&
    getComputedStyle(e).textOverflow === "ellipsis";
  for (const width of [320, 390, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    await page.goto("/?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(
      ([agents, sent]) => window.__mockHub!.upsert(agents!, sent!),
      [boxes.map((b) => b.agent), boxes.map((b) => b.box)],
    );
    const groups = page.getByTestId("box-group");
    for (const i of [0, 1]) {
      const note = groups.nth(i).locator(".note--box");
      await expect(note).toHaveText("Needs a restart");
      expect(await note.evaluate(whole), `${width} heading ${i}`).toBe(true);
      // The desktop's list is as narrow as a phone's.
      expect(
        await groups.nth(i).locator(".box-name").evaluate(cut),
        `${width} name ${i}`,
      ).toBe(true);
    }
    await groups.nth(1).getByTestId("agent-row").click();
    const state = page.locator(".conv-header .where--box > span").nth(1);
    await expect(state).toHaveText("(Needs a restart)");
    expect(await state.evaluate(whole), `${width} header`).toBe(true);
    // The preview's kind of box agent: the composer's line says why it can't be sent to.
    await page.evaluate(
      ([agent]) => window.__mockHub!.upsert([agent!], []),
      [
        {
          ...boxes[1]!.agent,
          m: "local",
          term: "a-typed",
          box: { box: "b-long-1", agent: "a-typed" },
          name: "typed",
          conv: { key: "claude/typed", liveness: "live" },
        },
      ],
    );
    const back = page.getByTestId("back-agents");
    if (await back.isVisible()) await back.click();
    await page.locator('.box-group [data-agent="local/a-typed"]').click();
    const hint = page.locator("#composer-hint");
    await expect(hint).toHaveText(
      `Can't send yet: box ${labels[1]} · Needs a restart`,
    );
    expect(
      await hint.evaluate((e) => e.scrollWidth <= e.clientWidth),
      `${width} hint`,
    ).toBe(true);
  }
});

// app-boxes-buttons-ux.md §1: Start and Stop.
test("Start shows a spinner until the hub says more, and never asks", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-stopped");
  const group = page.getByTestId("box-group");
  const start = group.getByRole("button", { name: "Start", exact: true });
  await expect(start).toBeVisible();
  const height = (await start.boundingBox())!.height;
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await start.click();
  const wait = group.locator(".box-wait");
  await expect(wait).toHaveText("Starting…");
  await expect(start).toHaveCount(0);
  // It takes the button's place, so nothing below moves.
  expect((await wait.boundingBox())!.height).toBe(height);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(group.locator(".box-notice")).toHaveText("No agents.");
  await expect(group.locator(".note--box")).toHaveText("");
  await expect(group.locator(".box-act")).toHaveCount(0);
});

test("Stop is in the box's sheet, which a double tap leaves open", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-agent-working");
  const group = page.getByTestId("box-group");
  const dialog = page.getByRole("dialog", { name: "Box agent-working" });
  await expect(group.getByTestId("agent-row")).toBeVisible();
  // A double click on ⋯: the second press lands behind the sheet, and does nothing.
  await page
    .getByRole("button", { name: "Box agent-working actions" })
    .dblclick();
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText(
    "1 agent with unfinished work. It may be lost; files stay.",
  );
  await expect(group.locator(".note--box")).toHaveText("");
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await dialog.getByRole("button", { name: "Stop box" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(group.locator(".note--box")).toHaveText("Stopping…");
  await expect(group.locator("button.box-more, .box-act")).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(group.locator(".note--box")).toHaveText("Stopped");
  await expect(
    group.getByRole("button", { name: "Start", exact: true }),
  ).toBeVisible();
  // The user stopped it: it reads so, and it isn't in Needs you.
  await expect(group.getByTestId("agent-row")).toContainText("Stopped");
  await expect(group.getByTestId("agent-row")).not.toContainText("unknown");
  await expect(
    page.getByTestId("needs-you").getByTestId("agent-row"),
  ).not.toContainText(["a-scenario"]);
});

test("a box's sheet says what stays, and a key closes it once", async ({
  page,
}) => {
  const dialog = page.getByRole("dialog");
  const more = (label: string) =>
    page.getByRole("button", { name: `Box ${label} actions` });
  for (const [state, says] of [
    ["running", "No agents running. Files stay."],
    ["starting", "Files stay."],
  ] as const) {
    await page.goto(`/?mock=1&scenario=box-${state}`);
    await more(state).click();
    await expect(dialog.locator("p")).toHaveText([says]);
  }
  await page.goto("/?mock=1&scenario=box-stopped");
  // A click on the sheet's text takes the focus out of it. Escape still closes it.
  await more("stopped").click();
  await page.waitForTimeout(650);
  const title = dialog.getByRole("heading");
  await title.click();
  const start = dialog.getByRole("button", { name: "Start", exact: true });
  const gap =
    (await start.boundingBox())!.y -
    (await title.boundingBox())!.y -
    (await title.boundingBox())!.height;
  expect(gap).toBeGreaterThanOrEqual(8);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await more("stopped").focus();
  await page.keyboard.down("Enter");
  await page.keyboard.down("Enter"); // the held key repeats
  await page.keyboard.down("Enter");
  await page.keyboard.up("Enter");
  await expect(dialog).toBeVisible();
});

test("a Stop works while Check again waits, and leaves the focus on the box", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-check-failed");
  const group = page.getByTestId("box-group");
  const check = group.getByRole("button", { name: "Check again" });
  await expect(check).toBeVisible();
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await check.click();
  await expect(group.locator(".box-wait")).toHaveText("Checking…");
  await page.getByRole("button", { name: "Box check-failed actions" }).focus();
  await page.keyboard.press("Enter");
  const stop = page
    .getByRole("dialog")
    .getByRole("button", { name: "Stop box" });
  await expect(stop).toBeEnabled();
  await stop.focus();
  await page.keyboard.press("Enter");
  await expect(group.locator(".note--box")).toHaveText("Stopping…");
  await expect(
    group.getByRole("button", { name: /check-failed/ }),
  ).toBeFocused();
});

test("a Start the hub can't set up says so under the box", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-stopped");
  const group = page.getByTestId("box-group");
  const start = group.getByRole("button", { name: "Start", exact: true });
  await expect(start).toBeVisible();
  await page.evaluate(() => window.__mockHub!.failNextBox("setup"));
  await start.click();
  // The mock's message is its code.
  await expect(group.locator(".box-notice")).toHaveText(
    "Couldn't start. The hub's log says why.",
  );
  await expect(start).toBeEnabled();
});

test("offline, a box's buttons wait for a connection", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-stopped");
  const group = page.getByTestId("box-group");
  const start = group.getByRole("button", { name: "Start", exact: true });
  await expect(start).toBeEnabled();
  const colour = () => start.evaluate((e) => getComputedStyle(e).color);
  const enabled = await colour();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(start).toBeDisabled();
  // It looks disabled too.
  expect(await colour()).not.toBe(enabled);
  await page.getByRole("button", { name: "Box stopped actions" }).click();
  const dialog = page.getByRole("dialog", { name: "Box stopped" });
  await expect(dialog).toContainText("Needs a live connection");
  const inSheet = dialog.getByRole("button", { name: "Start", exact: true });
  await expect(inSheet).toBeDisabled();
  expect(await inSheet.evaluate((e) => getComputedStyle(e).color)).not.toBe(
    enabled,
  );
});

test("Check again sends a start, and a box's sheet closes when the box changes", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-check-failed");
  const group = page.getByTestId("box-group");
  const check = group.getByRole("button", { name: "Check again" });
  const dialog = page.getByRole("dialog", { name: "Box check-failed" });
  await page.getByRole("button", { name: "Box check-failed actions" }).click();
  await expect(dialog).toContainText("Couldn't check this box.");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await page.getByRole("button", { name: "Box check-failed actions" }).click();
  await expect(dialog).toBeVisible();
  // Start and Stop never swap in place.
  await page.evaluate(() =>
    window.__mockHub!.upsert(
      [],
      [
        {
          box: "b-scenario",
          label: "check-failed",
          harnesses: ["claude"],
          phase: "stopped",
        },
      ],
    ),
  );
  await expect(dialog).toHaveCount(0);
  await page.goto("/?mock=1&scenario=box-check-failed");
  await check.click();
  await expect(check).toHaveCount(0);
  await expect(group.locator(".box-notice")).not.toContainText([
    "Couldn't check",
  ]);
});

// A hub's box agents have the address `box:<box>`, which takes no terminal message (api.md §2.9).
test("an agent at a box's address offers no terminal Stop or Resume", async ({
  page,
}) => {
  const open = async (scenario: string) => {
    await page.goto(`/a/box:b-scenario/a-scenario?mock=1&scenario=${scenario}`);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.getByTestId("composer-input").fill("Go on");
  };
  const send = page.getByTestId("composer-send");
  const sends = () =>
    page.evaluate(() =>
      window.__mockHub!.inspect().sends.map((s) => s.request.m),
    );

  // While a Resume is under way the outcome is still unknown, and the card shows.
  await open("box-agent-resuming");
  await expect(page.getByTestId("outcome-unknown")).toBeVisible();
  // Its status is unknown, and a box agent has no terminal to type into.
  await expect(page.getByTestId("composer-input")).toHaveAttribute(
    "placeholder",
    "Message the agent…",
  );
  // It takes a message, as any starting agent does, and asks for no second Resume.
  await expect(send).toHaveAttribute("title", "Queue (Enter)");
  await expect(page.getByRole("button", { name: "Resume" })).toHaveCount(0);
  await expect(send).toBeEnabled();
  await expect(page.locator("#composer-hint")).toHaveText(
    "goes in when the agent is ready",
  );

  await open("box-agent-working");
  await expect(page.locator(".working-row")).toBeVisible();
  await expect(page.getByTestId("stop")).toHaveCount(0);
  // What it sends names the box, never a terminal.
  await send.click();
  await expect(page.getByTestId("pending-message")).toContainText("Go on");
  // The row stands before the post: the message is saved first.
  await expect.poll(sends).toEqual(["box:b-scenario"]);
});

// One status for each box, with the contract's sentence where there is a reason (api.md §2.9).
test("a box's heading and notice say what the hub reported", async ({
  page,
}) => {
  const group = page.getByTestId("box-group");
  const open = async (scenario: string) => {
    await page.goto(`/?mock=1&scenario=box-${scenario}`);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await expect(group).toHaveCount(1);
  };
  for (const [scenario, note, under] of [
    ["running", "", "No agents."],
    ["preparing", "Preparing…", ""],
    ["starting", "Starting…", ""],
    ["stopped", "Stopped", ""],
    ["recovering", "Recovering", ""],
    ["restart", "Needs a restart", ""],
    // With Stop… under the heading, "No agents." is left out.
    ["settings-changed", "Needs a restart", ""],
    ["incomplete", "Setup failed", "It can't start. Create a new box."],
    ["pending", "Not installed", ""],
    ["failed", "Failed", "Didn't start. The hub's log says why."],
    [
      "stop-unconfirmed",
      "Not confirmed",
      "Can't confirm that the box has stopped.",
    ],
    ["check-failed", "Recovering", "Couldn't check this box."],
  ] as const) {
    await open(scenario);
    await expect(group.locator(".note--box")).toHaveText(note);
    const notice = group.locator(".box-notice");
    if (under) await expect(notice).toHaveText(under);
    else await expect(notice).toHaveCount(0);
  }
  // A long sentence wraps inside a narrow phone.
  await page.setViewportSize({ width: 320, height: 640 });
  await open("unit-active");
  await page.getByRole("button", { name: "Box unit-active actions" }).click();
  const why = page
    .getByRole("dialog")
    .getByText("A process noclip didn't expect is running.");
  await expect(why).toBeVisible();
  expect(await why.evaluate((e) => e.scrollWidth <= e.clientWidth)).toBe(true);
});

test("boxes off is one quiet line, and only for a hub with recorded boxes", async ({
  page,
}) => {
  const line = page.getByTestId("boxes-off");
  const group = page.getByTestId("box-group");
  await page.goto("/?mock=1&scenario=box-off-recorded");
  await expect(line).toHaveText(
    'Boxes are off: boxes need the hub to listen on a unix: socket, not "127.0.0.1:8787"',
  );
  // Recorded as running: the hub can't check it, so the app claims nothing about it.
  const running = group.filter({ hasText: "api" });
  await expect(running.locator(".note--box")).toHaveText("Not checked");
  // The line at the end says why, and no box offers anything.
  await expect(running.locator(".box-notice")).toHaveCount(0);
  await expect(group.locator(".box-act, button.box-more")).toHaveCount(0);
  await expect(group.filter({ hasText: "web" })).toContainText(
    "Can't confirm whether the box started.",
  );
  await expect(page.getByText("No agents")).toHaveCount(0);

  await page.goto("/?mock=1&scenario=box-off");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("agent-row").first()).toBeVisible();
  await expect(line).toHaveCount(0);
  await expect(group).toHaveCount(0);
});

test("joining a message partway says so without opening anything", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.locator("[data-event-id]").first()).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.appendChatEvents([
      {
        id: "900000:0",
        kind: "notice",
        code: "joined-late",
        text: "",
      },
    ]),
  );
  const row = page.locator('[data-event-id="900000:0"]');
  await expect(row).toHaveText(
    "Reconnected partway through this message. The rest shows when it's finished.",
  );
  await expect(row.locator("details")).toHaveCount(0);
});

test("an agent at a box's address is offered no manager and takes files", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByRole("button", { name: "More" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await expect(page.getByTestId("manager-select")).toHaveCount(0);
  await expect(page.locator(".sheet-none")).toHaveText("No prompts yet.");
  await page.getByRole("button", { name: "Close dialog" }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);

  const dataTransfer = await page.evaluateHandle(() => {
    const transfer = new DataTransfer();
    transfer.items.add(new File(["x"], "notes.txt", { type: "text/plain" }));
    return transfer;
  });
  const conversation = page.getByTestId("conversation");
  await conversation.dispatchEvent("dragenter", { dataTransfer });
  await expect(page.locator(".drop-box")).toHaveText(
    "Drop to attach Copied into box agent-working. Images up to 10 MB, text files up to 1 MB",
  );
  await conversation.dispatchEvent("drop", { dataTransfer });
  await expect(page.getByTestId("file-chip")).toContainText("notes.txt");
  await expect(page.locator(".drop-box")).toHaveCount(0);
});

// The real hub stores no times for a box's agent (hub-13b2): nothing is counted from none.
test("an agent with no times shows no duration", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-agent-undated");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const row = page.getByTestId("box-group").getByTestId("agent-row");
  await expect(row.locator(".row-state")).toHaveText("Working");
  await row.click();
  await expect(page.locator(".conv-header .status")).toHaveText("Working");
  // Nor of its output, which the hub lists no line for.
  await expect(page.locator(".working-text")).toHaveText("Working");
});

test("the host agent's working row says the time alone, and its row in the list keeps its line", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 800 });
  await page.goto("/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.patchAgent("box:host", "a-6-working", {
      line2: { src: "step", text: "Running go test ./..." },
    }),
  );
  await expect(
    page.getByTestId("agent-row").filter({ hasText: "Running go test" }),
  ).toHaveCount(1);
  await expect(page.locator(".working-text")).toHaveText(
    /^Working · (\d+[hms] ?)+$/,
  );
});

// app-boxes-buttons-ux.md §2: New box.
const newBox = (page: Page) => page.getByRole("button", { name: "New box" });
/** Opens the sheet and waits until it takes presses. */
async function sheet(page: Page) {
  await newBox(page).click();
  const dialog = page.getByRole("dialog", { name: "New box" });
  await expect(dialog).toBeVisible();
  await page.waitForTimeout(650);
  return dialog;
}

test("New box makes a box, closes its sheet and starts the box", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const groups = page.getByTestId("box-group");
  const dialog = await sheet(page);
  await expect(groups).toHaveCount(0);
  await expect(dialog).toContainText(
    "A box is a separate place on the hub's computer where agents work.",
  );
  await expect(dialog).toContainText(
    "Your Claude Code login is copied in. Your agents on Host may get logged out.",
  );
  await expect(dialog).toContainText("A box can't be deleted yet.");
  await expect(dialog).not.toContainText("Codex");
  await expect(dialog.getByRole("checkbox")).toHaveCount(0);
  const create = dialog.getByRole("button", { name: "Create box" });
  await expect(create).toBeDisabled();
  await dialog.getByLabel("Name").fill("x".repeat(65));
  await expect(dialog).toContainText("That name is too long.");
  await expect(create).toBeDisabled();
  await dialog.getByLabel("Name").fill("api");
  await create.click();
  await expect(dialog).toHaveCount(0);
  await expect(groups).toHaveCount(1);
  await expect(groups.locator(".box-notice")).toHaveText("No agents.");
  await expect(groups.locator(".note--box")).toHaveText("");
  // The row follows the last box.
  await expect(page.locator(".machine-groups > :nth-child(2)")).toContainText(
    "New box",
  );
  await expect(await sheet(page)).not.toContainText("A box is a separate");
});

test("a Create whose answer is lost is asked again, and makes one box", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const dialog = await sheet(page);
  await dialog.getByLabel("Name").fill("api");
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await dialog.getByRole("button", { name: "Create box" }).click();
  // Locked: its choices go with the key that's asked again.
  await expect(
    dialog.getByRole("button", { name: "Creating…" }),
  ).toBeDisabled();
  await expect(dialog.getByLabel("Name")).toBeDisabled();
  await expect(newBox(page)).toContainText("Creating…");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(dialog).toContainText("Needs a live connection");
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(dialog.getByRole("button", { name: "Creating…" })).toBeVisible();
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(dialog).toHaveCount(0);
  await expect(page.getByTestId("box-group")).toHaveCount(1);
  await expect(newBox(page)).not.toContainText("Creating…");
});

test("a Create left unanswered by a reload is sent again, and its box not started", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const dialog = await sheet(page);
  await dialog.getByLabel("Name").fill("api");
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await dialog.getByRole("button", { name: "Create box" }).click();
  await expect(newBox(page)).toContainText("Creating…");
  // The mock hub starts over with the page; the app's saved Create stays.
  await page.reload();
  const group = page.getByTestId("box-group");
  await expect(group).toHaveCount(1);
  await expect(group.locator(".note--box")).toHaveText("Stopped");
  await expect(
    group.getByRole("button", { name: "Start", exact: true }),
  ).toBeVisible();
  await expect(newBox(page)).not.toContainText("Creating…");
});

test("a Create the hub can't set up keeps what was typed, and a login it lacks is said", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const dialog = await sheet(page);
  await dialog.getByLabel("Name").fill("api");
  await page.evaluate(() => window.__mockHub!.failNextBox("setup"));
  const create = dialog.getByRole("button", { name: "Create box" });
  await create.click();
  await expect(dialog.getByRole("alert")).toHaveText(
    "Couldn't start. The hub's log says why.",
  );
  await expect(dialog.getByLabel("Name")).toHaveValue("api");
  await expect(page.getByTestId("box-group")).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.failNextBox("no_login"));
  // data-once: a press right after the last counts as the same one.
  await page.waitForTimeout(650);
  await create.click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByTestId("box-group")).toContainText(
    "No Claude Code login to copy.",
  );
});

test("with boxes off the row says why, and an older hub has no row", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-off");
  const dialog = await sheet(page);
  await expect(dialog).toContainText("Boxes are off: The hub listens on TCP.");
  await expect(dialog.getByRole("textbox")).toHaveCount(0);
  await page.goto("/?mock=1&scenario=box-old-hub");
  await expect(page.getByTestId("agent-row").first()).toBeVisible();
  await expect(newBox(page)).toHaveCount(0);
});

for (const size of sizes)
  test(`${size.name}: an agent is started from the list, and its screen becomes the conversation`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await page.goto("/?mock=1&scenario=box-host");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.getByRole("button", { name: "New agent" }).click();
    const screen = page.getByTestId("new-agent");
    const field = screen.getByRole("textbox", { name: "Message" });
    const start = screen.getByRole("button", { name: "Start", exact: true });
    await expect(field).toBeFocused();
    await field.fill("Fix the login redirect");
    // The first time nothing is ticked, so Start waits for a place.
    await expect(start).toBeDisabled();
    const sentence = screen
      .getByText("without asking")
      .filter({ visible: true });
    await expect(sentence).toBeHidden();
    const choose = screen.getByText("Choose where it should run.");
    await expect(choose).toBeVisible();
    // Lines, three at most on a phone, not the icon at its own size.
    const line = await screen.locator(".host-note").boundingBox();
    expect(line!.height).toBeLessThan(70);
    const home = screen.getByRole("button", { name: /Home/ });
    const before = await home.boundingBox();
    await home.click();
    await expect(sentence).toBeVisible();
    await expect(choose).toBeHidden();
    // The cursor stays in the message, and a phone's keyboard up.
    await expect(field).toBeFocused();
    // Saying it moves nothing under the finger.
    expect(await home.boundingBox()).toEqual(before);
    await start.click();
    await expect(page.getByTestId("conversation")).toHaveAttribute(
      "data-agent",
      /^box:host\//,
    );
    await expect(page.getByTestId("transcript")).toContainText(
      "Fix the login redirect",
    );
    if (size.width >= 900) {
      // At a desk the cursor is in the new agent's message, and Alt+A works from there.
      await expect(page.getByTestId("composer-input")).toBeFocused();
      await page.keyboard.press("Alt+a");
      await expect(screen).toBeVisible();
      await page.goBack();
    }
    // The screen has become the conversation: Back doesn't return to it.
    await page.goBack();
    await expect(page.getByTestId("agents-list")).toBeVisible();
    await expect(screen).toHaveCount(0);
    // The next one starts where the last did.
    await page.keyboard.press("Alt+a");
    await expect(screen.getByRole("button", { pressed: true })).toContainText(
      "Host",
    );
    await expect(field).toHaveValue("");
  });

test("the first agent starts in ~/work of the only box, ticked once the box is ready", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const box = (id: string, phase: string) =>
    page.evaluate(
      ([box, phase]) =>
        window.__mockHub!.upsert(
          [],
          [{ box, label: box, harnesses: ["claude"], phase } as never],
        ),
      [id, phase],
    );
  await box("api", "starting");
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  const row = screen.locator(".place", { hasText: "Box api" });
  await expect(row).toContainText("~/work");
  const ticked = screen.locator(".place[aria-pressed=true]");
  await expect(ticked).toHaveCount(0);
  const before = await row.boundingBox();
  await box("api", "running");
  await expect(ticked).toHaveText(/work\s*Box api ·\s*~\/work/);
  expect(await row.boundingBox()).toEqual(before);
  // It stays ticked when that's no longer the only box, or the box stops.
  await box("web", "running");
  await box("api", "stopped");
  await expect(row).toContainText("Stopped");
  await expect(ticked).toContainText("Box api");
  await box("api", "running");
  await page.evaluate(() => {
    const store = document.querySelector<
      HTMLElement & { model: { askRequest(m: { t: string }): unknown } }
    >("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    store.askRequest = (m) => {
      if (m.t === "agent.start") Object.assign(window, { asked: m });
      return ask(m);
    };
  });
  await screen.getByRole("textbox", { name: "Message" }).fill("Begin");
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect
    .poll(() =>
      page.evaluate(() => (window as unknown as { asked?: object }).asked),
    )
    .toMatchObject({ box: "api", folder: "work" });
});

test("New agent explains the selected box and keeps Host distinct", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.upsert(
      [],
      // Of two, none is ticked by itself.
      ["work", "other"].map((label) => ({
        box: `b-${label}`,
        label,
        harnesses: ["claude"],
        phase: "running",
      })),
    ),
  );
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  const note = screen.getByText("its own files");
  const host = screen.getByRole("button", { name: /Home/ });
  const before = await host.boundingBox();
  await expect(note).toBeHidden();
  await screen.getByRole("button", { name: /Box work/ }).click();
  await expect(note).toBeVisible();
  await expect(note).toHaveText(
    "Box work. It has its own files and can use the internet.",
  );
  const free = screen.getByText("without asking").filter({ visible: true });
  await expect(free).toBeHidden();
  await host.click();
  await expect(note).toBeHidden();
  await expect(free).toBeVisible();
  expect(await host.boundingBox()).toEqual(before);
});

test("New agent explains the box status and offers Start box when the list does", async ({
  page,
}) => {
  await page.goto("/new?mock=1&scenario=box-stopped");
  const screen = page.getByTestId("new-agent");
  const row = screen.locator(".place", { hasText: "Box stopped" });
  await row.click();
  const power = screen.getByRole("button", { name: "Start box" });
  for (const [change, word, why] of [
    [{ phase: "starting" }, "Starting…"],
    [{ phase: "running", router: "restart" }, "Needs a restart"],
    [{ phase: "stopping" }, "Stopping…"],
    [{ phase: "stopped", reason: "incomplete" }, "Setup failed"],
    [{ phase: "stopped", reason: "start_failed" }, "Failed", "didn't start."],
    [{ phase: "stopped", reason: "exited" }, "Failed", "stopped by itself."],
    [
      { phase: "stopped", reason: "pending_install" },
      "Not installed",
      "isn't installed yet.",
    ],
  ] as const) {
    await page.evaluate(
      (change) =>
        window.__mockHub!.upsert(
          [],
          [
            {
              box: "b-scenario",
              label: "stopped",
              harnesses: ["claude"],
              ...change,
            },
          ],
        ),
      change,
    );
    await expect(row).toContainText(word);
    const line = screen.locator(".host-note > span:visible");
    if (why) {
      await expect(line.locator("span")).toHaveText("Box stopped " + why);
      await expect(power).toBeVisible();
      await expect(power).toBeEnabled();
    } else {
      await expect(line).toHaveText("Box stopped. " + word);
      await expect(power).toBeHidden();
    }
  }
});

test("New agent starts a stopped box without sending the draft", async ({
  page,
}) => {
  await page.goto("/new?mock=1&scenario=box-stopped");
  const screen = page.getByTestId("new-agent");
  const field = screen.getByRole("textbox", { name: "Message" });
  const start = screen.getByRole("button", { name: "Start", exact: true });
  const power = screen.getByRole("button", { name: "Start box" });
  await field.fill("Read the project notes");
  await expect(power).toBeHidden();
  await screen.getByRole("button", { name: /Box stopped/ }).click();
  await expect(start).toBeDisabled();
  await expect(screen.getByText("Box stopped is stopped.")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.failNextBox("setup"));
  await power.click();
  await expect(screen.getByRole("alert")).toContainText("Couldn't start");
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await page.waitForTimeout(650);
  await power.click();
  await expect(power).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(false));
  await expect(power).toHaveCount(0);
  await expect(screen.getByText("its own files")).toBeVisible();
  await expect(field).toHaveValue("Read the project notes");
  await expect(start).toBeEnabled();
  await start.click();
  await expect(page.getByTestId("transcript")).toContainText(
    "Read the project notes",
  );
});

/** Has the database open a second late, as on a slow start. */
const slowStorage = () => {
  const open = indexedDB.open.bind(indexedDB);
  indexedDB.open = (name, version) => {
    const request = open(name, version);
    let then: ((event: Event) => void) | null = null;
    Object.defineProperty(request, "onsuccess", {
      get: () => then,
      set: (fn) => (then = fn),
    });
    request.addEventListener("success", (event) =>
      setTimeout(() => then?.call(request, event), 1000),
    );
    return request;
  };
};

for (const { touch, slow } of [
  { touch: false, slow: false },
  { touch: true, slow: false },
  { touch: true, slow: true },
])
  test(`Start box returns to the message only at a keyboard (touch ${touch}${slow ? ", slow storage" : ""})`, async ({
    newPage,
  }) => {
    const page = await newPage({
      hasTouch: touch,
      viewport: touch ? sizes[0]! : sizes[1]!,
    });
    if (slow) await page.addInitScript(slowStorage);
    await page.goto("/new?mock=1&scenario=box-stopped");
    const screen = page.getByTestId("new-agent");
    const field = screen.getByRole("textbox", { name: "Message" });
    // Until the saved draft is read the field takes nothing, which `fill` waits for.
    if (slow) await expect(field).not.toBeEditable();
    await field.fill("Keep my draft");
    await screen.getByRole("button", { name: /Box stopped/ }).click();
    const power = screen.getByRole("button", { name: "Start box" });
    await power.focus();
    if (touch) await power.tap();
    else await power.press("Enter");
    await expect(power).toHaveCount(0);
    if (touch) await expect(field).not.toBeFocused();
    else {
      await expect(field).toBeFocused();
      await page.keyboard.press("Enter");
    }
    await expect(field).toHaveValue("Keep my draft");
  });

test("the host is marked Host, with no actions of a box", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const host = page.locator('[data-testid="box-group"][data-box="host"]');
  await expect(host.getByRole("heading")).toHaveText(/^\s*Host/);
  await expect(
    host.getByRole("button", { name: /actions|Start|Stop/ }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  await screen.getByRole("button", { name: /Home/ }).click();
  await screen.getByRole("textbox", { name: "Message" }).fill("Look around");
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  const header = page.getByTestId("conversation").locator("header");
  await expect(header).toContainText("Host");
  await expect(header).not.toContainText("Box Host");
  // The name can't reorder what's beside it, and its line clips what reaches out of it.
  await expect(header.locator(".name bdi")).toHaveText("Look around");
  await expect(header.locator(".name")).toHaveCSS("overflow", "hidden");
});

for (const size of sizes)
  test(`${size.name}: another folder is typed, and picking a place moves no row`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    await page.goto("/?mock=1&scenario=box-host");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await noFolders(page);
    await page.getByRole("button", { name: "New agent" }).click();
    const screen = page.getByTestId("new-agent");
    const places = screen.locator(".place");
    await screen.getByRole("button", { name: "Another folder…" }).click();
    const sheet = page.getByRole("dialog", { name: "Where" });
    await expect(sheet.getByLabel("Folder", { exact: true })).toBeFocused();
    await sheet.getByLabel("Folder", { exact: true }).fill("~/d/noclip/");
    await page.waitForTimeout(650);
    await sheet.getByRole("button", { name: "Use ~/d/noclip" }).click();
    await expect(sheet).toHaveCount(0);
    await expect(screen.getByRole("button", { pressed: true })).toContainText(
      "Host · ~/d/noclip",
    );
    const names = await places.allInnerTexts();
    const home = screen.getByRole("button", { name: /^Home/ });
    const before = await home.boundingBox();
    await home.click();
    await expect(home).toHaveAttribute("aria-pressed", "true");
    expect(await places.allInnerTexts()).toEqual(
      names
        .map((name) => name.replace("\n✓", ""))
        .map((name) =>
          name.startsWith("Home") ? expect.stringContaining("Home") : name,
        ),
    );
    expect(await home.boundingBox()).toEqual(before);
  });

test("the ticked place stays in sight when little height is left", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=boxes");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  // The last box's home, below the others.
  const last = screen.locator(".place:not(.place--more)").last();
  await last.click();
  await page.setViewportSize({ width: 375, height: 390 });
  await expect(last).toBeInViewport({ ratio: 1 });
});

test("a refused folder is named, and a box's home offers its box", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=boxes");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  const field = screen.getByRole("textbox", { name: "Message" });
  const start = screen.getByRole("button", { name: "Start", exact: true });
  await screen.locator(".place", { hasText: "Box api" }).first().click();
  await field.fill("Tidy up");
  const rowTop = () =>
    screen
      .locator(".place", { hasText: "Box api" })
      .first()
      .evaluate((el) => el.getBoundingClientRect().top);
  const top = await rowTop();
  await page.evaluate(() => window.__mockHub!.failNextBox("folder"));
  await start.click();
  await expect(screen.getByRole("alert")).toHaveText(
    /^\s*No such folder in box api: ~/,
  );
  expect(await rowTop()).toBe(top);
  await expect(screen.locator('.start-notes [role="alert"]')).toBeVisible();
  await expect(screen.locator(".host-note")).toBeHidden();
  // Nothing was saved: the text and the choices stay.
  await expect(field).toHaveValue("Tidy up");
  await expect(start).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.failNextBox("box_home"));
  await start.click();
  const refused = screen.getByRole("alert");
  await expect(refused).toContainText(
    "noclip starts no host agents there, since they'd trust whatever the box left in it.",
  );
  await refused.getByRole("button", { name: /^Use box / }).click();
  await expect(refused).toHaveCount(0);
  await expect(screen.getByRole("button", { pressed: true })).toContainText(
    "~/src/web",
  );
  await page.evaluate(() => window.__mockHub!.failNextBox("folder"));
  await start.click();
  await expect(refused).toBeVisible();
  await page.evaluate(
    (id) => window.__mockHub!.patchBox(id, { phase: "stopped" }),
    boxIDs.api,
  );
  await expect(
    screen.getByRole("button", { name: "Start box", exact: true }),
  ).toBeVisible();
  await expect(refused).toHaveCount(0);
  await expect(field).toHaveValue("Tidy up");
});

test("a box that failed says why under its heading", async ({ page }) => {
  await page.goto("/?mock=1&scenario=box-failed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const group = page.getByTestId("box-group");
  await expect(group).toContainText("Didn't start. The hub's log says why.");
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", {
      why: "versions may hold only executable files",
    }),
  );
  await expect(group).toContainText(
    "Didn't start: versions may hold only executable files",
  );
});

test("a start that fails keeps its first message and says it didn't start", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  await screen.getByRole("button", { name: /Home/ }).click();
  await screen.getByRole("textbox", { name: "Message" }).fill("Look around");
  await page.evaluate(() => window.__mockHub!.failNextBox("start_failed"));
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  const message = page.getByTestId("pending-message");
  await expect(message).toContainText("Look around");
  await expect(page.getByTestId("start-failed")).toContainText(
    "Claude Code didn't start",
  );
  // One way on: "Start again…" below, not the message's own card.
  await expect(message.getByRole("button")).toHaveCount(0);
  await expect(page.locator("#composer-hint")).toContainText(
    "the agent didn't start",
    { ignoreCase: true },
  );
});

/** A hub that doesn't list folders, where a folder is typed (folders.spec.ts has the others). */
async function noFolders(page: Page) {
  await page.evaluate(() => {
    window.__mockHub!.offerFolders(false);
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });
}

/** The New agent screen of a hub with a host and a box. */
async function newAgentScreen(page: Page) {
  await page.goto("/?mock=1&scenario=box-host");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await noFolders(page);
  await page.getByRole("button", { name: "New agent" }).click();
  return page.getByTestId("new-agent");
}
async function typeFolder(page: Page, folder: string) {
  await page.getByRole("button", { name: "Another folder…" }).click();
  const sheet = page.getByRole("dialog", { name: "Where" });
  await sheet.getByLabel("Folder", { exact: true }).fill(folder);
  // A sheet ignores taps while it arrives.
  await page.waitForTimeout(650);
  await sheet.getByRole("button", { name: /^Use / }).click();
  await expect(sheet).toHaveCount(0);
}

test("a typed folder can be corrected, and stays listed after leaving", async ({
  page,
}) => {
  const screen = await newAgentScreen(page);
  await screen.getByRole("button", { name: /Home/ }).click();
  await typeFolder(page, "~/d/noclp");
  await page.getByRole("button", { name: "Another folder…" }).click();
  const field = page.getByRole("dialog").getByLabel("Folder", { exact: true });
  await expect(field).toHaveValue("~/d/noclp");
  await page.keyboard.press("Escape");
  await screen.getByRole("button", { name: /Home/ }).click();
  await page.getByRole("button", { name: "Back to Agents" }).click();
  await page.getByRole("button", { name: "New agent" }).click();
  await expect(screen.locator(".place", { hasText: "noclp" })).toBeVisible();
  // A path the hub refuses without a reason is still a folder's trouble, in words.
  await typeFolder(page, "~/d/../x");
  await screen.getByRole("textbox", { name: "Message" }).fill("go");
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(screen.getByRole("alert")).toContainText("Can't use this path");
});

test("the box home warning shows Use box with little height", async ({
  page,
}) => {
  await page.setViewportSize({ width: 375, height: 390 });
  await boot(page);
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  await screen.locator(".place", { hasText: "Box api" }).first().click();
  await screen.getByRole("textbox", { name: "Message" }).fill("go");
  await page.evaluate(() => window.__mockHub!.failNextBox("box_home"));
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(
    screen.getByRole("button", { name: /^Use box / }),
  ).toBeInViewport({ ratio: 1 });
});

test("a long refused path leaves the places where they were", async ({
  page,
}) => {
  const screen = await newAgentScreen(page);
  await screen.getByRole("button", { name: /Home/ }).click();
  const path = "~/" + "folder/".repeat(25) + "missing";
  await typeFolder(page, path);
  await screen.getByRole("textbox", { name: "Message" }).fill("go");
  const place = screen.getByRole("button", { pressed: true });
  const before = await place.boundingBox();
  await page.evaluate(() => window.__mockHub!.failNextBox("folder"));
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  const alert = screen.getByRole("alert");
  await expect(alert).toContainText(path);
  await expect(alert).toBeInViewport({ ratio: 1 });
  expect(await alert.evaluate((e) => e.scrollHeight - e.clientHeight)).toBe(0);
  expect(await place.boundingBox()).toEqual(before);
});

test("no place moves when a notice comes or goes, or an agent turns up", async ({
  page,
}) => {
  const screen = await newAgentScreen(page);
  const home = screen.getByRole("button", { name: /Home/ });
  await home.click();
  await screen.getByRole("textbox", { name: "Message" }).fill("go");
  const rows = () =>
    screen
      .locator(".place")
      .evaluateAll((all) =>
        all.map((e) => Math.round(e.getBoundingClientRect().top)),
      );
  const before = await rows();
  await page.evaluate(() => window.__mockHub!.failNextBox("box_home"));
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(screen.getByRole("alert")).toBeVisible();
  expect(await rows()).toEqual(before);
  await home.click();
  await expect(screen.getByRole("alert")).toHaveCount(0);
  expect(await rows()).toEqual(before);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(screen.getByText("Needs a live connection")).toBeVisible();
  expect(await rows()).toEqual(before);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(screen.getByText("Needs a live connection")).toHaveCount(0);
  await page.evaluate(() => {
    const agent = window.__mockHub!.inspect().agents[0]!;
    window.__mockHub!.upsert(
      [
        {
          ...agent,
          m: "box:host",
          term: "z-elsewhere",
          box: { box: "host", agent: "z-elsewhere" },
          name: "from the desk",
          cwd: "~/d/elsewhere",
        },
      ],
      [],
    );
  });
  // The list is beside the screen only at a desk.
  await expect(
    page.getByTestId("agent-row").filter({ hasText: "from the desk" }),
  ).toBeAttached();
  expect(await rows()).toEqual(before);
});

test("a start without an answer is given up, or tried again", async ({
  page,
}) => {
  await page.clock.install();
  const screen = await newAgentScreen(page);
  await screen.getByRole("button", { name: /Home/ }).click();
  const field = screen.getByRole("textbox", { name: "Message" });
  const start = screen.getByRole("button", { name: "Start", exact: true });
  const hosted = () =>
    page.evaluate(
      () =>
        window.__mockHub!.inspect().agents.filter((a) => a.m === "box:host")
          .length,
    );
  const press = async (agents: number) => {
    await page.evaluate(() => window.__mockHub!.failNextBox("start_unknown"));
    await start.click();
    // Saved on the device first, then sent.
    await expect.poll(hosted).toBe(agents);
    await page.clock.fastForward("02:01");
  };
  await field.fill("go");
  await press(1);
  const notice = screen.getByRole("alert").filter({ hasText: "No answer" });
  await expect(notice).toContainText(
    "The agent may have started; look in the list.",
  );
  await expect(field).not.toBeEditable();
  await notice.getByRole("button", { name: "Give up" }).click();
  await expect(notice).toHaveCount(0);
  await expect(field).toBeEditable();
  await expect(field).toHaveValue("go");
  // Exact: the "No answer" notice has the same sentence in it.
  const maybe = screen.getByText(
    "The agent may have started; look in the list.",
    { exact: true },
  );
  await expect(maybe).toBeVisible();
  await press(2);
  await expect(screen.getByText("No answer.")).toHaveCount(1);
  await expect(maybe).toHaveCount(0);
  await notice.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByTestId("conversation")).toBeVisible();
  await expect(screen).toHaveCount(0);
});

for (const [what, height] of [
  ["a small phone", 664],
  ["little height", 390],
] as const)
  test(`a refusal is on the screen when Start is pressed, on ${what}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height });
    await page.goto("/?mock=1&scenario=box-host");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    // With the host, twelve places.
    await page.evaluate(() =>
      window.__mockHub!.upsert(
        [],
        Array.from({ length: 11 }, (_, i) => ({
          box: `b-${i}`,
          label: `p${i}`,
          harnesses: ["claude"],
          phase: "running",
        })),
      ),
    );
    await page.getByRole("button", { name: "New agent" }).click();
    const screen = page.getByTestId("new-agent");
    const places = screen.locator(".place:not(.place--more)");
    await expect(places).toHaveCount(12);
    await places.first().click();
    await screen.getByRole("textbox", { name: "Message" }).fill("go");
    await screen.locator(".places").evaluate((e) => (e.scrollTop = 1e6));
    // The last row: the refusal stands over some of those above it.
    const row = () => places.nth(11).boundingBox();
    const before = await row();
    await page.evaluate(() => window.__mockHub!.failNextBox("box_home"));
    await screen.getByRole("button", { name: "Start", exact: true }).click();
    const refusal = screen.getByRole("alert");
    await expect(refusal).toBeInViewport({ ratio: 1 });
    // Nothing lies over it.
    expect(
      await refusal.evaluate((e) => {
        const r = e.getBoundingClientRect();
        return e.contains(
          document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2),
        );
      }),
    ).toBe(true);
    expect(await row()).toEqual(before);
    // Nor does its going move a row.
    await places.nth(11).click();
    await expect(refusal).toHaveCount(0);
    expect(await row()).toEqual(before);
  });

test("an agent that couldn't start says so in the list, its header and aloud", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-failed",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const header = page.getByTestId("conversation").locator("header");
  await expect(header).toContainText("Couldn't start");
  await expect(header).not.toContainText("Unknown");
  await expect(
    page.getByRole("status").filter({ hasText: ": Couldn't start" }),
  ).toBeAttached();
  const row = page
    .getByTestId("agent-row")
    .filter({ hasText: "Couldn't start" });
  await expect(row).toContainText("Couldn't start");
  await expect(row).toContainText("Error: no API key found");
  await expect(row).not.toContainText("Status unknown");
});

test("Cut off, Stopped and Couldn't start each have a mark of their own", async ({
  page,
}) => {
  // Wide enough for the list beside the conversation.
  await page.setViewportSize({ width: 1150, height: 800 });
  const card = page.getByTestId("outcome-unknown");
  for (const [scenario, word, mark] of [
    ["agent-outcome-unknown", "Cut off", "unknown"],
    ["agent-ended", "Stopped", "ended"],
    ["agent-failed", "Couldn't start", "error"],
  ] as const) {
    await page.goto(
      `/a/box:b-scenario/a-scenario?mock=1&scenario=box-${scenario}`,
    );
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const header = page.getByTestId("conversation").locator("header");
    await expect(header.locator(".meta")).toContainText(word);
    await expect(header.locator(".mark")).toHaveClass(`mark mark--${mark}`);
    // The one in Needs you, or in its box's group.
    const listed = page.locator(
      '[data-testid="agent-row"][data-agent="box:b-scenario/a-scenario"]',
    );
    await expect(listed.first()).toBeVisible();
    for (const row of await listed.all()) {
      await expect(row.locator(".row-state")).toContainText(word);
      await expect(row.locator(".mark")).toHaveClass(`mark mark--${mark}`);
      await expect(row).not.toContainText("Status unknown");
    }
  }
  // With its box stopped it can't be resumed, so the card doesn't say to send a message.
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-outcome-unknown",
  );
  await expect(card).toHaveText(/Send a message to go on\./);
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { phase: "stopped" }),
  );
  await expect(card).toHaveText(
    "Cut off while it was working. Some of the work may be done.",
  );
});

test("a box agent's working row says nothing of output the hub lists none for", async ({
  page,
}) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  // The time only, however long the turn has run.
  await expect(page.locator(".working-text")).toHaveText(
    /^Working · (\d+[hms] ?)+$/,
  );
});

for (const size of sizes)
  test.describe(size.name, () => {
    test.use({ viewport: { width: size.width, height: size.height } });
    test("Delete box asks first, follows the box, and only leaves files by request", async ({
      page,
    }) => {
      await page.goto("/?mock=1&scenario=box-agent-working");
      const group = page.getByTestId("box-group");
      const more = group.getByRole("button", {
        name: "Box agent-working actions",
      });
      const dialog = page.getByRole("dialog");
      const action = dialog.getByRole("button", { name: "Delete box…" });
      const confirm = dialog.getByRole("button", {
        name: "Delete box",
        exact: true,
      });
      await expect(group.getByTestId("agent-row")).toBeVisible();
      await more.click();
      await expect(action).toHaveCount(0);
      await page.keyboard.press("Escape");
      await page.evaluate(() => {
        const m = document.querySelector("hub-agents")!.model;
        m.boxSupport = { ...m.boxSupport!, delete: true };
        const box = m.boxes[0]!;
        const ask = m.askRequest.bind(m);
        const receive = (msg: object) =>
          (m as unknown as { receive(m: object): void }).receive(msg);
        m.askRequest = async (q) => {
          if (q.t !== "box.delete") return ask(q);
          if (q.box !== box.box) throw Error("wrong box");
          receive(
            q.leave
              ? { t: "agents.delta", v: 103, boxRemove: [box.box] }
              : {
                  t: "agents.delta",
                  v: 102,
                  remove: m.agents,
                  boxUpsert: [
                    {
                      ...box,
                      phase: "deleting",
                      reason: "delete_files",
                      deletion: { why: "Home changed", left: ["/trial/home"] },
                    },
                  ],
                },
          );
          return { t: "ok", re: q.id };
        };
      });
      await more.click();
      await action.click();
      await expect(dialog).toHaveAccessibleName("Delete box agent-working?");
      await expect(
        dialog.getByRole("button", { name: "Cancel" }),
      ).toBeFocused();
      await expect(dialog).toContainText(
        "1 agent is running, 1 with unfinished work.",
      );
      await expect(dialog).toContainText("logins copied into it");
      await expect(dialog).toContainText("Nothing on Host is deleted.");
      await page.keyboard.press("Enter");
      await expect(dialog).toHaveCount(0);
      await more.click();
      await action.click();
      await page.evaluate(() => {
        const m = document.querySelector("hub-agents")!.model;
        m.online = false;
        m.boxes = m.boxes.map((b) => ({ ...b, phase: "stopped" }));
      });
      await expect(dialog).toContainText("Needs a live connection");
      await expect(confirm).toBeDisabled();
      await expect(dialog).not.toContainText("unfinished work");
      await page.evaluate(() => {
        document.querySelector("hub-agents")!.model.online = true;
      });
      await confirm.click();
      await expect(dialog).toHaveCount(0);
      await expect(group.getByTestId("agent-row")).toHaveCount(0);
      await expect(more).toHaveCount(0);
      await expect(group).toContainText("Not deleted");
      await group.getByRole("button", { name: "Try again" }).click();
      await expect(dialog).toHaveCount(0);
      await group.getByText("Details", { exact: true }).click();
      await expect(group.getByText("/trial/home")).toBeVisible();
      await expect(
        group.getByText(
          "any logins still in the box's home folder stay there too",
        ),
      ).toBeVisible();
      await group.getByRole("button", { name: /leave these folders/ }).click();
      await expect(group).toHaveCount(0);
    });
  });

test("Delete box in another tab replaces the open conversation without navigating", async ({
  page,
}) => {
  const path = "/a/box:b-scenario/a-scenario";
  await page.goto(path + "?mock=1&scenario=box-agent-working");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByRole("button", { name: "More" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.evaluate(() => {
    const m = document.querySelector("hub-agents")!.model;
    m.boxSupport = { ...m.boxSupport!, delete: true };
    const receive = (msg: object) =>
      (m as unknown as { receive(m: object): void }).receive(msg);
    receive({
      t: "agents.delta",
      v: 101,
      remove: m.agents,
      boxUpsert: [{ ...m.boxes[0], phase: "deleting" }],
    });
    receive({ t: "agents.delta", v: 102, boxRemove: ["b-scenario"] });
  });
  await expect(page.getByText("Box agent-working was deleted.")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(new URL(page.url()).pathname).toEqual(path);
  await expect(page.getByTestId("conversation")).toHaveCount(0);
  await page.getByRole("button", { name: "Back to Agents" }).click();
  await expect(page.getByTestId("agents-list")).toBeVisible();
  expect(new URL(page.url()).pathname).toEqual("/");
});

test.describe("Delete box at a desk", () => {
  test.use({ viewport: { width: 1440, height: 900 } });
  test("a failed setup offers only deletion and same-name boxes are distinguished", async ({
    page,
  }) => {
    await page.goto(
      "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
    );
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.evaluate(() => {
      const m = document.querySelector("hub-agents")!.model;
      const b = m.boxes[0]!;
      m.boxSupport = { ...m.boxSupport!, delete: true };
      m.boxes = [
        b,
        { ...b, box: "b-other", phase: "creating", reason: "incomplete" },
      ];
      m.askRequest = async (q) => {
        if (q.t !== "box.delete" || q.box !== b.box)
          throw Error("unexpected request");
        (m as unknown as { receive(m: object): void }).receive({
          t: "agents.delta",
          v: 101,
          remove: m.agents,
          boxUpsert: [{ ...b, phase: "deleting" }],
        });
        return { t: "ok", re: q.id };
      };
    });
    const group = page.getByTestId("box-group");
    const dialog = page.getByRole("dialog");
    await group
      .nth(1)
      .getByRole("button", { name: /actions/ })
      .click();
    await expect(dialog.locator(".box-sheet-act")).toHaveCount(0);
    await dialog.getByRole("button", { name: "Delete box…" }).click();
    await expect(dialog).toContainText("It has no agents.");
    await page.keyboard.press("Escape");
    await group
      .first()
      .getByRole("button", { name: /actions/ })
      .click();
    await dialog.getByRole("button", { name: "Delete box…" }).click();
    await expect(dialog).toContainText("Its agents:");
    await dialog
      .getByRole("button", { name: "Delete box", exact: true })
      .click();
    await expect(group.first().locator(".note--box")).toHaveText("Deleting…");
    await expect(page.getByTestId("conversation")).toHaveCount(0);
    expect(new URL(page.url()).pathname).toEqual("/");
    await expect(group.nth(1)).toContainText("Setup failed");
  });
});

test("an old agent link offers exits only after the list arrives", async ({
  page,
}) => {
  await boot(page, "/a/local/no-longer-here");
  const pane = page.getByTestId("conversation");
  const gone = pane.getByText("This agent isn't here any more.");
  await expect(gone).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(gone).toHaveCount(0);
  await expect(pane).toContainText("Can't reach the hub.");
  await page.evaluate(() => window.__mockHub!.online(true));
  await pane.getByRole("button", { name: "History", exact: true }).click();
  await expect(page).toHaveURL(/\/history/);
  await page.goBack();
  await pane.getByRole("button", { name: "Agents", exact: true }).click();
  await expect(page).toHaveURL(/\/(\?.*)?$/);
});
