import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

/** 60 turns, each a prompt, three calls with their results, and an answer. */
const rows = 60 * 8;
type Hub = {
  boxed: boolean;
  gen: number;
  /** How many rows an opening page has, and an earlier one. */
  size: number;
  asked: number;
  /** How many openings were answered; whether one isn't, and the pages asked for meanwhile. */
  opened: number;
  opening: boolean;
  early: number;
  /** When each earlier page was asked for. */
  times: number[];
  refuse: boolean;
  /** Rows the hub no longer has, from the first up to the second. */
  gone?: [number, number];
  /** Earlier pages wait here while it's set. */
  held: (() => void)[] | undefined;
  whole(): void;
  /** The same page again without the rows from `from` up to `to`. */
  cut(from: number, to: number): void;
  /** The same page again with a row gone, or with one more before a row. */
  without(row: number): void;
  insert(before: number): void;
};
declare const hub: Hub;

/** Shows a long conversation, and stands in for the hub from then on. As a box's hub does, it
 * numbers the IDs anew in each `gen` and sends `uid`s, and replaces the page at every opening. A
 * terminal agent's keeps its IDs, has no `uid`, and adds to the page. */
async function open(page: Page, boxed = true) {
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await page.evaluate(
    ({ boxed, rows }) => {
      const model = document.querySelector("hub-transcript")!
        .model as unknown as {
        opened: { m: string; key: string };
        send(message: Record<string, string>): void;
        receive(message: object): void;
      };
      const { m, key } = model.opened;
      const row = (i: number) => {
        const turn = Math.floor(i / 8);
        const k = i % 8;
        const callId = `c${turn}-${k >> 1}`;
        if (!k) return { kind: "user", source: "prompt", text: `Part ${turn}` };
        if (k === 7)
          return { kind: "text", text: `About part ${turn}. `.repeat(12) };
        if (k % 2)
          return {
            kind: "call",
            callId,
            name: "Bash",
            tool: "exec",
            title: `Run ${turn}`,
            command: { text: "go test ./..." },
          };
        return {
          kind: "result",
          callId: `c${turn}-${(k >> 1) - 1}`,
          status: "ok",
          text: `ok ${turn}`,
          lines: 1,
        };
      };
      const renumbered = () => (hub.boxed ? (hub.gen - 1) * 3500 : 0);
      const at = (i: number) => (i + 1) * 500 + renumbered();
      const reply = (from: number, to: number, more: object) =>
        model.receive({
          t: "conv.page",
          m,
          key,
          stream: { key, gen: hub.boxed ? `g${hub.gen}` : "g", pv: "p2" },
          liveness: { state: "live" },
          events: Array.from({ length: to - from }, (_, j) => from + j)
            .filter((i) => !hub.gone || i < hub.gone[0] || i >= hub.gone[1])
            .map((i) => ({
              id: `${at(i)}:0`,
              ...(hub.boxed ? { uid: `u${i}` } : {}),
              ...row(i),
            })),
          start: `k:g:${at(from)}`,
          cursor: "live:0",
          fromStart: from === 0,
          more: false,
          ...more,
        });
      type Events = { id: string; uid?: string }[];
      const change = (make: (events: Events) => Events) => {
        const page = (model as unknown as { page: { events: Events } }).page;
        model.receive({
          ...page,
          t: "conv.page",
          events: make([...page.events]),
          reset: { reason: "replaced" },
        });
      };
      const state = {
        boxed,
        gen: 1,
        size: rows,
        asked: 0,
        opened: 0,
        opening: false,
        early: 0,
        times: [] as number[],
        refuse: false,
        held: undefined as (() => void)[] | undefined,
        whole: () => reply(0, rows, { reset: { reason: "replaced" } }),
        cut: (from: number, to: number) =>
          change((events) =>
            events.filter((event) => {
              const row = Number(event.uid!.slice(1));
              return row < from || row >= to;
            }),
          ),
        without: (gone: number) =>
          change((events) =>
            events.filter((event) => event.uid !== `u${gone}`),
          ),
        insert: (before: number) =>
          change((events) => {
            const i = events.findIndex((event) => event.uid === `u${before}`);
            const id = `${Number(events[i]!.id.split(":")[0]) - 1}:0`;
            const call = { callId: "late", name: "Bash", tool: "exec" };
            events.splice(i, 0, {
              id,
              uid: "late",
              kind: "call",
              ...call,
              title: "Late",
              command: { text: "true" },
            } as (typeof events)[number]);
            return events;
          }),
      };
      Object.assign(window, { hub: state });
      const send = model.send.bind(model);
      model.send = (message) => {
        const re = message.id!;
        if (message.t === "conv.open") {
          hub.opening = true;
          setTimeout(() => {
            hub.opening = false;
            hub.opened++;
            reply(Math.max(0, rows - hub.size), rows, {
              re,
              ...(hub.boxed ? { reset: { reason: "opened" } } : {}),
            });
          }, 100);
        } else if (message.t === "conv.before") {
          hub.asked++;
          hub.times.push(performance.now());
          if (hub.opening) hub.early++;
          const to =
            (Number(message.before!.split(":").at(-1)) - renumbered()) / 500 -
            1;
          const answer = () =>
            hub.refuse
              ? model.receive({ t: "err", re, code: "bad_request", msg: "No" })
              : reply(Math.max(0, to - hub.size), to, { re });
          if (hub.held) hub.held.push(answer);
          else setTimeout(answer, 5);
        } else send(message);
      };
      state.whole();
    },
    { boxed, rows },
  );
}

