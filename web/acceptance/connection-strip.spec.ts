import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What a lost connection moves and says (tasks/first-day-ux-6.md, 5 and 6).

const strip = (page: Page) => page.getByTestId("connection-state");
async function open(page: Page) {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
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
  const row = page.locator(
    '.machine-groups [data-agent="box:host/a-6-working"]',
  );
  const age = row.locator("hub-age");
  await expect(age).toHaveText(/^[0-9]+s$/);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(strip(page)).toContainText(
    /Offline since \d\d:\d\d · showing saved state/,
  );
  // The ages stay: the strip has said what there is to say.
  await expect(age).toHaveText(/^[0-9]+s$/);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(strip(page)).toHaveCount(0);
});

test("a device that is offline says so at once", async ({ page }) => {
  await open(page);
  await page.context().setOffline(true);
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(strip(page)).toContainText("Offline since", { timeout: 1000 });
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
