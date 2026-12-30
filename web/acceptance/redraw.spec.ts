import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

const grows = '[data-event-id="u-900000000:0"]';

/** A conversation long enough to be shown through a window of turns, and `write`, which adds a
 * paragraph to its last entry as a hub does while the agent writes. */
async function open(page: Page) {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await page.evaluate(() => {
    const view = document.querySelector("hub-transcript")!;
    const model = view.model as unknown as {
      opened: { m: string; key: string };
      receive(message: object): void;
    };
    const { m, key } = model.opened;
    const events: object[] = [];
    let at = 0;
    const add = (event: object) =>
      events.push({ id: `${(at += 500)}:0`, uid: `u-${at}:0`, ...event });
    for (let turn = 0; turn < 30; turn++) {
      add({ kind: "user", source: "prompt", text: `Part ${turn}` });
      for (let k = 0; k < 3; k++) {
        const callId = `c${turn}-${k}`;
        const call = { callId, name: "Bash", tool: "exec", title: "Run" };
        add({ kind: "call", ...call, command: { text: "go test ./..." } });
        add({ kind: "result", callId, status: "ok", text: "ok", lines: 1 });
      }
      add({ kind: "text", text: "Some words about it. ".repeat(20) });
    }
    model.receive({
      t: "conv.page",
      m,
      key,
      stream: { key, gen: "g2", pv: "p2" },
      liveness: { state: "live" },
      events,
      start: "k:g2:1",
      cursor: "live:0",
      fromStart: true,
      more: false,
      reset: { reason: "replaced" },
    });
    let text = "";
    let n = 0;
    (window as unknown as { write(): void }).write = () => {
      text += `Paragraph ${++n}.\n\n`;
      const event = {
        id: "900000000:0",
        uid: "u-900000000:0",
        kind: "text",
        text,
      };
      model.receive({
        t: "conv.events",
        m,
        key,
        events: [event],
        cursor: `live:${n}`,
      });
    };
  });
  await expect(page.locator("[data-turn]").last()).toContainText("Part 29");
  await write(page);
  await expect(page.locator(`${grows} p`)).toHaveCount(1);
}
/** One more paragraph, and time for what follows: the scroll, its event and the measuring. */
async function write(page: Page) {
  await page.evaluate(async () => {
    (window as unknown as { write(): void }).write();
    for (let frame = 0; frame < 4; frame++)
      await new Promise((done) => requestAnimationFrame(done));
  });
}
const below = (page: Page) =>
  page
    .getByTestId("transcript")
    .evaluate((log) => log.scrollHeight - log.clientHeight - log.scrollTop);

test("text that grows builds nothing else again", async ({ page }) => {
  await open(page);
  await write(page);
  await page.evaluate((grows) => {
    const seen = { elsewhere: [] as string[], reads: 0 };
    (window as unknown as { seen: typeof seen }).seen = seen;
    // What a step group's summary counts failures by: read only when the group is built. Not
    // the call's `tool`, which is also read to tell which events make a group.
    const result = [...document.querySelectorAll("hub-event")]
      .map((element) => element.result)
      .findLast((result) => !!result)!;
    Object.defineProperty(result, "status", {
      get: () => (seen.reads++, "ok"),
    });
    new MutationObserver((records) => {
      for (const record of records) {
        if ((record.target as Element).closest?.(grows)) continue;
        for (const node of [...record.addedNodes, ...record.removedNodes])
          if (node instanceof Element) seen.elsewhere.push(node.className);
      }
    }).observe(document.querySelector("[data-testid=transcript]")!, {
      childList: true,
      subtree: true,
    });
  }, grows);
  for (let i = 0; i < 3; i++) await write(page);
  await expect(page.locator(`${grows} p`)).toHaveCount(5);
  expect(
    await page.evaluate(() => (window as unknown as { seen: object }).seen),
  ).toEqual({ elsewhere: [], reads: 0 });
  await expect.poll(() => below(page)).toBeLessThanOrEqual(1);
});

test("the height is asked for once the new text is in", async ({ page }) => {
  await open(page);
  await page.getByTestId("transcript").evaluate((log, grows) => {
    const asked: number[] = [];
    (window as unknown as { asked: number[] }).asked = asked;
    const height = Object.getOwnPropertyDescriptor(
      Element.prototype,
      "scrollHeight",
    )!.get!;
    Object.defineProperty(log, "scrollHeight", {
      get() {
        asked.push(log.querySelectorAll(`${grows} p`).length);
        return height.call(log) as number;
      },
    });
  }, grows);
  await write(page);
  const asked = await page.evaluate(
    () => (window as unknown as { asked: number[] }).asked,
  );
  expect(asked.length).toBeGreaterThan(0);
  // Never while the entry still had one paragraph: that would lay the page out twice.
  expect(asked.filter((paragraphs) => paragraphs !== 2)).toEqual([]);
  await expect.poll(() => below(page)).toBeLessThanOrEqual(1);
});