const log = (page: Page) => page.getByTestId("transcript");
const prompt = (page: Page, turn: number) =>
  page
    .getByTestId("event")
    .filter({ hasText: new RegExp(`^\\s*(You\\s*)?Part ${turn}\\b`) });
/** How far below the top of the transcript the prompt of a turn is. */
const offset = async (page: Page, turn: number) => {
  const [row, view] = await Promise.all([
    prompt(page, turn).boundingBox(),
    log(page).boundingBox(),
  ]);
  return row && view ? Math.round(row.y - view.y) : NaN;
};
/** Reads back to a turn, leaving its prompt 40px below the top. */
async function readAt(page: Page, turn: number) {
  await page.evaluate(
    (id) => {
      const view = document.querySelector("hub-transcript")!;
      return (view as unknown as { jumpTo(id: string): Promise<void> }).jumpTo(
        id,
      );
    },
    `${(turn * 8 + 1) * 500}:0`,
  );
  await expect(prompt(page, turn)).toBeInViewport();
  await log(page).evaluate(
    (element, by) => (element.scrollTop += by),
    (await offset(page, turn)) - 40,
  );
  await expect.poll(() => offset(page, turn)).toBeCloseTo(40, -1);
  // The window of turns around it settles after the scroll.
  await page.waitForTimeout(100);
  return offset(page, turn);
}
/** A short loss of the network. What the hub has by then is `change`d. Returns once the
 * conversation is opened again and that page is drawn. */
async function reconnect(page: Page, change: Partial<Hub> = {}) {
  const opened = await page.evaluate((change) => {
    const before = hub.opened;
    window.__mockHub!.online(false);
    Object.assign(hub, { gen: hub.gen + 1, ...change });
    window.__mockHub!.online(true);
    return before;
  }, change);
  await page.waitForFunction((opened) => hub.opened > opened, opened);
  await page.evaluate(async () => {
    for (let frame = 0; frame < 4; frame++)
      await new Promise((done) => requestAnimationFrame(done));
  });
}
const asked = (page: Page) => page.evaluate(() => hub.asked);
const count = (page: Page) => log(page).getAttribute("data-event-count");
/** Waits until the old page has made way for the one with the place. */
const swapped = (page: Page) =>
  expect.poll(() => count(page)).not.toBe(String(rows));

test("earlier pages are read until the reader's place is there again", async ({
  page,
}) => {
  await open(page);
  const before = await readAt(page, 30);
  await reconnect(page, { size: 40 });
  await swapped(page);
  await expect.poll(() => offset(page, 30)).toBe(before);
  expect(await asked(page)).toBeGreaterThan(3);
  const reads = await asked(page);
  await page.waitForTimeout(200);
  expect(await asked(page)).toBe(reads);
});

test("a new page that has the place keeps it, with the heights that were measured", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 10);
  const before = await readAt(page, 40);
  const height = () => log(page).evaluate((element) => element.scrollHeight);
  const was = await height();
  await reconnect(page);
  await expect.poll(() => offset(page, 40)).toBe(before);
  await page.waitForTimeout(100);
  expect(await height()).toBe(was);
  expect(await asked(page)).toBe(0);
});

