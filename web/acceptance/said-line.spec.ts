import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

test.use({ permissions: ["clipboard-read", "clipboard-write"] });

const at = "2026-01-02T03:04:00Z";
const whole = `The head of it. ${"A long answer goes on. ".repeat(2000)}The very end.`;
const turns: TranscriptEvent[] = [
  { id: "1:0", kind: "user", source: "prompt", text: "Fix `refill`.", ts: at },
  { id: "2:0", kind: "text", text: "I'll look first.", ts: at },
  { id: "3:0", kind: "thinking", text: "Hm." },
  { id: "4:0", kind: "text", text: "**Fixed.**\n\n- `bucket.go`", ts: at },
  {
    id: "5:0",
    kind: "user",
    source: "prompt",
    text: "Say it all, every line of it, from the first one to the very last one of them.",
    ts: at,
  },
  { id: "6:0", kind: "text", text: "A remark on the way.", ts: at },
  {
    id: "7:0",
    kind: "user",
    source: "prompt",
    text: "And hurry.",
    ts: at,
    mid: true,
  },
  {
    id: "8:0",
    kind: "text",
    text: "The head of it.",
    more: { bytes: whole.length, lines: 1, h: "long" },
  },
];

/** A conversation of two turns, whose last answer the hub cut. */
async function opened(page: Page, fetch = true) {
  await page.route("**/fixtures/fetch.json", (route) =>
    route.fulfill({
      json: fetch ? { long: { key: "claude/a-2-idle", text: whole } } : {},
    }),
  );
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: {
        ...claude,
        events: turns,
        more: false,
        fromStart: true,
      },
    }),
  );
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  await expect(page.locator(".said-line")).toHaveCount(2);
}
const clipboard = (page: Page) =>
  page.evaluate(() => navigator.clipboard.readText());

test("each finished turn's answer has Copy and its time, and nothing on the way has", async ({
  page,
}) => {
  // Later in the same year: the line has the day, without the year.
  await page.clock.setFixedTime(new Date(2026, 11, 25, 12));
  await opened(page);
  const lines = page.locator(".said-line");
  // The words a button may come to say aren't in the conversation before it says them.
  await expect(page.getByTestId("transcript")).not.toContainText(
    /Copying|Copied|Couldn’t/,
  );
  await expect(lines.first().locator("time")).toHaveText(/^2 Jan \d\d:\d\d$/);
  // A record with no time.
  await expect(lines.nth(1).locator("time")).toHaveCount(0);
  await lines.first().getByRole("button", { name: "Copy answer" }).click();
  await expect(lines.first().getByRole("status")).toHaveText("Copied");
  expect(await clipboard(page)).toBe("**Fixed.**\n\n- `bucket.go`");
});

test("an answer the hub cut is copied whole, and what's on screen stays", async ({
  page,
}) => {
  await opened(page);
  const line = page.locator(".said-line").nth(1);
  await line.getByRole("button", { name: "Copy answer" }).click();
  await expect(line.getByRole("status")).toHaveText("Copied");
  expect(await clipboard(page)).toBe(whole);
  await expect(page.getByRole("button", { name: /^Show more/ })).toBeVisible();
});

test("a cut answer that can't be read is not copied in part", async ({
  page,
}) => {
  await opened(page, false);
  await page.evaluate(() => navigator.clipboard.writeText("before"));
  const line = page.locator(".said-line").nth(1);
  await line.getByRole("button", { name: "Copy answer" }).click();
  await expect(line.getByRole("status")).toHaveText("Couldn’t copy");
  expect(await clipboard(page)).toBe("before");
});

test("refused only after the text had to be read, the next press copies it", async ({
  page,
}) => {
  // As a browser that takes a write only right after a press, and no text to come.
  await page.addInitScript(() => {
    navigator.clipboard.write = async () => {
      throw new DOMException("too late", "NotAllowedError");
    };
  });
  await opened(page);
  const line = page.locator(".said-line").nth(1),
    button = line.getByRole("button", { name: "Copy answer" });
  await button.click();
  await expect(button).toBeEnabled();
  await expect(line.locator("[data-shown]")).toHaveText("Copy");
  await button.click();
  await expect(line.getByRole("status")).toHaveText("Copied");
  expect(await clipboard(page)).toBe(whole);
});