test("Latest after reading far back shows the end, and writing goes on there", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("transcript").evaluate((log) => (log.scrollTop = 0));
  await expect(page.locator("[data-turn]").first()).toContainText("Part 0");
  const where = () =>
    page.getByTestId("transcript").evaluate((log) => log.scrollTop);
  const before = await where();
  await write(page);
  expect(await where()).toBe(before);
  await page.getByTestId("jump-latest").click();
  await write(page);
  await expect(page.locator(`${grows} p`)).toHaveCount(3);
  await expect.poll(() => below(page)).toBeLessThanOrEqual(1);
});

/** Turns for a conversation: a prompt and an answer each, of which `virtual` wants over 150. */
function talk(name: string, from: number, to: number) {
  return Array.from({ length: (to - from) * 6 }, (_, i) => {
    const turn = from + Math.floor(i / 6);
    return {
      id: `${(from * 6 + i + 1) * 500}:0`,
      uid: `u-${(from * 6 + i + 1) * 500}:0`,
      ...(i % 6
        ? { kind: "text", text: `${name} answer ${turn}.` }
        : { kind: "user", source: "prompt", text: `${name} part ${turn}` }),
    };
  });
}
/** A page of the conversation that's open, or more of it. */
async function hears(
  page: Page,
  type: "conv.page" | "conv.events",
  events: object[],
) {
  await page.evaluate(
    ({ type, events }) => {
      const model = document.querySelector("hub-transcript")!
        .model as unknown as {
        opened: { m: string; key: string };
        receive(message: object): void;
      };
      const { m, key } = model.opened;
      model.receive({
        t: type,
        m,
        key,
        events,
        cursor: "live:0",
        ...(type === "conv.page"
          ? {
              stream: { key, gen: "g2", pv: "p2" },
              liveness: { state: "live" },
              start: "k:g2:1",
              fromStart: true,
              more: false,
              reset: { reason: "replaced" },
            }
          : {}),
      });
    },
    { type, events },
  );
}
const go = (page: Page, agent: string) =>
  page.evaluate((agent) => {
    const model = document.querySelector("hub-transcript")!
      .model as unknown as {
      send(message: { t: string }): void;
      navigate(path: string): void;
    };
    // The test alone says what the conversations hold.
    const send = model.send.bind(model);
    model.send = (message) => {
      if (!message.t.startsWith("conv.")) send(message);
    };
    model.navigate(`/a/${agent}`);
  }, agent);
const atEnd = async (page: Page, last: string) => {
  await expect(page.getByTestId("event").last()).toContainText(last);
  await expect(page.getByTestId("event").last()).toBeInViewport();
  await expect.poll(() => below(page)).toBeLessThanOrEqual(1);
};

test("a long conversation and a short or unloaded one take turns on screen", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await go(page, "box:host/a-2-idle");
  await hears(page, "conv.page", talk("Long", 0, 100));
  await atEnd(page, "Long answer 99");
  // Not loaded yet, then short, then long enough for a window of turns.
  await go(page, "box:host/a-6-working");
  await expect(page.getByTestId("event")).toHaveCount(0);
  await hears(page, "conv.page", talk("Other", 0, 2));
  await atEnd(page, "Other answer 1");
  await hears(page, "conv.events", talk("Other", 2, 30));
  await atEnd(page, "Other answer 29");
  // Back again, both ways, with the IDs the two conversations share.
  await go(page, "box:host/a-2-idle");
  await atEnd(page, "Long answer 99");
  await go(page, "box:host/a-6-working");
  await atEnd(page, "Other answer 29");
});

test("a long catch-up isn't built whole, and ends at the end", async ({
  page,
}) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await go(page, "box:host/a-2-idle");
  await hears(page, "conv.page", talk("Long", 0, 30));
  await atEnd(page, "Long answer 29");
  await page.getByTestId("transcript").evaluate((log) => {
    const seen = { built: 0 };
    Object.assign(window, { seen });
    new MutationObserver((records) => {
      for (const record of records)
        for (const node of record.addedNodes)
          if (node instanceof Element && node.matches("[data-turn]"))
            seen.built++;
    }).observe(log, { childList: true, subtree: true });
  });
  await hears(page, "conv.events", talk("Long", 30, 430));
  await atEnd(page, "Long answer 429");
  // Counted as they're built: a window that grew too far is trimmed again at once.
  expect(
    await page.evaluate(
      () => (window as unknown as { seen: { built: number } }).seen.built,
    ),
  ).toBeLessThanOrEqual(64);
});