test("what was opened stays open on the new page", async ({ page }) => {
  await open(page);
  await readAt(page, 30);
  const turn = page.locator("[data-turn]").filter({ has: prompt(page, 30) });
  const group = turn.locator("details.folded-steps");
  await group.locator(":scope > summary").click();
  const tool = group.getByTestId("tool-toggle").first();
  await tool.click();
  await expect(tool).toHaveAttribute("aria-expanded", "true");
  await reconnect(page, { size: 40 });
  await swapped(page);
  expect(await asked(page)).toBeGreaterThan(3);
  await expect(group).toHaveAttribute("open", "");
  await expect(tool).toHaveAttribute("aria-expanded", "true");
  // What was closed again stays closed.
  await group.locator(":scope > summary").click();
  await reconnect(page);
  await expect(group).not.toHaveAttribute("open");
});

test("a read that was on its way when the network went is asked for again", async ({
  page,
}) => {
  await open(page);
  const before = await readAt(page, 30);
  await reconnect(page, { size: 40, held: [] });
  await expect.poll(() => asked(page)).toBe(1);
  await reconnect(page, { held: undefined });
  await swapped(page);
  await expect.poll(() => offset(page, 30)).toBe(before);
  // Never before the hub has opened the conversation on the new connection.
  expect(await page.evaluate(() => hub.early)).toBe(0);
});

test("a page that begins just below the place is read before", async ({
  page,
}) => {
  await open(page);
  const before = await readAt(page, 30);
  // The reader's prompt is row 240; the steps under it stay on screen.
  await reconnect(page, { size: rows - 241 });
  // One read: what comes before the reader's prompt is read for too.
  await expect.poll(() => asked(page)).toBe(1);
  // The two pages hold all but the first two rows.
  await expect.poll(() => count(page)).toBe(String(rows - 2));
  await expect.poll(() => offset(page, 30)).toBe(before);
  expect(await asked(page)).toBe(1);
});

test("a row that was withdrawn moves nothing under it, and nothing is read", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 30);
  // The prompt that's about to go is the topmost row on screen.
  await log(page).evaluate((element) => (element.scrollTop += 45));
  await page.waitForTimeout(100);
  const answer = page
    .getByTestId("event")
    .filter({ hasText: "About part 30." });
  const where = () => answer.boundingBox().then((box) => Math.round(box!.y));
  const before = await where();
  await page.evaluate(() => hub.without(240));
  await expect(prompt(page, 30)).toHaveCount(0);
  await expect.poll(where).toBe(before);
  expect(await asked(page)).toBe(0);
});

test("a row that lands before an open one leaves that one open", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 30);
  const group = page
    .locator("[data-turn]")
    .filter({ has: prompt(page, 30) })
    .locator("details.folded-steps");
  await group.locator(":scope > summary").click();
  const calls = group.getByTestId("tool-toggle");
  await calls.nth(2).click();
  await page.evaluate(() => hub.insert(243));
  await expect(calls).toHaveCount(4);
  for (const [i, open] of [false, false, false, true].entries())
    await expect(calls.nth(i)).toHaveAttribute("aria-expanded", String(open));
});

for (const [name, change, reads, rowsLeft, oldest] of [
  // 20 pages of 8 rows, and the opening one.
  ["after 20 pages", { size: 8 }, 20, 168, 39],
  ["when the hub refuses a page", { size: 40, refuse: true }, 1, 40, 55],
] as const)
  test(`the search ends ${name}`, async ({ page }) => {
    await open(page);
    await readAt(page, 2);
    await reconnect(page, change);
    await expect.poll(() => count(page)).toBe(String(rowsLeft));
    await expect.poll(() => asked(page)).toBe(reads);
    await page.waitForTimeout(200);
    expect(await asked(page)).toBe(reads);
    // At the oldest there is, which is nearest the reader's place.
    await expect.poll(() => offset(page, oldest)).toBeGreaterThanOrEqual(0);
    expect(await offset(page, oldest)).toBeLessThan(60);
  });

test("the search isn't given up while its last page is on the way", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 2);
  await reconnect(page, { size: 8, held: [] });
  for (let read = 1; read < 20; read++) {
    await expect.poll(() => asked(page)).toBe(read);
    await page.evaluate(() => hub.held!.shift()!());
  }
  await expect.poll(() => asked(page)).toBe(20);
  // Whatever else draws the transcript meanwhile.
  await page.evaluate(() =>
    document.querySelector("hub-transcript")!.requestUpdate(),
  );
  await page.waitForTimeout(100);
  await page.evaluate(() => hub.held!.shift()!());
  await expect.poll(() => count(page)).toBe("168");
  // Never faster than the hub allows, which refuses more than 20 `conv.*` a second.
  const times = await page.evaluate(() => hub.times);
  expect(
    Math.min(...times.slice(1).map((at, i) => at - times[i]!)),
  ).toBeGreaterThan(50);
});