test("the user's own message is copied as it was typed, from beside it", async ({
  page,
}) => {
  await opened(page);
  const line = page.locator(".own-line").first(),
    bubble = (await line.locator(".msg-user").boundingBox())!,
    button = line.getByRole("button", { name: "Copy message" }),
    box = (await button.boundingBox())!;
  // Beside the bubble, and no higher than it.
  expect(box.x + box.width).toBeLessThanOrEqual(bubble.x);
  expect(box.y).toBeGreaterThanOrEqual(bubble.y);
  // At a desk it shows when pointed at.
  await expect(line.locator(".own-copy")).toHaveCSS("opacity", "0");
  await line.hover();
  await expect(line.locator(".own-copy")).toHaveCSS("opacity", "1");
  await button.click();
  await expect(line.getByRole("status")).toHaveText("Copied");
  expect(await clipboard(page)).toBe("Fix `refill`.");
});

test("on the narrowest phone a long message leaves its Copy room, and the time comes first", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 320, height: 640 },
    hasTouch: true,
    isMobile: true,
  });
  await opened(page);
  const own = page.locator(".own-line").nth(1),
    box = (await own.getByRole("button").boundingBox())!,
    bubble = (await own.locator(".msg-user").boundingBox())!;
  expect(box.width).toBeGreaterThanOrEqual(44);
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(bubble.x);
  // Always there where there's no pointer to rest on it.
  await expect(own.locator(".own-copy")).toHaveCSS("opacity", "1");
  const line = page.locator(".said-line").first(),
    time = (await line.locator("time").boundingBox())!,
    copy = (await line.getByRole("button").boundingBox())!;
  expect(time.x + time.width).toBeLessThan(copy.x);
  await expect(line.locator("[data-shown]")).toHaveText("Copy");
  await expect(line.locator("[data-shown]")).toBeVisible();
});

test("a turn that runs has no line until it ends", async ({ page }) => {
  await opened(page);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("box:host", "a-2-idle", "working"),
  );
  await expect(page.locator(".said-line")).toHaveCount(1);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("box:host", "a-2-idle", "done"),
  );
  await expect(page.locator(".said-line")).toHaveCount(2);
});

test("an answer that may have begun before what's loaded has no Copy until it's all there", async ({
  page,
}) => {
  const parts = ["One.", "Two.", "Three.", "Four.", "Five."];
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: {
        ...claude,
        events: [
          {
            id: "1:0",
            kind: "user",
            source: "prompt",
            text: "Count.",
            ts: at,
          },
          ...parts.map((text, i) => ({
            id: `${i + 2}:0`,
            kind: "text",
            text,
            ts: at,
          })),
        ],
        more: false,
        fromStart: true,
      },
    }),
  );
  // A page of two events: the answer's last two, and two more at each read back.
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-midturn");
  const line = page.locator(".said-line"),
    rest = line.getByRole("button", { name: "Load the rest to copy" });
  await expect(rest).toBeVisible();
  await expect(line.locator("time")).toHaveCount(1);
  await expect(line.getByRole("button")).toHaveCount(1);
  await rest.click();
  await expect(page.getByText("Two.")).toBeVisible();
  await rest.click();
  await expect(page.getByText("Count.")).toBeVisible();
  await line.getByRole("button", { name: "Copy answer" }).click();
  await expect(line.getByRole("status")).toHaveText("Copied");
  expect(await clipboard(page)).toBe(parts.join("\n\n"));
});

