import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// The small ones of tasks/first-day-ux-5.md.

const agent = async (page: Page, term: string) => {
  await page.goto(`/a/box:host/${term}?mock=1&scenario=box-host-mixed`);
  await expect(page.getByTestId("composer-input")).toBeVisible();
};

test("a move to the end that more came under doesn't count as scrolling away", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 600 });
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const log = page.getByTestId("transcript");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await log.evaluate((el) => {
    el.scrollTop -= 200;
  });
  await expect(page.getByTestId("jump-latest")).toBeVisible();
  // More comes under the end before the move's own scroll event is told: a listener that hears
  // the event first puts it there.
  await log.evaluate((el) => {
    el.addEventListener(
      "scroll",
      () => {
        const more = document.createElement("div");
        more.style.height = "300px";
        el.querySelector(".col")!.append(more);
      },
      { capture: true, once: true },
    );
  });
  await page.locator("hub-transcript").evaluate((host) => {
    (host as HTMLElement & { latest(): void }).latest();
  });
  await expect
    .poll(() =>
      log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop),
    )
    .toBeLessThanOrEqual(1);
  await expect(page.getByTestId("jump-latest")).toHaveCount(0);
});

test("the field says the same whatever the agent is called", async ({
  page,
}) => {
  await agent(page, "a-2-idle");
  await expect(page.getByTestId("composer-input")).toHaveAttribute(
    "placeholder",
    "Message the agent…",
  );
});
