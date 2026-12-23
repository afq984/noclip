import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// noclip's notice of an agent that this one started (api.md §2.9, `from.event`).

const rows = (page: Page) => page.getByTestId("agent-notice");
type Notice = { event: string; text?: string; agent?: string; name?: string };
const tell = (page: Page, notices: Notice[]) =>
  page.evaluate((notices) => {
    for (const { text = "", agent = "a-2-idle", name, event } of notices)
      window.__mockHub!.append("box:host", "claude/a-6-working", text, {
        agent,
        name: name ?? "helper",
        event: event as "ended",
      });
  }, notices);
async function open(page: Page) {
  await page.goto("/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("composer-input")).toBeVisible();
}
const each: [Notice, string][] = [
  [{ event: "ended", text: "Section 1 is built." }, "helper finished"],
  [{ event: "interrupted" }, "helper was interrupted"],
  [{ event: "error", text: "Out of credit." }, "helper hit an error"],
  [{ event: "stopped" }, "helper stopped"],
  [{ event: "cut_off" }, "helper stopped in the middle of its work"],
  [{ event: "failed", text: "No API key." }, "helper didn't start"],
  [{ event: "unknown" }, "Can't tell whether helper started"],
];

test.describe("on a phone", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("each notice is one row in its own words, and they stand together", async ({
    page,
  }) => {
    await open(page);
    await tell(
      page,
      each.map(([notice]) => notice),
    );
    await expect(rows(page)).toHaveText(
      each.map(
        ([, words]) =>
          new RegExp(`^\\s*${words.replaceAll(" ", "\\s+")}\\s*›?\\s*$`),
      ),
    );
    // None reads as the user's message or an agent's.
    await expect(
      page.getByTestId("transcript").locator(".msg-user"),
    ).toHaveCount(0);
    await expect(page.getByTestId("agent-message")).toHaveCount(0);
    const boxes = await Promise.all(
      (await rows(page).all()).map((row) => row.boundingBox()),
    );
    for (const [i, box] of boxes.entries()) {
      expect(box!.height).toBeLessThanOrEqual(45);
      if (i) expect(box!.y - boxes[i - 1]!.y).toBeLessThanOrEqual(45);
    }
  });

  test("what the agent said folds under the row, closed at first", async ({
    page,
  }) => {
    await open(page);
    await tell(page, [
      { event: "ended", text: "Done.\n<b>All</b> green." },
      { event: "stopped" },
    ]);
    const [ended, stopped] = await rows(page).all();
    await expect(ended!).not.toContainText("green");
    await expect(stopped!.locator("[aria-expanded]")).toHaveCount(0);
    const fold = ended!.getByRole("button", {
      name: "helper finished: what it said",
    });
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await fold.click();
    await expect(ended!.locator(".msg-quote")).toHaveText(
      "Done.\n<b>All</b> green.",
    );
    await expect(ended!.locator(".msg-quote b")).toHaveCount(0);
    await fold.click();
    await expect(ended!).not.toContainText("green");
  });

  test("a tap on the name opens the agent, if it's in the list", async ({
    page,
  }) => {
    await open(page);
    await tell(page, [
      { event: "stopped", agent: "a-gone", name: "gone" },
      { event: "ended", text: "Ready.", name: "\u5be9".repeat(32) },
      { event: "cut_off", name: "\u5be9".repeat(32) },
    ]);
    const [gone, long, longest] = await rows(page).all();
    await expect(gone!).toHaveText(/gone\s*stopped/);
    await expect(gone!.getByRole("button")).toHaveCount(0);
    // A long name gives way to what happened.
    const words = long!.locator("[aria-expanded] > span").first();
    await expect(words).toBeInViewport({ ratio: 1 });
    await expect(
      longest!.getByText("stopped in the middle of its work"),
    ).toBeInViewport({ ratio: 1 });
    await long!.getByTestId("notice-agent").click();
    await expect(page).toHaveURL(/\/a\/box:host\/a-2-idle/);
  });
});

test("at a desk the name leaves the cursor in that agent's field", async ({
  page,
}) => {
  await open(page);
  await tell(page, [{ event: "ended", text: "Ready." }]);
  await rows(page).getByTestId("notice-agent").click();
  await expect(page).toHaveURL(/a-2-idle/);
  await expect(page.getByTestId("composer-input")).toBeFocused();
});
