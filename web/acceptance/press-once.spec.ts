import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// What can't be undone outside the cards (`data-once`): Stop, the composer's Send, Cancel. A
// double tap on a text field must not reach one as the keyboard moves it under the finger, and a
// deliberate press must count the first time.

const size = { width: 390, height: 844 };

async function open(newPage: (o: object) => Promise<Page>, touch = true) {
  const page = await newPage({ viewport: size, hasTouch: touch });
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  await expect(page.locator(".chat--ask")).toHaveCount(1);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "builder", "working"),
  );
  await expect(page.getByTestId("stop")).toBeVisible();
  // Stop takes no press for the first 600 ms of work.
  await page.waitForTimeout(650);
  return page;
}

/** Everything that reached the hub and can't be taken back. */
const acted = (page: Page) =>
  page.evaluate(() => {
    const hub = window.__mockHub!.inspect();
    return [
      ...hub.sends.map((s) => s.request.kind),
      ...hub.chatRequests.map((r) => r.t),
      ...[...document.querySelectorAll(".chat-answer-receipt")].map(
        () => "chat.answer",
      ),
    ].filter((kind) => kind !== "chat.read");
  });

const fields = ["composer-input", "chat-text"] as const;
/** How far in from the field's left the two taps are. */
const places = [
  ["right", (width: number) => width - 30],
  ["middle right", (width: number) => width - 125],
  ["middle", (width: number) => width / 2],
] as const;
const heights = Array.from({ length: 25 }, (_, i) => 40 + i * 16);

for (const id of fields)
  for (const [where, along] of places)
    test(`a double tap on the ${where} of ${id} does nothing that can't be undone, whatever the keyboard's height`, async ({
      newPage,
    }) => {
      test.setTimeout(150_000);
      const bad: string[] = [];
      const reached = new Set<string>();
      for (const keyboard of heights) {
        const page = await open(newPage);
        await page.getByTestId("composer-input").fill("a draft");
        await page.evaluate(() =>
          (document.activeElement as HTMLElement).blur(),
        );
        const field = page.getByTestId(id);
        await field.scrollIntoViewIfNeeded();
        const box = (await field.boundingBox())!;
        const at = { x: box.x + along(box.width), y: box.y + box.height / 2 };
        await page.touchscreen.tap(at.x, at.y);
        await page.setViewportSize({
          width: size.width,
          height: size.height - keyboard,
        });
        await page.waitForTimeout(30);
        const under = await page.evaluate((at) => {
          const once = document
            .elementFromPoint(at.x, at.y)
            ?.closest("[data-once]");
          return (
            once &&
            (once.getAttribute("data-testid") || once.textContent!.trim())
          );
        }, at);
        if (under) reached.add(under);
        await page.touchscreen.tap(at.x, at.y);
        await page.waitForTimeout(120);
        const did = await acted(page);
        if (did.length) bad.push(`${keyboard}: ${did}`);
        await page.context().close();
      }
      expect(bad, "keyboard height: what the second tap did").toEqual([]);
      // Not for want of anything to hit.
      if (id === "chat-text" && where === "right")
        expect([...reached]).toEqual(
          expect.arrayContaining(["stop", "composer-send"]),
        );
      if (id === "chat-text" && where === "middle right")
        expect([...reached]).toContain("Cancel");
      if (id === "composer-input" && where === "right")
        expect([...reached]).toContain("composer-send");
    });

for (const touch of [true, false]) {
  const by = touch ? "touch" : "mouse";
  const press = (page: Page, id: string) =>
    touch ? page.getByTestId(id).tap() : page.getByTestId(id).click();

  for (const id of fields)
    test(`Stop works at once after typing in ${id}, by ${by}`, async ({
      newPage,
    }) => {
      const page = await open(newPage, touch);
      await press(page, id);
      await page.keyboard.type("hold on");
      await press(page, "stop");
      await expect.poll(() => acted(page)).toEqual(["interrupt"]);
    });

  test(`Stop works at once after Send, by ${by}`, async ({ newPage }) => {
    const page = await open(newPage, touch);
    await page.getByTestId("composer-input").fill("one more thing");
    await press(page, "composer-send");
    await press(page, "stop");
    await expect.poll(async () => (await acted(page)).length).toBe(2);
    expect(await acted(page)).toContain("interrupt");
  });
}

test("Stop counts though the transcript moves under the finger", async ({
  newPage,
}) => {
  const page = await open(newPage, false);
  const box = (await page.getByTestId("stop").boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.getByTestId("transcript").evaluate((el) => {
    el.scrollTop -= 6;
  });
  await page.waitForTimeout(100);
  await page.mouse.up();
  await expect.poll(() => acted(page)).toEqual(["interrupt"]);
});

test("Stop still works by keyboard", async ({ newPage }) => {
  const page = await open(newPage, false);
  await page.getByTestId("stop").focus();
  await page.keyboard.press("Enter");
  await expect.poll(() => acted(page)).toEqual(["interrupt"]);
});
