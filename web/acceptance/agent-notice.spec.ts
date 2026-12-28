import { test, expect } from "../shared/browser-test.ts";
import type { Locator, Page } from "@playwright/test";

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
        ([notice, words]) =>
          new RegExp(
            `^\\s*${words.replaceAll(" ", "\\s+")}\\s*${(notice.text ?? "").replaceAll(".", "\\.")}\\s*›?\\s*$`,
          ),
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
      {
        event: "ended",
        text: "**Done** with `ls`.\n\n- <b>All</b> green\n- Nothing else",
      },
      { event: "stopped" },
    ]);
    const [ended, stopped] = await rows(page).all();
    await expect(ended!).not.toContainText("green");
    await expect(stopped!.locator("[aria-expanded]")).toHaveCount(0);
    const fold = ended!.getByRole("button", {
      name: "helper finished: Done with ls.",
    });
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await fold.click();
    // Drawn like a subagent's report, and as it was written when asked for.
    const report = ended!.locator(".report");
    await expect(report.locator("strong")).toHaveText("Done");
    await expect(report.locator("li").first()).toHaveText("<b>All</b> green");
    await report.getByRole("button", { name: "Show original" }).click();
    expect(await report.locator("pre").textContent()).toContain(
      "**Done** with `ls`.\n\n- <b>All</b> green",
    );
    await report.getByRole("button", { name: "Hide original" }).click();
    await expect(report.locator("strong")).toHaveText("Done");
    await fold.click();
    await expect(ended!).not.toContainText("green");
  });

  test("a name and what happened to it read as one block", async ({ page }) => {
    await open(page);
    await tell(page, [
      {
        event: "ended",
        text: "Everything is as it should be, nothing was changed.",
        name: "Codex: review the adapter",
      },
      { event: "failed", name: "s" },
    ]);
    const [long, short] = await rows(page).all();
    // The box of the letters themselves, not of what holds them.
    const letters = (words: Locator) =>
      words.evaluate((e) => {
        const range = document.createRange();
        range.selectNodeContents(e);
        const { left, right, top, bottom } = range.getBoundingClientRect();
        return { left, right, top, bottom };
      });
    // Too long to share the line: what happened stands close below, on one edge.
    const fold = long!.locator("[aria-expanded]");
    const name = await letters(long!.locator(".agent-notice-name bdi"));
    const what = await letters(fold.locator("> span").first());
    expect(what.top - name.bottom).toBeGreaterThanOrEqual(0);
    expect(what.top - name.bottom).toBeLessThanOrEqual(12);
    expect(Math.abs(what.left - name.left)).toBeLessThanOrEqual(1);
    // Each still takes its own tap: the name opens the agent, the words unfold.
    const under = ({ left, right, top, bottom }: typeof name) =>
      page.evaluate(
        ([x, y]) =>
          document.elementFromPoint(x!, y!)!.closest("button")!.className,
        [(left + right) / 2, (top + bottom) / 2],
      );
    expect(await under(name)).toBe("agent-notice-name");
    expect(await under(what)).toBe("agent-notice-fold");
    // A short name has its words a space away, and can still be tapped.
    const s = await letters(short!.locator(".agent-notice-name bdi"));
    const after = await letters(short!.getByText("didn't start"));
    expect(Math.abs(after.top - s.top)).toBeLessThanOrEqual(1);
    expect(after.left - s.right).toBeGreaterThan(0);
    expect(after.left - s.right).toBeLessThanOrEqual(8);
    const target = await short!.getByRole("button").boundingBox();
    expect(target!.width).toBeGreaterThanOrEqual(44);
    expect(target!.height).toBeGreaterThanOrEqual(44);
    expect(await under(s)).toBe("agent-notice-name");
  });

  test("a tap on the name opens the agent, if it's in the list", async ({
    page,
  }) => {
    await open(page);
    await tell(page, [
      { event: "stopped", agent: "a-gone", name: "gone" },
      { event: "ended", text: "Ready.", name: "\u5be9".repeat(32) },
      { event: "cut_off", name: "\u5be9".repeat(32) },
      { event: "stopped", name: "a" },
      // Words a newer hub may use, which are also names of every object's own workings.
      { event: "toString" },
      { event: "__proto__" },
    ]);
    const [gone, long, longest, short, odd, odder] = await rows(page).all();
    for (const unknown of [odd!, odder!])
      await expect(unknown).toHaveText(/^\s*Notice about\s+helper\s*$/);
    const target = await short!.getByRole("button").boundingBox();
    expect(target!.width).toBeGreaterThanOrEqual(44);
    expect(target!.height).toBeGreaterThanOrEqual(44);
    await expect(gone!).toHaveText(/gone\s*stopped/);
    await expect(gone!.getByRole("button")).toHaveCount(0);
    // A name longer than the line is cut; what happened goes under it.
    const words = long!.locator("[aria-expanded] > span").first();
    await expect(words).toBeInViewport({ ratio: 1 });
    await expect(
      longest!.getByText("stopped in the middle of its work"),
    ).toBeInViewport({ ratio: 1 });
    await long!.getByRole("button", { name: /^Open \u5be9+$/ }).click();
    await expect(page).toHaveURL(/\/a\/box:host\/a-2-idle/);
  });
});

test("in a narrow window with large text the words wrap and the name stays whole", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 700 });
  await open(page);
  await page.evaluate(() => (document.documentElement.style.fontSize = "24px"));
  await tell(
    page,
    each.map(([notice]) => notice),
  );
  await expect(rows(page)).toHaveCount(each.length);
  for (const row of await rows(page).all()) {
    const name = row.locator(".agent-notice-name");
    await name.scrollIntoViewIfNeeded();
    await expect(name).toBeInViewport({ ratio: 1 });
    expect(
      await name.evaluate((e) => e.scrollWidth - e.clientWidth),
    ).toBeLessThanOrEqual(0);
    expect(
      await row.evaluate((e) => e.scrollWidth - e.clientWidth),
    ).toBeLessThanOrEqual(0);
  }
});

test("Jump to prompt lists no notice", async ({ page }) => {
  await open(page);
  await page.evaluate(() =>
    window.__mockHub!.append("box:host", "claude/a-6-working", "My own words"),
  );
  await tell(page, [{ event: "ended", text: "Section 1 is built." }]);
  await expect(rows(page)).toHaveCount(1);
  await page.getByRole("button", { name: "More" }).click();
  const prompts = page.locator(".prompt-row");
  await expect(prompts.filter({ hasText: "My own words" })).toHaveCount(1);
  await expect(prompts.filter({ hasText: "Section 1" })).toHaveCount(0);
});

test("notices stand together in a long conversation too", async ({ page }) => {
  await open(page);
  // Enough for the transcript to draw it by prompt turns.
  await page.evaluate(() => {
    for (let i = 0; i < 170; i++)
      window.__mockHub!.append("box:host", "claude/a-6-working", `Prompt ${i}`);
  });
  await tell(page, [{ event: "stopped" }, { event: "interrupted" }]);
  await expect(rows(page)).toHaveCount(2);
  const [first, second] = await Promise.all(
    (await rows(page).all()).map((row) => row.boundingBox()),
  );
  expect(second!.y - first!.y).toBeLessThanOrEqual(45);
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