/** Notes, at every frame from now on, the reader's turn and how far down its prompt is. */
const watch = (page: Page) =>
  page.evaluate(() => {
    const seen = new Set<string>();
    Object.assign(window, { seen });
    const look = () => {
      const view = document.querySelector('[data-testid="transcript"]')!;
      const top = view.getBoundingClientRect().top;
      const row = [...view.querySelectorAll("[data-event-id]")].find(
        (element) => element.getBoundingClientRect().bottom > top + 1,
      );
      seen.add(
        row
          ? `${row.textContent!.replace(/\s+/g, " ").slice(0, 40)}@${Math.round(row.getBoundingClientRect().top - top)}`
          : "empty",
      );
      requestAnimationFrame(look);
    };
    look();
  });
const seen = (page: Page) =>
  page.evaluate(() => [...(window as unknown as { seen: Set<string> }).seen]);

test("the old page stays on screen until the place is found, then only the place", async ({
  page,
}) => {
  await open(page);
  const before = await readAt(page, 30);
  await watch(page);
  await reconnect(page, { size: 40 });
  await expect.poll(() => count(page)).not.toBe(String(rows));
  await page.waitForTimeout(200);
  expect(await offset(page, 30)).toBe(before);
  // One picture, however many pages it took.
  expect(await asked(page)).toBeGreaterThan(3);
  expect(await seen(page)).toHaveLength(1);
});

test("a reader who scrolls the old page meanwhile is put where they got to", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 30);
  await reconnect(page, { size: 40, held: [] });
  await expect.poll(() => asked(page)).toBe(1);
  await log(page).hover();
  await page.mouse.wheel(0, -200);
  // The wheel's event comes after the call returns.
  await page.waitForTimeout(100);
  const moved = await offset(page, 30);
  expect(moved).toBeGreaterThan(100);
  await page.evaluate(async () => {
    const held = hub.held!;
    hub.held = undefined;
    held.shift()!();
  });
  await expect.poll(() => count(page)).not.toBe(String(rows));
  await expect.poll(() => offset(page, 30)).toBe(moved);
});

test("a reader who goes to the end meanwhile gets the new page, and nothing more is read", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 30);
  await reconnect(page, { size: 40, held: [] });
  await expect.poll(() => asked(page)).toBe(1);
  await page.getByTestId("jump-latest").click();
  await expect.poll(() => count(page)).toBe("40");
  await expect(prompt(page, 59)).toBeVisible();
  await page.evaluate(() => hub.held!.shift()!());
  await expect.poll(() => count(page)).toBe("80");
  await page.waitForTimeout(200);
  expect(await asked(page)).toBe(1);
});

/** The answer of a turn, and how far below the top of the transcript it is. */
const answer = (page: Page, turn: number) =>
  page.getByTestId("event").filter({ hasText: `About part ${turn}.` });
const where = async (page: Page, turn: number) => {
  const [row, view] = await Promise.all([
    answer(page, turn).boundingBox(),
    log(page).boundingBox(),
  ]);
  return row && view ? Math.round(row.y - view.y) : NaN;
};

test("a rewind of the turns being read leaves the reader at the last one left", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 50);
  // Turn 49 and all after it go.
  await page.evaluate(() => hub.cut(392, 480));
  await expect(prompt(page, 50)).toHaveCount(0);
  await expect(answer(page, 48)).toBeInViewport();
  await page.waitForTimeout(200);
  await expect(answer(page, 48)).toBeInViewport();
  expect(await asked(page)).toBe(0);
});

test("a rewind on a page that starts further down reads nothing", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 50);
  await reconnect(page, { size: 440, gone: [392, 480] });
  await expect(prompt(page, 50)).toHaveCount(0);
  await expect(answer(page, 48)).toBeInViewport();
  await page.waitForTimeout(200);
  expect(await asked(page)).toBe(0);
});

test("when all on screen is withdrawn, the reader is at what was next to it", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 30);
  // The turns around the screen go, more than it shows below than above.
  await page.evaluate(() => hub.cut(232, 288));
  await expect(prompt(page, 30)).toHaveCount(0);
  await expect.poll(() => where(page, 28)).toBeGreaterThan(-200);
  expect(await where(page, 28)).toBeLessThan(200);
  await page.waitForTimeout(200);
  expect(await asked(page)).toBe(0);
});

