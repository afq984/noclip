import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Quick presses that are meant, and triple taps that are not (web/lit/press-guard.ts). The page's
// monotonic clock is set for each tap, so the gaps don't depend on how busy the machine is.

type Point = { x: number; y: number };
const size = { width: 390, height: 844 };

async function open(newPage: (o: object) => Promise<Page>, path: string) {
  const page = await newPage({ viewport: size, hasTouch: true });
  await page.goto(path);
  await expect(page.getByTestId("app-ready")).toBeAttached();
  await page.evaluate(() => {
    const clock = window as unknown as { at?: number };
    const now = performance.now.bind(performance);
    performance.now = () => clock.at ?? now();
  });
  return page;
}
/** Taps as if `ms` after the first tap, which is long after anything the page did itself. */
async function tapAt(page: Page, ms: number, point: Point) {
  await page.evaluate((ms) => {
    (window as unknown as { at?: number }).at = 1e7 + ms;
  }, ms);
  await page.touchscreen.tap(point.x, point.y);
}
/** The same with the mouse. */
async function clickAt(page: Page, ms: number, point: Point) {
  await page.evaluate((ms) => {
    (window as unknown as { at?: number }).at = 1e7 + ms;
  }, ms);
  await page.mouse.click(point.x, point.y);
}
const middle = async (page: Page, id: string): Promise<Point> => {
  const box = (await page.getByTestId(id).boundingBox())!;
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};
/** What reached the hub for the agent. */
const sends = (page: Page) =>
  page.evaluate(() => {
    const hub = window.__mockHub!.inspect();
    const kinds: string[] = [
      ...hub.sends.map((s) => s.request.kind),
      ...hub.chatRequests.map((r) => r.t),
    ];
    return kinds.filter((kind) => kind !== "chat.read");
  });

/** A working agent, ready for a Stop. */
async function working(newPage: (o: object) => Promise<Page>) {
  const page = await open(newPage, "/a/local/builder?mock=1&scenario=chat");
  await expect(page.locator(".chat--ask")).toHaveCount(1);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "builder", "working"),
  );
  await expect(page.getByTestId("stop")).toBeVisible();
  // Stop takes no press for the first 600 ms of work.
  await page.waitForTimeout(650);
  return page;
}

test("quick keys on the pad go, also near the edge two keys share", async ({
  newPage,
}) => {
  const page = await open(newPage, "/a/devbox/permission?mock=1&view=screen");
  await page.getByTestId("screen-keys").click();
  const pad = page.getByRole("group", { name: "Keys", exact: true });
  const edge = async (name: string, down: number) => {
    const box = (await pad
      .getByRole("button", { name, exact: true })
      .boundingBox())!;
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 + down };
  };
  const up = await edge("↑", 9);
  const under = await edge("↓", -9);
  expect(under.y - up.y).toBeLessThan(32);
  for (let i = 0; i < 6; i++) await tapAt(page, i * 100, i % 2 ? under : up);
  await expect.poll(async () => (await sends(page)).length).toBe(6);
});

test("Stop pressed again and again after Dismiss gets through", async ({
  newPage,
}) => {
  const page = await open(newPage, "/a/devbox/permission?mock=1");
  await page.evaluate(() =>
    window.__mockHub!.setStatus("devbox", "permission", "working"),
  );
  await expect(page.getByTestId("stop")).toBeVisible();
  // Stop takes no press for the first 600 ms of work.
  await page.waitForTimeout(650);
  await page.evaluate(() => window.__mockHub!.inputFailure("input_busy"));
  await page.getByTestId("stop").tap();
  const notice = page.getByTestId("input-refusal");
  await expect(notice).toBeVisible();
  await page.evaluate(() => window.__mockHub!.inputFailure());
  const before = (await sends(page)).length;
  const dismiss = (await notice
    .getByRole("button", { name: "Dismiss" })
    .boundingBox())!;
  await tapAt(page, 0, {
    x: dismiss.x + dismiss.width / 2,
    y: dismiss.y + dismiss.height / 2,
  });
  await expect(notice).toHaveCount(0);
  const stop = await middle(page, "stop");
  // The first two are the rest of a double tap on Dismiss.
  for (const ms of [200, 400]) await tapAt(page, ms, stop);
  await page.waitForTimeout(100);
  expect((await sends(page)).length).toBe(before);
  await tapAt(page, 600, stop);
  await expect.poll(async () => (await sends(page)).length).toBe(before + 1);
});

