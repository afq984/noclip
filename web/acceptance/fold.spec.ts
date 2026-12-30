import { test, expect } from "../shared/browser-test.ts";
import claude from "../shared/fixtures/claude.json" with { type: "json" };
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

// A finished turn folds to what was said: docs/design/ux.md §7.1.

test.use({
  permissions: ["clipboard-read", "clipboard-write"],
  viewport: { width: 1280, height: 800 },
});

/** Events in the order made, each `s` seconds into an hour. */
function writer(first = 1) {
  let n = first;
  const id = () => `${n++}:0` as const;
  const ts = (s: number) =>
    new Date(Date.UTC(2026, 0, 2, 3, 0, s)).toISOString();
  const asked = (s: number, text: string, mid = false): TranscriptEvent => ({
    id: id(),
    kind: "user",
    source: "prompt",
    text,
    ts: ts(s),
    ...(mid ? { mid: true } : {}),
  });
  const said = (s: number, text: string): TranscriptEvent => ({
    id: id(),
    kind: "text",
    text,
    ts: ts(s),
  });
  const ran = (s: number, text: string, status: "ok" | "error" = "ok") => {
    const callId = `c${n}`;
    return [
      {
        id: id(),
        kind: "call",
        callId,
        name: "Bash",
        tool: "exec",
        title: text,
        command: { text },
        ts: ts(s),
      },
      {
        id: id(),
        kind: "result",
        callId,
        status,
        text: "out",
        lines: 1,
        ts: ts(s + 1),
      },
    ] satisfies TranscriptEvent[];
  };
  const chose = (s: number, took: number) => {
    const callId = `q${n}`;
    return [
      {
        id: id(),
        kind: "call",
        callId,
        name: "AskUserQuestion",
        tool: "question",
        title: "Which one?",
        questions: [
          {
            question: "Which one?",
            options: [{ label: "The first" }, { label: "The second" }],
          },
        ],
        ts: ts(s),
      },
      {
        id: id(),
        kind: "result",
        callId,
        status: "ok",
        text: "",
        lines: 0,
        answers: [{ question: "Which one?", answer: "The first" }],
        ts: ts(s + took),
      },
    ] satisfies TranscriptEvent[];
  };
  return { asked, said, ran, chose };
}

const report = "## What was wrong\n\nThe refill added a token per call.";
function fixed(first = 1) {
  const { asked, said, ran } = writer(first);
  return [
    asked(0, "Fix the refill."),
    said(1, "I'll look at the bucket first."),
    ...ran(2, "cat bucket.go"),
    ...ran(4, "go test ./...", "error"),
    said(8, report),
    said(9, "Now the fix."),
    ...ran(10, "go test ./..."),
    said(252, "Done."),
  ];
}