test("a row that's gone when the new page is read back is stood in for by its neighbour", async ({
  page,
}) => {
  await open(page);
  await readAt(page, 30);
  // The hub comes back without turns 28 to 34, and with only its newest pages.
  await reconnect(page, { size: 40, gone: [224, 280] });
  await expect(prompt(page, 30)).toHaveCount(0);
  await expect(answer(page, 27)).toBeInViewport();
});

test("a terminal agent's reader is where they were, and nothing is read", async ({
  page,
}) => {
  await open(page, false);
  const before = await readAt(page, 30);
  await reconnect(page, { size: 40 });
  await page.waitForTimeout(300);
  expect(await offset(page, 30)).toBe(before);
  expect(await asked(page)).toBe(0);
  // A page that replaces this one without the place is left as it is.
  await page.evaluate(() => {
    const view = document.querySelector("hub-transcript")!;
    const model = view.model as unknown as {
      page: { events: { id: string }[] };
      receive(message: object): void;
    };
    model.receive({
      ...model.page,
      t: "conv.page",
      events: model.page.events.slice(-40),
      fromStart: false,
      reset: { reason: "rewritten" },
    });
  });
  await expect.poll(() => count(page)).toBe("40");
  await page.waitForTimeout(200);
  expect(await asked(page)).toBe(0);
});

test("a jump through many short turns draws what the view shows", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1106, height: 723 });
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("event").first()).toBeVisible();
  await page.evaluate(() => {
    const model = document.querySelector("hub-transcript")!
      .model as unknown as {
      opened: { m: string; key: string };
      receive(message: object): void;
    };
    const { m, key } = model.opened;
    model.receive({
      t: "conv.page",
      m,
      key,
      stream: { key, gen: "g", pv: "p2" },
      liveness: { state: "live" },
      events: Array.from({ length: 200 }, (_, i) => ({
        id: `${(i + 1) * 500}:0`,
        ...(i % 2
          ? { kind: "text", text: "Done." }
          : { kind: "user", source: "prompt", text: `Q${i / 2}.` }),
      })),
      start: "k:g:500",
      cursor: "live:0",
      fromStart: true,
      more: false,
      reset: { reason: "replaced" },
    });
  });
  const log = page.getByTestId("transcript");
  const first = log.getByText("Q0.", { exact: true });
  await expect(log.getByText("Q99.")).toBeInViewport();
  /** Scrolls as a jump does, and waits for what that draws. */
  const jump = (to: number) =>
    log.evaluate(async (el, to) => {
      el.scrollTop = to;
      await new Promise((next) => setTimeout(next, 100));
    }, to);
  /** The first turn drawn, and the room in view above and below the drawn ones. */
  const drawn = () =>
    log.evaluate((el) => {
      const turns = [...el.querySelectorAll<HTMLElement>("[data-turn]")];
      const edge = el.getBoundingClientRect();
      return {
        first: Number(/Q(\d+)/.exec(turns[0]!.innerText)![1]),
        above: turns[0]!.getBoundingClientRect().top - edge.top,
        below: edge.bottom - turns.at(-1)!.getBoundingClientRect().bottom,
        top: el.scrollTop,
      };
    });
  await jump(0);
  await expect(first).toBeInViewport();
  // Read down until a few turns above aren't drawn, fewer than fill the view.
  for (let y = 100; (await drawn()).first < 5; y += 100) await jump(y);
  await jump(0);
  await expect(first).toBeInViewport();
  expect((await drawn()).top).toBe(0);
  // The same under the drawn rows. Down through rows, so that they're measured, and back; then
  // to just above the last one drawn, in a window so tall that the few drawn ahead don't fill it.
  for (let y = 300; (await drawn()).first < 30; y += 300) await jump(y);
  await jump(0);
  await page.setViewportSize({ width: 1106, height: 1300 });
  await jump(0);
  await log.evaluate(async (el) => {
    const turn = [...el.querySelectorAll<HTMLElement>("[data-turn]")].at(-1)!;
    el.scrollTop +=
      turn.getBoundingClientRect().bottom - el.getBoundingClientRect().top - 40;
    await new Promise((next) => setTimeout(next, 100));
  });
  expect((await drawn()).below).toBeLessThanOrEqual(0);
});
