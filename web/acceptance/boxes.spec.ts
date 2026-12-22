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
  await card.getByRole("button", { name: "Send answers" }).click();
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
      await expect(needs.nth(0)).toContainText("Outcome unknown");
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
      await expect(groups.nth(4).locator(".box-notice")).toHaveText(
        "No agents yet.",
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
        await open(page, "web-claude");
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
      await card.getByRole("button", { name: "Send answers" }).click();
      await card.getByRole("button", { name: "Cancel" }).click();
      await page.evaluate(() => window.__mockHub!.online(true));
      await card.getByRole("radio", { name: /Hugo/ }).check();
      await card.getByRole("button", { name: "Send answers" }).click();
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
      await card.getByRole("button", { name: "Send answers" }).click();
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

    test("a reply arrives after a delay; Resume leaves the outcome unknown", async ({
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
        "Outcome unknown. No result reported. Nothing was re-sent.",
      );
      if (phone)
        expect(
          await card.locator("p").evaluate((el) => {
            const line = parseFloat(getComputedStyle(el).lineHeight);
            return el.getBoundingClientRect().height <= 3 * line + 0.5;
          }),
        ).toBe(true);
      await expect(meta).toContainText("Outcome unknown");
      await expect(page.locator("main > p.sr-only[role=status]")).toHaveText(
        "docs: Outcome unknown",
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
        await page.getByRole("button", { name: "Close dialog" }).click();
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

    test("More's close button sits on the first heading's line; box agents get no hold switch", async ({
      page,
    }) => {
      await boot(page, "/a/local/api-claude");
      await page.getByRole("button", { name: "More", exact: true }).click();
      const middle = async (locator: ReturnType<Page["locator"]>) => {
        const r = (await locator.first().boundingBox())!;
        return r.y + r.height / 2;
      };
      expect(
        Math.abs(
          (await middle(page.getByRole("button", { name: "Close dialog" }))) -
            (await middle(page.locator(".sheet-prompts h2"))),
        ),
      ).toBeLessThanOrEqual(2);
      await expect(page.getByTestId("hold-switch")).toHaveCount(0);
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

// A hub's box agents have the address `box:<box>`, which takes no terminal message (api.md §2.9).
test("an agent at a box's address offers no terminal Send, Stop or Resume", async ({
  page,
}) => {
  const open = async (scenario: string) => {
    await page.goto(`/a/box:b-scenario/a-scenario?mock=1&scenario=${scenario}`);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.getByTestId("composer-input").fill("Go on");
  };
  const send = page.getByTestId("composer-send");
  const refused = async () => {
    await expect(send).toBeDisabled();
    await expect(page.locator("#composer-hint")).toHaveText(
      "Can't send to agents in boxes yet",
    );
    await page.getByTestId("composer-input").press("Control+Enter");
    expect(
      await page.evaluate(() => window.__mockHub!.inspect().sends),
    ).toEqual([]);
  };

  // While a Resume is under way the outcome is still unknown, and the card shows.
  await open("box-agent-resuming");
  await expect(page.getByTestId("outcome-unknown")).toBeVisible();
  await expect(page.getByRole("button", { name: "Resume" })).toHaveCount(0);
  await refused();

  await open("box-agent-working");
  await expect(page.locator(".working-row")).toBeVisible();
  await expect(page.getByTestId("stop")).toHaveCount(0);
  await refused();
});