async function opened(
  page: Page,
  events: TranscriptEvent[],
  scenario = "host-transcript",
) {
  await page.route("**/fixtures/claude.json", (route) =>
    route.fulfill({
      json: { ...claude, events, more: false, fromStart: true },
    }),
  );
  await page.goto(`/a/box:host/a-2-idle?mock=1&scenario=${scenario}`);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const lines = (page: Page) => page.locator(".worked-line");
const steps = (page: Page) => page.getByTestId("tool-toggle");
const prose = (page: Page, text: string) =>
  page.getByTestId("transcript").getByText(text, { exact: true });
const copied = async (page: Page) => {
  const line = page.locator(".said-line").last();
  await line.getByRole("button", { name: "Copy answer" }).click();
  await expect(line.getByRole("status")).toHaveText("Copied");
  return page.evaluate(() => navigator.clipboard.readText());
};
const away = async (page: Page) => {
  for (const term of ["a-6-working", "a-2-idle"]) {
    await page.locator(`[data-agent="box:host/${term}"]`).first().click();
    await expect(page).toHaveURL(new RegExp(`/a/box:host/${term}`));
  }
};

test("a finished turn folds to its report and answer, and opens in place", async ({
  page,
}) => {
  await opened(page, fixed());
  const [line] = [lines(page)];
  await expect(line).toHaveText("Worked for 4m 12s · 3 steps · 1 failed");
  await expect(line).toHaveAttribute("aria-expanded", "false");
  await expect(steps(page)).toHaveCount(0);
  await expect(prose(page, "Now the fix.")).toHaveCount(0);
  await expect(prose(page, "What was wrong")).toBeVisible();
  // Copy takes what stands above it: folded, the report too.
  expect(await copied(page)).toBe(`${report}\n\nDone.`);
  const at = (await line.boundingBox())!.y;
  await line.click();
  await expect(line).toHaveAttribute("aria-expanded", "true");
  await expect(steps(page)).toHaveCount(3);
  await expect(prose(page, "Now the fix.")).toBeVisible();
  expect((await line.boundingBox())!.y).toBeCloseTo(at, 0);
  // All of it still ends in sight.
  await expect(page.getByTestId("jump-latest")).toHaveCount(0);
  await expect(
    page.getByRole("status").filter({ hasText: "Copied" }),
  ).toHaveCount(0);
  expect(await copied(page)).toBe("Done.");
  // Opened by hand, it stays open when the conversation is opened again.
  await away(page);
  await expect(line).toHaveAttribute("aria-expanded", "true");
  await line.click();
  await expect(steps(page)).toHaveCount(0);
});

for (const [filled, before] of [
  ["short", 0],
  ["long", 8],
] as const)
  test(`a turn that ends on screen moves nothing, and folds at the next message: ${filled}`, async ({
    page,
  }) => {
    const { asked, said } = writer();
    await opened(page, [
      ...Array.from({ length: before }, (_, turn) =>
        fixed(turn * 20 + 100),
      ).flat(),
      asked(0, "Hello."),
      said(1, "Hello to you."),
    ]);
    await page.evaluate((events) => {
      window.__mockHub!.setStatus("box:host", "a-2-idle", "working");
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events);
    }, fixed(20));
    await expect(prose(page, "Done.").last()).toBeVisible();
    await expect(page.locator(".working-row")).toBeVisible();
    const stands = () =>
      prose(page, "Done.")
        .last()
        .evaluate((e) => e.getBoundingClientRect().y);
    const was = await stands();
    const folded = await lines(page).count();
    await page.evaluate(() =>
      window.__mockHub!.setStatus("box:host", "a-2-idle", "done"),
    );
    await expect(page.locator(".working-row")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Copy answer" }).last(),
    ).toBeVisible();
    expect(await stands()).toBeCloseTo(was, 0);
    await expect(lines(page)).toHaveCount(folded);
    await page.locator(".composer textarea").fill("And the docs?");
    await page.keyboard.press("Enter");
    await expect(lines(page)).toHaveCount(folded + 1);
    await expect(lines(page).last()).toHaveAttribute("aria-expanded", "false");
  });

test("a question and a message sent during the turn stay in sight", async ({
  page,
}) => {
  const { asked, said, ran, chose } = writer();
  await opened(page, [
    asked(0, "Make it faster."),
    said(1, "Looking."),
    ...ran(2, "cat a.go"),
    ...chose(4, 60),
    ...ran(70, "go build"),
    said(72, "Building."),
    asked(80, "Leave the tests alone.", true),
    said(81, "Right."),
    ...ran(82, "cat b.go"),
    said(84, "Reading on."),
    ...ran(85, "go vet"),
    said(90, "Done."),
  ]);
  await expect(lines(page)).toHaveText([
    "Worked for 12s · 2 steps",
    "Worked for 10s · 2 steps",
  ]);
  await expect(page.getByText("Which one?").first()).toBeVisible();
  await expect(prose(page, "Leave the tests alone.")).toBeVisible();
  await expect(prose(page, "Building.")).toHaveCount(0);
});

test("a host agent's line says how long it worked", async ({ page }) => {
  await page.goto("/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  // The page is here, with nothing in it.
  await expect(page.locator(".opening-page")).toHaveCount(0);
  await page.evaluate(
    (events) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events),
    // Newer than anything there, as what has just been written is.
    fixed(900).map((e) => ({ ...e, ts: e.ts!.replace("2026", "2030") })),
  );
  // It ended while the conversation was on screen, which had nothing in it when opened.
  await expect(steps(page)).toHaveCount(3);
  await expect(lines(page)).toHaveCount(0);
  await page.getByRole("button", { name: /a-6-working/ }).click();
  await expect(page).toHaveURL(/a-6-working/);
  await page.getByRole("button", { name: /a-2-idle/ }).click();
  await expect(lines(page).last()).toHaveText(
    "Worked for 4m 12s · 3 steps · 1 failed",
  );
  await expect(lines(page).last()).toHaveAttribute("aria-expanded", "false");
});