test("the reader's place holds where a turn's start comes in", async ({
  page,
}) => {
  const lines = Array.from({ length: 3 }, (_, i) => `Line ${i + 1}.`);
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: {
        ...claude,
        events: [
          {
            id: "1:0",
            uid: "u1:0",
            kind: "user",
            source: "prompt",
            text: "First.",
            ts: at,
          },
          { id: "2:0", uid: "u2:0", kind: "text", text: "One.", ts: at },
          // The page begins here: the end of the first answer, and the next turn.
          {
            id: "3:0",
            uid: "u3:0",
            kind: "text",
            text: lines.join("\n\n"),
            ts: at,
          },
          {
            id: "4:0",
            uid: "u4:0",
            kind: "user",
            source: "prompt",
            text: ["Next.", ...lines, ...lines, ...lines].join("\n"),
            ts: at,
          },
        ],
        more: false,
        fromStart: true,
      },
    }),
  );
  await page.setViewportSize({ width: 390, height: 420 });
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-midturn");
  const earlier = page.getByRole("button", { name: "Load earlier messages" }),
    next = page.locator(".msg-user", { hasText: "Next." }),
    log = page.getByTestId("transcript");
  // The line of the answer that's cut is made taller than the one that takes its place: the
  // place has to hold whatever the heights are.
  await page
    .getByRole("button", { name: "Load the rest to copy" })
    .evaluate((button: HTMLElement) => (button.style.height = "60px"));
  // At the top, as who reads back is, with the next question in view under the line. Reaching
  // the top reads on by itself: the page is held until the place is noted.
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", true),
  );
  await expect
    .poll(() => log.evaluate((el) => el.scrollHeight > el.clientHeight + 40))
    .toBe(true);
  await log.evaluate((el) => (el.scrollTop = 0));
  await expect(next).toBeInViewport();
  const top = async () =>
    (await next.boundingBox())!.y - (await log.boundingBox())!.y;
  const before = await top();
  // Pressed where it wasn't asked for yet, without scrolling to it.
  await earlier.evaluateAll((all) => (all[0] as HTMLElement)?.click());
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", false),
  );
  await expect(page.getByRole("button", { name: "Copy answer" })).toBeVisible();
  await expect
    .poll(async () => Math.abs((await top()) - before))
    .toBeLessThan(1);
});

test("what is opened in a turn that's cut grows downward", async ({ page }) => {
  const lines = Array.from({ length: 3 }, (_, i) => `Line ${i + 1}.`);
  const ran = (n: number) => [
    {
      id: `${2 * n}:0`,
      kind: "call",
      callId: `c${n}`,
      tool: "exec",
      name: "Bash",
      title: `make ${n}`,
    },
    {
      id: `${2 * n + 1}:0`,
      kind: "result",
      callId: `c${n}`,
      status: "ok",
      lines: 1,
    },
  ];
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: {
        ...claude,
        // The turn's start isn't loaded.
        events: [
          ...ran(1),
          ...ran(2),
          ...ran(3),
          { id: "8:0", kind: "text", text: "Done.", ts: at },
          {
            id: "9:0",
            kind: "user",
            source: "prompt",
            text: ["Next.", ...lines, ...lines, ...lines].join("\n"),
            ts: at,
          },
        ],
        more: false,
        fromStart: false,
      },
    }),
  );
  await page.setViewportSize({ width: 390, height: 420 });
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=host-transcript");
  const log = page.getByTestId("transcript"),
    group = log.locator("summary", { hasText: "3 steps" }),
    next = page.locator(".msg-user", { hasText: "Next." });
  await expect(group).toBeVisible();
  // It stays cut: nothing earlier arrives.
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", true),
  );
  await log.evaluate((el) => (el.scrollTop = 0));
  await expect(group).toBeInViewport();
  await expect(next).toBeInViewport();
  const top = async () => (await group.boundingBox())!.y;
  const before = await top();
  await group.click();
  await expect(log.getByText("make 2")).toBeVisible();
  // Looked at again after the resize has been seen to.
  await page.waitForTimeout(200);
  expect(Math.abs((await top()) - before)).toBeLessThan(1);
});