for (const target of ["stop", "composer-send"])
  test(`a triple tap on a text field does not reach ${target} as the keyboard moves it there`, async ({
    newPage,
  }) => {
    const page = await working(newPage);
    await page.getByTestId("composer-input").fill("a draft");
    await page.evaluate(() => (document.activeElement as HTMLElement).blur());
    const field = page.getByTestId("chat-text");
    await field.scrollIntoViewIfNeeded();
    const box = (await field.boundingBox())!;
    const x = (await middle(page, target)).x;
    const at = {
      x: Math.min(x, box.x + box.width - 4),
      y: box.y + box.height / 2,
    };
    // A keyboard of just the height that brings the target under the finger.
    const keyboard = Math.round((await middle(page, target)).y - at.y);
    await tapAt(page, 0, at);
    await page.setViewportSize({
      width: size.width,
      height: size.height - keyboard,
    });
    await page.waitForTimeout(100);
    expect(
      await page.evaluate(
        (at) =>
          document
            .elementFromPoint(at.x, at.y)
            ?.closest("[data-once]")
            ?.getAttribute("data-testid"),
        at,
      ),
    ).toBe(target);
    for (const ms of [250, 520]) await tapAt(page, ms, at);
    await page.waitForTimeout(150);
    expect(await sends(page)).toEqual([]);
  });

for (const [kind, path] of [
  ["messages", "/a/devbox/permission?mock=1"],
  ["chat messages", "/a/local/builder?mock=1&scenario=chat"],
  [
    "chat messages with no transcript",
    "/a/local/builder?mock=1&scenario=chat-no-transcript",
  ],
] as const)
  test(`a double tap on Cancel cancels one of two held ${kind}`, async ({
    newPage,
  }) => {
    const page = await open(newPage, path);
    // Tall enough that the transcript is shorter than the screen: a row that goes brings the
    // next one up under the finger.
    await page.setViewportSize({ width: size.width, height: 2400 });
    const cancel = page
      .getByTestId("transcript")
      .getByRole("button", { name: "Cancel", exact: true });
    await expect(page.getByTestId("composer-input")).toBeVisible();
    await page.evaluate(() => window.__mockHub!.online(false));
    // The chat has a message of its own waiting already; the two held ones come after it.
    const before = await cancel.count();
    for (const text of ["first held", "second held"]) {
      await page.getByTestId("composer-input").fill(text);
      await page.getByTestId("composer-send").click();
    }
    await expect(cancel).toHaveCount(before + 2);
    const box = (await cancel.nth(before).boundingBox())!;
    const at = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    await tapAt(page, 0, at);
    await expect(cancel).toHaveCount(before + 1);
    // The other row's button is where the first one's was.
    const next = (await cancel.nth(before).boundingBox())!;
    expect(Math.abs(next.y - box.y)).toBeLessThan(box.height / 2);
    await tapAt(page, 200, at);
    await page.waitForTimeout(150);
    await expect(cancel).toHaveCount(before + 1);
  });

for (const target of ["stop", "composer-send"])
  test(`a click just beside ${target}, then on it, counts with a mouse`, async ({
    newPage,
  }) => {
    const page = await working(newPage);
    await page.getByTestId("composer-input").fill("a draft");
    const box = (await page.getByTestId(target).boundingBox())!;
    const x = box.x + box.width / 2;
    await clickAt(page, 0, { x, y: box.y - 4 });
    expect(await sends(page)).toEqual([]);
    await clickAt(page, 300, { x, y: box.y + 8 });
    await expect.poll(async () => (await sends(page)).length).toBe(1);
  });

for (const target of ["stop", "composer-send"])
  test(`a double click with a mouse on ${target} counts once`, async ({
    newPage,
  }) => {
    const page = await working(newPage);
    await page.getByTestId("composer-input").fill("a draft");
    const at = await middle(page, target);
    await page.mouse.dblclick(at.x, at.y);
    await page.waitForTimeout(200);
    expect((await sends(page)).length).toBe(1);
  });

// A hand moves a mouse by a few pixels between the clicks of a double click.
test("a double click on Dismiss does not reach Stop as it moves under the mouse", async ({
  newPage,
}) => {
  const page = await open(newPage, "/a/devbox/permission?mock=1");
  await page.evaluate(() =>
    window.__mockHub!.setStatus("devbox", "permission", "working"),
  );
  await expect(page.getByTestId("stop")).toBeVisible();
  // Stop takes no press for the first 600 ms of work.
  await page.waitForTimeout(650);
  await page.evaluate(() => window.__mockHub!.inputFailure("input_busy"));
  await page.getByTestId("stop").click();
  const notice = page.getByTestId("input-refusal");
  await expect(notice).toBeVisible();
  await page.evaluate(() => window.__mockHub!.inputFailure());
  const before = (await sends(page)).length;
  const dismiss = (await notice
    .getByRole("button", { name: "Dismiss" })
    .boundingBox())!;
  const at = {
    x: dismiss.x + dismiss.width / 2,
    y: dismiss.y + dismiss.height / 2,
  };
  await clickAt(page, 0, at);
  await expect(notice).toHaveCount(0);
  const second = { x: at.x + 3, y: at.y + 3 };
  expect(
    await page.evaluate(
      (at) =>
        document
          .elementFromPoint(at.x, at.y)
          ?.closest("[data-once]")
          ?.getAttribute("data-testid"),
      second,
    ),
  ).toBe("stop");
  await clickAt(page, 200, second);
  await page.waitForTimeout(100);
  expect((await sends(page)).length).toBe(before);
});
