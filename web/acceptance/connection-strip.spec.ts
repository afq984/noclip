import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What a lost connection moves and says (tasks/first-day-ux-6.md, 5 and 6).

const strip = (page: Page) => page.getByTestId("connection-state");
async function open(page: Page) {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
}

test("a short break moves nothing, and a longer one says since when", async ({
  page,
}) => {
  await open(page);
  // A hub's restart: the strip never comes.
  const came = await page.evaluate(async () => {
    let came = false;
    const watch = new MutationObserver(() => {
      came ||= !!document.querySelector('[data-testid="connection-state"]');
    });
    watch.observe(document.body, { childList: true, subtree: true });
    window.__mockHub!.online(false);
    await new Promise((done) => setTimeout(done, 1000));
    window.__mockHub!.online(true);
    await new Promise((done) => setTimeout(done, 1500));
    watch.disconnect();
    return came;
  });
  expect(came).toBe(false);
  const row = page.locator('.machine-groups [data-agent="devbox/permission"]');
  const before = await row.innerText();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(strip(page)).toContainText(
    /Offline since \d\d:\d\d · showing saved state/,
  );
  // The ages stay: the strip has said what there is to say.
  await expect(row).toHaveText(before, { useInnerText: true });
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(strip(page)).toHaveCount(0);
});

test("a device that is offline says so at once", async ({ page }) => {
  await open(page);
  await page.context().setOffline(true);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(strip(page)).toContainText("Offline since", { timeout: 1000 });
});

test("back from Screen the reader's row is where it was, strip and all", async ({
  page,
}) => {
  await open(page);
  const log = page.getByTestId("transcript");
  await expect(log).toContainText("work done");
  // So far that the first row, which grows below, isn't the one that's held.
  await log.evaluate(
    (el) => (el.scrollTop = (el.scrollHeight - el.clientHeight) * 0.6),
  );
  const line = await log.evaluateHandle((el) => {
    const { top, height } = el.getBoundingClientRect();
    return [...el.querySelectorAll("[data-event-id]")].find((row) => {
      const at = row.getBoundingClientRect();
      return at.height > 0 && at.top > top + height / 3;
    })!;
  });
  // How far down the transcript the row stands.
  const offset = () =>
    line.evaluate(
      (row) =>
        row.getBoundingClientRect().top -
        row.closest('[data-testid="transcript"]')!.getBoundingClientRect().top,
    );
  await page.waitForTimeout(100);
  const before = await offset();
  await page.getByRole("button", { name: "Screen", exact: true }).click();
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(strip(page)).toBeVisible();
  // What's above the row grows meanwhile.
  await log.evaluate((el) => {
    const first = el.querySelector<HTMLElement>("[data-event-id]")!;
    first.style.display = "block";
    first.style.paddingTop = "200px";
  });
  await page.getByRole("button", { name: "Transcript", exact: true }).click();
  await expect
    .poll(async () => Math.abs((await offset()) - before))
    .toBeLessThan(2);
});

for (const scheme of ["light", "dark"] as const)
  test(`the strip isn't amber, which would say that something waits, ${scheme}`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await open(page);
    await page.evaluate(() => window.__mockHub!.online(false));
    await expect(strip(page)).toBeVisible({ timeout: 15_000 });
    const colours = await strip(page).evaluate((element) => {
      const of = (value: string) => {
        const probe = document.body.appendChild(document.createElement("i"));
        probe.style.color = value;
        const colour = getComputedStyle(probe).color;
        probe.remove();
        return colour;
      };
      const style = getComputedStyle(element);
      return {
        // A solid ground of the page's own colour, under a grey tint.
        ground: style.backgroundColor === of("var(--bg-content)"),
        words: style.color === of("var(--text)"),
        amber: `${style.backgroundImage} ${style.backgroundColor}`.includes(
          of("var(--attention-solid)"),
        ),
      };
    });
    expect(colours).toEqual({ ground: true, words: true, amber: false });
  });
