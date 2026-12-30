import { test, expect, type Page } from "../shared/browser-test.ts";

// A trace's DOM snapshots of this long transcript, taken around every wheel step, cost several
// times the step. A failure's trace still has its actions, screenshots and console.
test.use({ trace: { mode: "retain-on-failure", snapshots: false } });

// Wait for native wheel delivery, Lit child updates and ResizeObserver corrections.
async function settle(page: Page) {
  await page.evaluate(async () => {
    for (let frame = 0; frame < 4; frame++)
      await new Promise<void>((resolve) =>
        requestAnimationFrame(() => resolve()),
      );
  });
}
async function snapshot(page: Page) {
  return page.evaluate(() => {
    const log = document.querySelector<HTMLElement>(
      '[data-testid="transcript"]',
    )!;
    const edge = log.getBoundingClientRect();
    const element = [
      ...log.querySelectorAll<HTMLElement>("[data-event-id]"),
    ].find((element) => {
      if (element.closest("details:not([open]) > :not(summary)")) return false;
      const rect = element.getBoundingClientRect();
      return rect.height > 0 && rect.bottom > edge.top;
    });
    if (!element) throw Error("No rendered event at the viewport");
    const rect = element.getBoundingClientRect();
    return {
      id: element.dataset.eventId!,
      top: rect.top - edge.top,
      bottom: rect.bottom - edge.top,
      height: log.clientHeight,
      scrollTop: log.scrollTop,
      remaining: log.scrollHeight - log.clientHeight - log.scrollTop,
    };
  });
}
async function displacement(
  page: Page,
  before: Awaited<ReturnType<typeof snapshot>>,
) {
  return page.evaluate((before) => {
    const log = document.querySelector<HTMLElement>(
      '[data-testid="transcript"]',
    )!;
    const element = [
      ...log.querySelectorAll<HTMLElement>("[data-event-id]"),
    ].find(
      (element) =>
        element.dataset.eventId === before.id &&
        !element.closest("details:not([open]) > :not(summary)") &&
        element.getBoundingClientRect().height > 0,
    );
    return element
      ? element.getBoundingClientRect().top -
          log.getBoundingClientRect().top -
          before.top
      : null;
  }, before);
}
async function checkMovement(
  page: Page,
  before: Awaited<ReturnType<typeof snapshot>>,
  delta: number,
) {
  const moved = await displacement(page, before);
  if (moved === null) {
    expect(
      before.bottom - delta <= 0 || before.top - delta >= before.height,
      `anchor ${before.id} disappeared before native scrolling could remove it`,
    ).toBe(true);
    return { deviation: 0, movement: Math.abs(delta) };
  }
  // A streamed event can grow after it has naturally scrolled out. In that
  // case the next visible event becomes the anchor, as the invariant permits.
  const expectedExit =
    before.bottom - delta <= 0 || before.top - delta >= before.height;
  const exited =
    expectedExit &&
    (await page.evaluate((id) => {
      const log = document.querySelector<HTMLElement>(
        '[data-testid="transcript"]',
      )!;
      const element = [
        ...log.querySelectorAll<HTMLElement>("[data-event-id]"),
      ].find((element) => element.dataset.eventId === id);
      if (!element) return true;
      const rect = element.getBoundingClientRect(),
        edge = log.getBoundingClientRect();
      return rect.bottom <= edge.top || rect.top >= edge.bottom;
    }, before.id));
  const deviation = exited ? 0 : Math.abs(moved + delta);
  if (deviation > 8)
    console.log(
      JSON.stringify({
        before,
        after: await snapshot(page),
        delta,
        moved,
        deviation,
      }),
    );
  expect(deviation, `anchor ${before.id}, delta ${delta}`).toBeLessThanOrEqual(
    8,
  );
  expect(Math.abs(moved)).toBeLessThanOrEqual(150);
  return { deviation, movement: Math.abs(moved) };
}
async function expectStationary(
  page: Page,
  before: Awaited<ReturnType<typeof snapshot>>,
) {
  const moved = await displacement(page, before);
  expect(moved, `anchor ${before.id} must remain rendered`).not.toBeNull();
  expect(Math.abs(moved!)).toBeLessThanOrEqual(1);
}
async function open(
  page: Page,
  paged: boolean | "threshold" | "growing" = false,
) {
  await page.goto(
    `/a/box:host/a-2-idle?mock=1&scenario=${paged === "growing" ? "scroll-growing" : paged === "threshold" ? "scroll-threshold" : paged ? "scroll-paged" : "scroll"}`,
  );
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await expect
    .poll(() => page.getByTestId("transcript").getAttribute("data-event-count"))
    .not.toBe("0");
  await settle(page);
  await expect
    .poll(async () => (await snapshot(page)).remaining)
    .toBeLessThan(2);
  const log = page.getByTestId("transcript");
  const box = (await log.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
}

for (const viewport of [
  { width: 1440, height: 900 },
  { width: 390, height: 844 },
]) {
  test.describe(`${viewport.width}×${viewport.height} transcript anchoring`, () => {
    test.use({ viewport });
    test("native wheel continuity from bottom to top and back", async ({
      page,
    }, info) => {
      test.setTimeout(240_000);
      await open(page);
      // A few expanded tools remain expanded while traversing their whole turn.
      await page
        .locator(".folded-steps")
        .last()
        .evaluate((details) => {
          (details as HTMLDetailsElement).open = true;
        });
      // Counted from the end as each is clicked: the window narrows to the turns near the
      // viewport a moment after opening, so earlier rows leave the page.
      for (const index of [-2, -1])
        await page
          .getByTestId("tool-toggle")
          .nth(index)
          .evaluate((button) => (button as HTMLButtonElement).click());
      await settle(page);
      let worst = 0,
        largest = 0,
        steps = 0;
      for (const direction of [-1, 1]) {
        let reached = false;
        for (let step = 0; step < 1200; step++) {
          const before = await snapshot(page);
          const distance = direction < 0 ? before.scrollTop : before.remaining;
          if (distance < 1) {
            reached = true;
            break;
          }
          const delta = direction * Math.min(100, distance);
          await page.mouse.wheel(0, direction * 100);
          await settle(page);
          const { deviation, movement } = await checkMovement(
            page,
            before,
            delta,
          );
          worst = Math.max(worst, deviation);
          largest = Math.max(largest, movement);
          steps++;
        }
        expect(reached, `reached ${direction < 0 ? "top" : "bottom"}`).toBe(
          true,
        );
      }
      const measurements = {
        viewport,
        steps,
        worstDeviation: worst,
        largestMovement: largest,
      };
      console.log(JSON.stringify(measurements));
      await info.attach("scroll-measurements", {
        body: JSON.stringify(measurements),
        contentType: "application/json",
      });
    });

    test("native wheel reaches the end of a huge working turn growing every 200 ms", async ({
      page,
    }, info) => {
      test.setTimeout(180_000);
      await open(page, "growing");
      await expect(page.locator(".working-row")).toBeVisible();
      const group = page.locator(".folded-steps").last();
      await expect(group.locator(":scope > summary")).toContainText(
        "240 steps",
      );
      const log = page.getByTestId("transcript");
      await log.evaluate((log) => {
        log.scrollTop = (log.scrollHeight - log.clientHeight) / 2;
      });
      await settle(page);
      await expect(page.getByTestId("jump-latest")).toBeVisible();
      const initialCount = Number(await log.getAttribute("data-event-count"));
      const timer = await page.evaluate(() =>
        window.setInterval(
          () => window.__mockHub!.growTurn("box:host", "claude/a-2-idle"),
          200,
        ),
      );
      let worst = 0,
        largest = 0,
        steps = 0,
        reached = false;
      try {
        for (; steps < 1000; steps++) {
          const before = await snapshot(page);
          if (steps && steps % 100 === 0)
            console.log(
              JSON.stringify({
                growingProgress: true,
                viewport,
                steps,
                remaining: before.remaining,
              }),
            );
          if (before.remaining < 1) {
            reached = true;
            break;
          }
          const delta = Math.min(100, before.remaining);
          await page.mouse.wheel(0, 100);
          await settle(page);
          const { deviation, movement } = await checkMovement(
            page,
            before,
            delta,
          );
          worst = Math.max(worst, deviation);
          largest = Math.max(largest, movement);
        }
        expect(reached).toBe(true);
        expect(steps).toBeGreaterThan(10);
        await expect(page.getByTestId("jump-latest")).toHaveCount(0);
        expect(
          await page.evaluate(
            () => document.querySelector("hub-transcript")!.following,
          ),
        ).toBe(true);
        await expect
          .poll(async () => Number(await log.getAttribute("data-event-count")))
          .toBeGreaterThan(initialCount + 10);
        // Prove following stays at the end through another live append.
        const count = Number(await log.getAttribute("data-event-count"));
        await expect
          .poll(async () => Number(await log.getAttribute("data-event-count")))
          .toBeGreaterThan(count);
        await settle(page);
        expect((await snapshot(page)).remaining).toBeLessThan(2);
      } finally {
        await page.evaluate((timer) => clearInterval(timer), timer);
      }
      const measurements = {
        viewport,
        growing: true,
        steps,
        worstDeviation: worst,
        largestMovement: largest,
      };
      console.log(JSON.stringify(measurements));
      await info.attach("growing-scroll-measurements", {
        body: JSON.stringify(measurements),
        contentType: "application/json",
      });
    });

    test("a live append 30 px from the end does not enable following early", async ({
      page,
    }) => {
      await open(page, "growing");
      const log = page.getByTestId("transcript");
      await log.evaluate((log) => {
        log.scrollTop = log.scrollHeight - log.clientHeight - 130;
      });
      await settle(page);
      const before = await snapshot(page);
      await page.mouse.wheel(0, 100);
      await settle(page);
      await checkMovement(page, before, 100);
      await expect(page.getByTestId("jump-latest")).toBeVisible();
      expect((await snapshot(page)).remaining).toBeCloseTo(30, 0);
      const afterWheel = await snapshot(page);
      await page.evaluate(() =>
        window.__mockHub!.growTurn("box:host", "claude/a-2-idle"),
      );
      await settle(page);
      await expectStationary(page, afterWheel);
      await page.mouse.wheel(0, 100);
      await settle(page);
      await checkMovement(page, afterWheel, 30);
      await expect(page.getByTestId("jump-latest")).toHaveCount(0);
      expect((await snapshot(page)).remaining).toBeLessThan(2);
    });

    test("loading earlier across the virtualization threshold preserves content", async ({
      page,
    }) => {
      await open(page, "threshold");
      await expect(page.getByTestId("transcript")).toHaveAttribute(
        "data-event-count",
        "100",
      );
      await page.mouse.wheel(0, -500);
      await settle(page);
      const before = await snapshot(page);
      await page
        .getByRole("button", { name: "Load earlier messages" })
        .evaluate((button) => (button as HTMLButtonElement).click());
      // The page before this one is steps alone: the one with messages is read with it.
      await expect(page.getByTestId("transcript")).toHaveAttribute(
        "data-event-count",
        "300",
      );
      await settle(page);
      await expectStationary(page, before);
    });

    test("prepends, live appends, page reset and details preserve the visible event; following and Latest work", async ({
      page,
    }) => {
      test.setTimeout(60_000);
      await open(page, true);
      await page.mouse.wheel(0, -500);
      await settle(page);
      await expect(page.getByTestId("jump-latest")).toBeVisible();
      const before = await snapshot(page);
      // Invoke the actual Load earlier action without click auto-scrolling to it.
      await page
        .getByRole("button", { name: "Load earlier messages" })
        .evaluate((button) => (button as HTMLButtonElement).click());
      await settle(page);
      await expectStationary(page, before);
      const append = () =>
        page.evaluate(() =>
          window.__mockHub!.append(
            "box:host",
            "claude/a-2-idle",
            "Live scroll preservation probe",
          ),
        );
      await append();
      await settle(page);
      await expectStationary(page, before);
      await page.evaluate(() =>
        window.__mockHub!.resetPage("box:host", "claude/a-2-idle"),
      );
      await settle(page);
      await expectStationary(page, before);

      // Pick a folded group in a rendered overscan turn wholly above the viewport.
      const group = await page
        .getByTestId("transcript")
        .evaluateHandle((log) => {
          const top = log.getBoundingClientRect().top;
          return [...log.querySelectorAll<HTMLDetailsElement>(".folded-steps")]
            .reverse()
            .find((group) => group.getBoundingClientRect().bottom < top);
        });
      expect(await group.evaluate((group) => !!group)).toBe(true);
      for (const expanded of [true, false]) {
        const before = await snapshot(page);
        await group.evaluate((group, expanded) => {
          group!.open = expanded;
        }, expanded);
        await settle(page);
        await expectStationary(page, before);
      }
      await page.getByTestId("jump-latest").click();
      await settle(page);
      await expect
        .poll(async () => (await snapshot(page)).remaining)
        .toBeLessThan(2);
      await append();
      await settle(page);
      await expect
        .poll(async () => (await snapshot(page)).remaining)
        .toBeLessThan(2);
      await expect(page.getByTestId("jump-latest")).toHaveCount(0);
      // The transcript keeps native keyboard scrolling as well.
      await page.getByTestId("transcript").focus();
      await page.keyboard.press("PageUp");
      await settle(page);
      await expect(page.getByTestId("jump-latest")).toBeVisible();
    });
  });
}