test("older messages that arrive leave what's read where it was", async ({
  page,
}) => {
  const events: TranscriptEvent[] = [];
  for (let turn = 0; turn < 30; turn++)
    events.push(
      ...fixed(turn * 20 + 1).map((e) =>
        e.kind === "user" ? { ...e, text: `Fix number ${turn}.` } : e,
      ),
    );
  // Pages of 40 events, the first of which begins inside a turn.
  await opened(page, events, "fold-paged");
  // The turn the page begins in says no numbers, as they'd be a part.
  await expect(lines(page).first()).toHaveText("Worked");
  const before = await page.locator(".msg-user").count();
  // To the top, which reads the earlier messages: where the first one stood before they came.
  const was = await page.getByTestId("transcript").evaluate((log) => {
    log.scrollTop = 0;
    const first = log.querySelector(".msg-user")!;
    return {
      text: first.textContent!.trim(),
      y: first.getBoundingClientRect().y,
    };
  });
  await expect
    .poll(() => page.locator(".msg-user").count())
    .toBeGreaterThan(before);
  await expect
    .poll(async () => {
      const now = page.locator(".msg-user", { hasText: was.text });
      return Math.abs((await now.boundingBox())!.y - was.y);
    })
    .toBeLessThanOrEqual(1);
  // And its beginning there, the turn that had none says its numbers.
  await expect(
    page.getByText("Worked for 4m 12s · 3 steps · 1 failed").first(),
  ).toBeVisible();
});

test("a jump to a step in a group opens the turn and the group", async ({
  page,
}) => {
  const { asked, said, ran } = writer();
  const events = [
    asked(0, "Fix it."),
    said(1, "Looking."),
    ...ran(2, "cat a.go"),
    ...ran(4, "go build"),
    ...ran(6, "go vet"),
    said(8, "Checking."),
    ...ran(9, "cat b.go"),
    said(10, "Done."),
  ];
  const middle = events.filter((e) => e.kind === "call")[1]!;
  await opened(page, events);
  await expect(lines(page)).toHaveAttribute("aria-expanded", "false");
  await page.evaluate(
    (id) => document.querySelector("hub-transcript")!.jumpTo(id),
    middle.id,
  );
  await expect(lines(page)).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByText("go build")).toBeInViewport();
  await expect(page.getByText("go build")).toBeVisible();
});

test("the place holds where the start of a folded turn comes in", async ({
  page,
}) => {
  const { asked, said, ran } = writer();
  const lines = "One line.\n\nAnother.\n\nA third.";
  const events = [
    asked(0, "First."),
    said(1, "Looking."),
    ...ran(2, "make"),
    said(3, "Again."),
    ...ran(4, "make"),
    said(5, "Once more."),
    ...ran(6, "make"),
    said(7, lines),
    asked(8, ["Next.", lines, lines].join("\n")),
  ];
  await page.setViewportSize({ width: 390, height: 420 });
  // A page of two events, and two more at each read back.
  await opened(page, events, "host-midturn");
  const log = page.getByTestId("transcript"),
    next = page.locator(".msg-user", { hasText: "Next." }),
    line = page.locator(".worked-line"),
    earlier = page.getByRole("button", { name: "Load earlier messages" });
  await expect(next).toBeVisible();
  // What's asked for is held, and let through one read at a time: reaching the top reads on
  // by itself.
  const press = () =>
    earlier.evaluateAll((all) => (all[0] as HTMLElement | undefined)?.click());
  const through = () =>
    page.evaluate(() => {
      window.__mockHub!.holdPageReplies("conv.page", false);
      window.__mockHub!.holdPageReplies("conv.page", true);
    });
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("conv.page", true),
  );
  // Four reads bring the steps, which fold, and still not the turn's start.
  for (let had = 4; had <= 10; had += 2) {
    await press();
    await through();
    await expect(log).toHaveAttribute("data-event-count", `${had}`);
  }
  await expect(line).toHaveCount(1);
  await log.evaluate((el) => (el.scrollTop = 0));
  await expect(line).toBeInViewport();
  await expect(next).toBeInViewport();
  const top = async () => (await next.boundingBox())!.y;
  const before = await top();
  // Something under the folded line gets taller as the start is drawn, and only then: the place
  // has to hold whatever the heights are.
  await page.evaluate(() =>
    document.styleSheets[0]!.insertRule(
      '[data-event-count="12"] .said-line { height: 60px }',
    ),
  );
  await press();
  await through();
  await expect(page.getByText("First.")).toBeAttached();
  await expect
    .poll(async () => Math.abs((await top()) - before))
    .toBeLessThan(1);
});
