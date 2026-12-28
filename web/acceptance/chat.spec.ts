import { createHash } from "node:crypto";
import { scanFileMarkdown } from "../lit/file-links.ts";
import type { HubFileView } from "../lit/file-view.ts";
import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "../shared/browser-test.ts";
import type { ChatMessage } from "../shared/chat.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";
import slotCapture from "./fixtures/chat-slots.json" with { type: "json" };

const open = async (page: Page) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("filter-all")).toBeVisible();
};

test("agent message rows use hub delivery facts and transcript bodies", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-peer-states");
  const log = page.getByTestId("transcript");
  const row = (body: string) =>
    log.locator(".step--msg").filter({ hasText: body });

  const sent = row("Read this message");
  await expect(sent.locator(".chip")).toHaveText("read");
  await expect(sent.locator(".msg-dir")).toHaveText("→ Actual recipient");

  const reply = row("Transcript reply body");
  await expect(reply.locator(".msg-dir")).toHaveText("← Actual sender");
  await expect(reply.locator(".chip")).toHaveText("read");
  await reply.click();
  await expect(reply.locator("..").getByText("Auto-reply")).toHaveCount(0);

  const missing = row("Message without a record");
  await expect(missing).toBeVisible();
  await expect(missing.locator(".chip, .msg-dir")).toHaveCount(0);

  const expired = row("Expired transcript body");
  await expect(expired.locator(".chip")).toHaveText("✕ expired");
  await expect(expired.locator(".msg-dir")).toHaveText("→ Actual recipient");

  const answered = row("Answered transcript body");
  await expect(answered.locator(".chip")).toHaveText("replied");
  await answered.click();
  await expect(answered.locator("..").getByText("Auto-reply")).toBeVisible();
});

test("agent message chips in Log describe the row's own delivery with owner chat off", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-peer-states-off");
  const log = page.getByTestId("transcript");
  await expect(page.getByTestId("filter-chat")).toHaveCount(0);
  for (const [body, chip] of [
    ["Unanswered reply body", "read"],
    ["Queued transcript body", "queued"],
    ["Waiting transcript body", "waiting"],
    ["Failed transcript body", "✕ agent gone"],
  ] as const) {
    const row = log.locator(".step--msg").filter({ hasText: body });
    await expect(row.locator(".target")).toHaveText(body);
    await expect(row.locator(".chip")).toHaveText(chip);
  }
});

test("peer overflow preserves the transcript cursor in the page cache", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-peer-states-off");
  await expect(
    page
      .getByTestId("transcript")
      .locator(".step--msg .target")
      .getByText("Read this message"),
  ).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          new Promise<string | undefined>((resolve, reject) => {
            const open = indexedDB.open("hub-lit-v1", 1);
            open.onerror = () => reject(open.error);
            open.onsuccess = () => {
              const db = open.result;
              const request = db
                .transaction("data")
                .objectStore("data")
                .get("page:local/claude/builder");
              request.onsuccess = () => {
                db.close();
                resolve(request.result?.cursor);
              };
              request.onerror = () => {
                db.close();
                reject(request.error);
              };
            };
          }),
      ),
    )
    .toBe("cursor:fixture:gen:pv:181:anchor");
});

test("All keeps an expired unread message at the end with Send again", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-retained");
  const log = page.getByTestId("transcript");
  const card = log.getByTestId("chat-message").last();
  await expect(card).toContainText("Unread message from yesterday");
  await expect(card).toHaveAttribute("data-delivery", "expired");
  await expect(card.locator("+ .chat-meta")).toContainText(
    "Not read within 24 hours.",
  );
  await card
    .locator("+ .chat-meta")
    .getByRole("button", { name: "Send again" })
    .click();
  await expect(page.getByTestId("composer-input")).toHaveValue(
    "Unread message from yesterday",
  );
});

test("All keeps a read attachment-only message after its pending entry ages out", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-retained");
  const log = page.getByTestId("transcript");
  const card = log.locator('[data-chat-msg="msg_unplaced"]');
  await expect(card).toHaveAttribute("data-delivery", "read");
  await expect(
    card.getByRole("button", { name: "Open image: Sign-in.png" }),
  ).toBeVisible();
  await expect(
    card.getByRole("button", { name: "Open image: Expired.png" }),
  ).toBeVisible();
  await expect(
    log.getByTestId("chat-pending").locator('[data-chat-msg="msg_unplaced"]'),
  ).toHaveCount(0);
});

test("All finds an unslotted auto-reply and its owner message beyond the loaded transcript and chat pages", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-retained");
  const log = page.getByTestId("transcript");
  await expect(log.getByText("Current transcript")).toBeVisible();
  const cards = log.getByTestId("chat-message");
  await expect(cards).toHaveCount(68);
  await expect(cards.nth(0)).toHaveAttribute("data-chat-msg", "msg_unplaced");
  await expect(cards.nth(1).getByTestId("chat-reply")).toBeAttached();
  await expect(cards.nth(1)).toContainText("Automatic reply without a slot");
  await expect(cards.nth(2)).toContainText("Newer message 1");
  await expect(cards.nth(66)).toContainText("Newer message 65");
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().conversationReads),
  ).toBe(1);
  const tail: TranscriptEvent = {
    id: "80:0",
    kind: "text",
    text: "Current transcript",
  };
  const read: TranscriptEvent[] = [
    {
      id: "10:0",
      kind: "call",
      callId: "inbox",
      tool: "exec",
      name: "Bash",
      title: "Read the inbox",
    },
    {
      id: "20:0",
      kind: "result",
      callId: "inbox",
      status: "ok",
      lines: 1,
      text: "Channel tool output",
      channel: { msgs: [{ msg: "msg_unplaced", by: "owner", owner: true }] },
    },
  ];
  const reset = (events: TranscriptEvent[]) =>
    page.evaluate(
      (events) => window.__mockHub!.replayChatTranscript(events, []),
      events,
    );
  await reset([...read, tail]);
  await expect(log.locator('[data-chat-msg="msg_unplaced"]')).toHaveAttribute(
    "data-event-id",
    "10:0",
  );
  await reset([tail]);
  await expect(
    log.locator('[data-chat-msg="msg_unplaced"]'),
  ).not.toHaveAttribute("data-event-id", "10:0");
  await expect(log.getByText("Automatic reply without a slot")).toHaveCount(1);
});

test("All retains a deletion from the store when no transcript row references it", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-retained");
  const card = page
    .getByTestId("transcript")
    .locator('[data-chat-msg="msg_unplaced"]');
  await expect(
    card.getByRole("button", { name: "Open image: Sign-in.png" }),
  ).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.appendChat({
      msg: "msg_unplaced",
      thread: "thr_aaaaaaaaaaaaaaaa",
      seq: 2,
      dir: "out",
      peer: { addr: "local/builder", label: "builder" },
      createdAt: 1_700_000_000_000,
      delivery: { state: "read", cancellable: false },
      deleted: true,
      autoReply: false,
      awaitsReply: false,
      attachments: [],
    }),
  );
  await expect(card).toContainText("Message deleted");
  await expect(
    card.getByRole("button", { name: "Open image: Sign-in.png" }),
  ).toHaveCount(0);
  await expect(card).toHaveCount(1);
});

test("All and Chat show the same stored messages without a transcript", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-no-transcript");
  const log = page.getByTestId("transcript");
  const cards = log.getByTestId("chat-message");
  await expect(cards).toHaveCount(5);
  await expect(log.getByText("Start of chat")).toBeVisible();
  await expect(log.getByTestId("chat-reply")).toBeVisible();
  const messages = await cards.allTextContents();
  await page.getByTestId("filter-chat").click();
  await expect(log.getByText("Start of chat")).toBeVisible();
  expect(await cards.allTextContents()).toEqual(messages);
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().conversationReads),
  ).toBe(0);
});

test("turning chat on swaps the virtual transcript for the chat timeline", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-long-toggle");
  const log = page.getByTestId("transcript");
  await expect(log).toHaveAttribute("data-event-count", "151");
  await expect(log.locator(".virtual-turn").first()).toBeAttached();
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByTestId("chat-switch").click();
  await page.getByRole("button", { name: "Close dialog" }).click();
  await expect(
    log.getByTestId("chat-message").filter({
      has: page.getByTestId("chat-reply"),
    }),
  ).toContainText("The test passes");
  await expect(log.locator(".virtual-turn")).toHaveCount(0);
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByTestId("chat-switch").click();
  await page.getByRole("button", { name: "Close dialog" }).click();
  await expect(log.locator(".virtual-turn").first()).toBeAttached();
});

test("All extends its history window when an earlier transcript page arrives", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-earlier");
  const log = page.getByTestId("transcript");
  await expect(log.getByText("Open the draft now?")).toBeAttached();
  const old = log.getByText(
    "Starting on the flaky test now. I'll report back here.",
  );
  await expect(old).toHaveCount(0);
  await expect(log.getByTestId("chat-pending")).toContainText(
    "Open the PR as a draft",
  );
  // The page before this one is steps alone, so the press reads the one before that too.
  await log.getByRole("button", { name: "Load earlier messages" }).click();
  await expect(old).toBeAttached();
  const requests = await page.evaluate(
    () => window.__mockHub!.inspect().historyRequests,
  );
  expect(requests.filter((req) => req.tail)).toHaveLength(1);
  expect(
    requests.filter((req) => req.window).some((req) => req.window?.fromStart),
  ).toBe(true);
});

test("All falls back to stored chat and keeps Stop when conv.open fails", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-open-fails");
  const log = page.getByTestId("transcript");
  await expect(
    log.getByText("Starting on the flaky test now. I'll report back here."),
  ).toBeVisible();
  await expect(log.getByTestId("stop")).toBeVisible();
  await expect(log.getByText("Working ·")).toBeVisible();
  await page.waitForTimeout(650);
  await page.evaluate(() => window.__mockHub!.inputFailure("input_busy"));
  await log.getByTestId("stop").click();
  await expect(log.getByTestId("input-refusal")).toContainText(
    "Stop wasn't sent.",
  );
});

test("Unreadable All pages only the selected conversation", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-unreadable-scoped");
  const log = page.getByTestId("transcript");
  await expect(
    log.getByText("Newer message 65", { exact: true }),
  ).toBeAttached();
  const older = log.getByText("Automatic reply without a slot");
  await expect(older).toHaveCount(0);
  await log.getByRole("button", { name: "Load earlier messages" }).click();
  await expect(older).toBeAttached();
  await expect(
    log.getByText("Unrelated conversation", { exact: false }),
  ).toHaveCount(0);
  await expect(
    log.getByRole("button", { name: "Load earlier messages" }),
  ).toHaveCount(0);
  const requests = await page.evaluate(
    () => window.__mockHub!.inspect().historyRequests,
  );
  expect(requests.map(({ conv, before }) => [conv, !!before])).toEqual([
    ["claude/builder", false],
    ["claude/builder", false],
    ["claude/builder", true],
  ]);
});

test("An empty All page uses its live transcript references when they arrive", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-empty-live");
  const log = page.getByTestId("transcript");
  await expect(
    log.getByText("Newer message 65", { exact: true }),
  ).toBeAttached();
  await expect(log.locator('[data-chat-msg="msg_unplaced"]')).toHaveCount(0);
  const events: TranscriptEvent[] = [
    {
      id: "90:0",
      kind: "call",
      callId: "inbox",
      tool: "exec",
      name: "Bash",
      title: "Read the inbox",
    },
    {
      id: "100:0",
      kind: "result",
      callId: "inbox",
      status: "ok",
      lines: 1,
      text: "Channel tool output",
      channel: { msgs: [{ msg: "msg_unplaced", by: "owner", owner: true }] },
    },
  ];
  await page.evaluate(
    (events) => window.__mockHub!.appendChatEvents(events),
    events,
  );
  await expect(log.locator('[data-chat-msg="msg_unplaced"]')).toHaveAttribute(
    "data-event-id",
    "90:0",
  );
  const windows = await page.evaluate(() =>
    window.__mockHub!.inspect().historyRequests.filter(({ window }) => window),
  );
  expect(windows).toHaveLength(1);
  expect(windows[0]!.window).toMatchObject({
    conv: "claude/builder",
    fromStart: false,
  });
  expect(windows[0]!.window?.since).toBeUndefined();
});

for (const total of [5, 52]) {
  test(`All completes an undated page across wire frames with ${total} messages`, async ({
    page,
  }) => {
    await page.goto(
      `/a/local/builder?mock=1&scenario=chat-undated-${total === 5 ? "short" : "full"}`,
    );
    const log = page.getByTestId("transcript");
    const cards = log.getByTestId("chat-message");
    await expect(
      log.getByText("Undated transcript event", { exact: true }),
    ).toBeAttached();
    await expect(cards).toHaveCount(Math.min(total, 50));
    const windows = () =>
      page.evaluate(() =>
        window
          .__mockHub!.inspect()
          .historyRequests.filter(({ window }) => window),
      );
    const first = await windows();
    expect(first.map(({ limit, before }) => [limit, before])).toEqual([
      [50, undefined],
      [47, `msg_undated${total - 2}`],
    ]);
    expect(
      first.every(
        ({ window }) => !window!.fromStart && window!.since === undefined,
      ),
    ).toBe(true);

    if (total > 50) {
      await expect(log.locator('[data-chat-msg="msg_undated1"]')).toHaveCount(
        0,
      );
      // Pressed where the button is: scrolling up to it, as click() does, reads by itself and
      // may take it away.
      const press = () =>
        log
          .getByRole("button", { name: "Load earlier messages" })
          .dispatchEvent("click");
      await press();
      await expect(
        log.getByText("Earlier transcript event", { exact: true }),
      ).toBeAttached();
      await expect(cards).toHaveCount(total);
      const earlier = (await windows()).at(-1);
      expect(earlier?.before).toBe("msg_undated3");
      expect(earlier?.limit).toBe(50);
      expect(earlier?.window?.fromStart).toBe(false);
      expect(earlier?.window?.since).toBeUndefined();
      await press();
      await expect(
        log.getByText("First transcript event", { exact: true }),
      ).toBeAttached();
      expect(await windows()).toHaveLength(3);
    }
  });
}

test("Unreadable All keeps its own pages after Chat loaded the whole history", async ({
  page,
}) => {
  await page.goto("/?mock=1&scenario=chat-no-transcript-paged");
  const row = page
    .getByTestId("agent-row")
    .filter({ hasText: "builder" })
    .first();
  await expect(row).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("chat.page", true),
  );
  await row.click();
  const requests = () =>
    page.evaluate(() => window.__mockHub!.inspect().historyRequests);
  await expect
    .poll(async () => (await requests()).filter(({ tail }) => tail).length)
    .toBe(1);
  await page.getByTestId("filter-chat").click();
  await expect
    .poll(
      async () =>
        (await requests()).filter(({ conv }) => conv === undefined).length,
    )
    .toBe(1);
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("chat.page", false),
  );

  const log = page.getByTestId("transcript");
  const cards = log.getByTestId("chat-message");
  const earlier = log.getByRole("button", { name: "Load earlier messages" });
  const oldest = log.getByText("Automatic reply without a slot");
  await expect(cards).toHaveCount(50);
  await earlier.click();
  await expect(cards).toHaveCount(68);
  await expect(oldest).toBeAttached();

  await page.getByTestId("filter-all").click();
  await expect(cards).toHaveCount(51);
  await expect(oldest).toHaveCount(0);
  await earlier.click();
  await expect(oldest).toBeAttached();
  await expect(cards).toHaveCount(68);
  await expect(log.locator(".chat-edge")).toHaveText("Start of chat");
});

for (const scenario of ["chat", "chat-open-fails"]) {
  test(`Pending chat stays below Working while history loads (${scenario})`, async ({
    page,
  }) => {
    await page.goto(`/?mock=1&scenario=${scenario}`);
    const row = page
      .getByTestId("needs-you")
      .getByTestId("agent-row")
      .filter({ hasText: "builder" });
    await expect(row).toBeVisible();
    await page.evaluate(() => {
      window.__mockHub!.holdPageReplies("chat.page", true);
      window.__mockHub!.holdPageReplies("chat.msg", true);
    });
    await row.click();
    const log = page.getByTestId("transcript");
    const stop = log.getByTestId("stop");
    const body = "A message while the tail loads";
    await expect(stop).toBeVisible();
    await page.getByTestId("composer-input").fill(body);
    await page.getByTestId("composer-send").click();
    const pending = log.getByTestId("chat-pending").getByText(body);
    await expect(pending).toBeVisible();
    await page.evaluate(() =>
      window.__mockHub!.holdPageReplies("chat.msg", false),
    );
    await expect(
      log
        .getByTestId("chat-pending")
        .locator('[data-delivery="queued"]')
        .getByText(body),
    ).toBeVisible();
    await expect
      .poll(() =>
        pending.evaluate((el) => {
          const working = el
            .closest('[data-testid="transcript"]')!
            .querySelector('[data-testid="stop"]')!;
          return !!(
            working.compareDocumentPosition(el) &
            Node.DOCUMENT_POSITION_FOLLOWING
          );
        }),
      )
      .toBe(true);
    await page.evaluate(() =>
      window.__mockHub!.holdPageReplies("chat.page", false),
    );
    await expect(pending).toHaveCount(1);
  });
}

for (const interruption of ["retry", "reconnect", "agent switch"] as const) {
  test(`All resumes bounded history after ${interruption}`, async ({
    page,
  }) => {
    await page.goto("/?mock=1&scenario=chat-retained");
    const row = page.getByTestId("agent-row").filter({ hasText: "builder" });
    await expect(row).toBeVisible();
    await page.evaluate((interruption) => {
      if (interruption === "retry") window.__mockHub!.failNextHistory();
      else window.__mockHub!.holdHistoryWindows(true);
    }, interruption);
    await row.click();
    const windows = () =>
      page.evaluate(() =>
        window.__mockHub!.inspect().historyRequests.filter((req) => req.window),
      );
    await expect.poll(async () => (await windows()).length).toBe(1);
    if (interruption === "reconnect") {
      await page.evaluate(() => window.__mockHub!.online(false));
      await expect(page.getByTestId("connection-state")).toBeVisible();
      await page.evaluate(() => {
        window.__mockHub!.holdHistoryWindows(false);
        window.__mockHub!.online(true);
      });
    } else if (interruption === "agent switch") {
      await page.getByTestId("back-agents").click();
      await page
        .getByTestId("agent-row")
        .filter({ hasText: "claude" })
        .first()
        .click();
      await page.evaluate(() => window.__mockHub!.holdHistoryWindows(false));
      await expect(
        page
          .getByTestId("transcript")
          .getByText("Automatic reply without a slot"),
      ).toHaveCount(0);
      await page.getByTestId("back-agents").click();
      await row.click();
    }
    await expect(
      page
        .getByTestId("transcript")
        .getByText("Automatic reply without a slot"),
    ).toHaveCount(1);
    const requests = await windows();
    expect(requests.map((req) => req.before)).toEqual(
      interruption === "agent switch"
        ? [undefined, "msg_newer15"]
        : [undefined, undefined, "msg_newer15"],
    );
    expect(requests.every((req) => req.term === "builder")).toBe(true);
  });
}

const fixtureChat = (
  msg: string,
  seq: number,
  createdAt: number,
): ChatMessage => ({
  msg,
  seq,
  createdAt,
  dir: "out",
  thread: "thr_aaaaaaaaaaaaaaaa",
  peer: { addr: "local/builder", label: "builder" },
  conversation: "claude/builder",
  body: msg,
  attachments: [],
  autoReply: false,
  awaitsReply: false,
  delivery: { state: "read", readAt: createdAt, cancellable: false },
});

test("All keeps exact conflicting and shared anchors while loose messages stay in sender order", async ({
  page,
}) => {
  await open(page);
  const clock = 1_800_000_000_000;
  const rows = Array.from({ length: 6 }, (_, i) =>
    fixtureChat(`ordering fixture ${i}`, i + 20, clock + i * 100),
  );
  for (const [index, event] of [
    [1, "80:0"],
    [3, "20:0"],
    [5, "80:0"],
  ] as const) {
    rows[index]!.slot = { key: "claude/builder", event };
  }
  await page.evaluate(
    ({ rows, clock }) =>
      window.__mockHub!.replayChatTranscript(
        [
          {
            id: "10:0",
            kind: "text",
            text: "Opening marker",
            ts: new Date(clock).toISOString(),
          },
          {
            id: "60:0",
            kind: "text",
            text: "Middle marker",
            ts: new Date(clock + 500).toISOString(),
          },
          {
            id: "90:0",
            kind: "text",
            text: "Closing marker",
            ts: new Date(clock + 800).toISOString(),
          },
        ],
        rows,
      ),
    { rows, clock },
  );
  const cards = page
    .getByTestId("chat-message")
    .filter({ hasText: "ordering fixture" });
  await expect(cards).toHaveCount(6);
  for (const [index, event] of [
    [1, "80:0"],
    [3, "20:0"],
    [5, "80:0"],
  ] as const)
    await expect(cards.filter({ hasText: rows[index]!.msg })).toHaveAttribute(
      "data-event-id",
      event,
    );
  const order = await cards.evaluateAll((nodes) =>
    nodes.map((node) => (node as HTMLElement).dataset.chatMsg),
  );
  expect(
    order.filter((msg) =>
      [
        "ordering fixture 0",
        "ordering fixture 2",
        "ordering fixture 4",
      ].includes(msg!),
    ),
  ).toEqual(["ordering fixture 0", "ordering fixture 2", "ordering fixture 4"]);
  expect(order.indexOf(rows[4]!.msg)).toBeGreaterThan(
    order.indexOf(rows[5]!.msg),
  );
});

test("an unslotted owner read moves to its read time", async ({ page }) => {
  await open(page);
  const clock = 1_800_000_000_000;
  const row = {
    ...fixtureChat("Live read fixture", 20, clock + 100),
    delivery: { state: "queued", cancellable: true },
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, clock }) =>
      window.__mockHub!.replayChatTranscript(
        [
          {
            id: "10:0",
            kind: "text",
            text: "Early marker",
            ts: new Date(clock).toISOString(),
          },
          {
            id: "20:0",
            kind: "text",
            text: "Later marker",
            ts: new Date(clock + 200).toISOString(),
          },
        ],
        [row],
      ),
    { row, clock },
  );
  const log = page.getByTestId("transcript");
  const card = log.getByTestId("chat-message").filter({ hasText: row.msg });
  await expect(log.getByTestId("chat-pending")).toContainText(row.msg);
  await page.evaluate(
    ({ row, clock }) =>
      window.__mockHub!.appendChat({
        ...row,
        delivery: { state: "read", cancellable: false, readAt: clock + 300 },
      }),
    { row, clock },
  );
  await expect(card).toHaveAttribute("data-delivery", "read");
  expect(
    await card.evaluate(
      (node) =>
        !!(
          node.compareDocumentPosition(
            [
              ...node
                .closest('[data-testid="transcript"]')!
                .querySelectorAll(".prose"),
            ].find((el) => el.textContent === "Later marker")!,
          ) & Node.DOCUMENT_POSITION_PRECEDING
        ),
    ),
  ).toBe(true);
});

test("synthetic anchors place an unslotted reply between their message times", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-retained");
  await expect(page.getByTestId("filter-all")).toBeVisible();
  const clock = 1_800_000_000_000;
  const rows = [
    {
      ...fixtureChat("First synthetic anchor", 21, clock + 100),
      slot: { key: "claude/builder", event: "20:0" },
    },
    {
      ...fixtureChat("Unslotted timed reply", 22, clock + 200),
      dir: "in",
      autoReply: true,
    },
    {
      ...fixtureChat("Second synthetic anchor", 23, clock + 300),
      slot: { key: "claude/builder", event: "30:0" },
    },
  ] satisfies ChatMessage[];
  await page.evaluate(
    ({ rows, clock }) =>
      window.__mockHub!.replayChatTranscript(
        [
          {
            id: "60:0",
            kind: "text",
            text: "First loaded transcript event",
            ts: new Date(clock + 500).toISOString(),
          },
        ],
        rows,
      ),
    { rows, clock },
  );
  const cards = page
    .getByTestId("chat-message")
    .filter({ hasText: /synthetic anchor|Unslotted timed reply/ });
  await expect(cards).toHaveCount(3);
  await expect(cards.nth(0)).toContainText(rows[0]!.msg);
  await expect(cards.nth(1)).toContainText(rows[1]!.msg);
  await expect(cards.nth(2)).toContainText(rows[2]!.msg);
});

test("All without a transcript preserves the reading position during an earlier page load", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-no-transcript-paged");
  const log = page.getByTestId("transcript");
  const anchor = log
    .getByText("Newer message 33", { exact: true })
    .locator("xpath=ancestor::article");
  await expect(anchor).toBeAttached();
  const earlier = log.getByRole("button", { name: "Load earlier messages" });
  await expect(earlier).toBeAttached();
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("chat.page", true),
  );
  await earlier.evaluate((button) => (button as HTMLButtonElement).click());
  await expect(log.getByText("Loading earlier messages…")).toBeVisible();
  await placeCard(anchor, 40);
  const offset = await cardOffset(anchor);
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("chat.page", false),
  );
  await expect(
    log.getByText("Newer message 1", { exact: true }),
  ).toBeAttached();
  await expect.poll(() => cardOffset(anchor)).toBe(offset);
});

test("a question draft survives when an earlier transcript page moves its gap", async ({
  page,
}) => {
  await open(page);
  const row: ChatMessage = {
    ...fixtureChat("Unslotted question fixture", 20, 1_800_000_000_000),
    dir: "in",
    awaitsReply: true,
    question: {
      question: "Unslotted question fixture",
      allowText: true,
      state: "open",
    },
  };
  await page.evaluate(
    (row) =>
      window.__mockHub!.replayChatTranscript(
        [{ id: "30:0", kind: "text", text: "Loaded transcript" }],
        [row],
      ),
    row,
  );
  const draft = page
    .getByTestId("chat-message")
    .filter({ hasText: row.msg })
    .getByTestId("chat-text");
  await draft.fill("Draft to keep");
  await page.evaluate(() =>
    window.__mockHub!.replayChatTranscript(
      [
        { id: "10:0", kind: "text", text: "Earlier transcript" },
        { id: "30:0", kind: "text", text: "Loaded transcript" },
        { id: "40:0", kind: "text", text: "Later transcript" },
      ],
      [],
    ),
  );
  await expect(page.getByText("Earlier transcript")).toBeAttached();
  await expect(draft).toHaveValue("Draft to keep");
  await page.evaluate(
    (msg) =>
      window.__mockHub!.replayChatTranscript(
        [
          {
            id: "20:0",
            kind: "call",
            callId: "ask",
            tool: "exec",
            name: "Bash",
            title: "Ask the owner",
          },
          {
            id: "25:0",
            kind: "result",
            callId: "ask",
            status: "ok",
            lines: 1,
            text: "Channel result",
            channel: { msgs: [{ msg, by: "agent", owner: true }] },
          },
          { id: "30:0", kind: "text", text: "Loaded transcript" },
        ],
        [],
      ),
    row.msg,
  );
  await expect(
    page.getByTestId("chat-message").filter({ hasText: row.msg }),
  ).toHaveAttribute("data-event-id", "20:0");
  await expect(draft).toHaveValue("Draft to keep");
});

const scrollFixture = async (
  page: Page,
  more: boolean,
  slots?: "all" | "slotless" | "other",
) => {
  if (more) {
    await page.goto("/?mock=1&scenario=chat");
    await expect(page.getByTestId("app-ready")).toBeVisible();
  } else {
    await open(page);
  }
  const count = slots ? 100 : 32;
  const events: TranscriptEvent[] = Array.from({ length: count }, (_, i) => ({
    id: `${10 * (i + 1)}:0`,
    kind: "text",
    text: `Transcript fixture ${i + 1}`,
  }));
  const messages: ChatMessage[] = Array.from(
    { length: more ? 60 : 28 },
    (_, i) => ({
      msg: `msg_${i.toString(36).padStart(16, "s")}`,
      thread: "thr_aaaaaaaaaaaaaaaa",
      seq: i + 1,
      dir: "in",
      peer: { addr: "local/builder", label: "builder" },
      createdAt: 1_800_000_000_000 + i,
      body: `History fixture ${i + 1}`,
      attachments: [],
      awaitsReply: false,
      autoReply: false,
      delivery: { state: "read", cancellable: false },
      ...(more && slots === "all" && i >= 10
        ? { conversation: "claude/another" }
        : {}),
      ...(slots && (i !== 14 || slots !== "slotless")
        ? {
            slot: {
              key:
                i === 14 && slots === "other"
                  ? "claude/older"
                  : "claude/builder",
              event: `${10 * (i + 10)}:0` as const,
            },
          }
        : {}),
    }),
  );
  await page.evaluate(
    ({ events, messages, more }) =>
      window.__mockHub!.replayChatTranscript(
        events,
        messages,
        more
          ? { start: 10, since: messages[48]!.createdAt, storedOnly: true }
          : undefined,
      ),
    { events, messages, more },
  );
  if (more)
    await page
      .getByTestId("agent-row")
      .filter({ hasText: "builder" })
      .first()
      .click();
  const transcript = page.getByTestId("transcript");
  await expect(
    transcript.getByText(`Transcript fixture ${count}`),
  ).toBeVisible();
  const card = (i: number) =>
    transcript.locator(`[data-chat-msg="${messages[i]!.msg}"]`);
  return { transcript, card, newest: messages.at(-1)! };
};

for (const more of [false, true]) {
  test(`opening Chat paints the end first with ${more ? "60" : "28"} cached messages`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: 390, height: 620 },
      hasTouch: true,
    });
    const { transcript, newest } = await scrollFixture(page, more);
    const firstFrame = await transcript.evaluate(
      async (log, { newest, more }) => {
        log.scrollTop = log.scrollHeight - log.clientHeight - 24;
        log.dispatchEvent(new Event("scroll"));
        if (more) window.__mockHub!.holdPageReplies("chat.page", true);
        const painted = new Promise<{ gap: number; visible: boolean }>(
          (resolve) => {
            const sample = () => {
              const card = log.querySelector(`[data-chat-msg="${newest}"]`);
              if (!card) {
                requestAnimationFrame(sample);
                return;
              }
              const bounds = log.getBoundingClientRect();
              const rect = card.getBoundingClientRect();
              resolve({
                gap: log.scrollHeight - log.clientHeight - log.scrollTop,
                visible: rect.top < bounds.bottom && rect.bottom > bounds.top,
              });
            };
            requestAnimationFrame(sample);
          },
        );
        document
          .querySelector<HTMLButtonElement>('[data-testid="filter-chat"]')!
          .click();
        if (more) {
          await new Promise<void>((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
          );
          window.__mockHub!.holdPageReplies("chat.page", false);
        }
        return painted;
      },
      { newest: newest.msg, more },
    );
    expect(firstFrame.visible).toBe(true);
    expect(firstFrame.gap).toBeLessThanOrEqual(1);
    await expect(
      transcript.getByRole("button", { name: "Load earlier messages" }),
    ).toHaveCount(more ? 1 : 0);
    if (more) {
      await expect(
        transcript.getByText("History fixture 60", { exact: true }),
      ).toBeAttached();
      await expect(
        transcript.getByText("History fixture 1", { exact: true }),
      ).toHaveCount(0);
    }
    await page.getByTestId("filter-all").click();
    await expect
      .poll(() =>
        transcript.evaluate(
          (log) => log.scrollHeight - log.clientHeight - log.scrollTop,
        ),
      )
      .toBeLessThanOrEqual(1);
  });
}

const cardOffset = (card: ReturnType<Page["locator"]>) =>
  card.evaluate(
    (el) =>
      el.getBoundingClientRect().top -
      el.closest('[data-testid="transcript"]')!.getBoundingClientRect().top,
  );
const placeCard = (card: ReturnType<Page["locator"]>, offset: number) =>
  card.evaluate((el, offset) => {
    const log = el.closest('[data-testid="transcript"]')!;
    log.scrollTop +=
      el.getBoundingClientRect().top - log.getBoundingClientRect().top - offset;
    log.dispatchEvent(new Event("scroll"));
  }, offset);

for (const more of [false, true]) {
  test(`All opens Chat at the same message offset${more ? " across history pages" : ""}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height: 620 });
    const { transcript, card } = await scrollFixture(page, more, "all");
    const anchor = card(more ? 4 : 14);
    await placeCard(anchor, 34);
    const offset = await cardOffset(anchor);
    const msg = await anchor.getAttribute("data-chat-msg");
    const ordinary = () =>
      page.evaluate(() =>
        window
          .__mockHub!.inspect()
          .historyRequests.filter(
            (req) => !req.tail && !req.window && req.conv === undefined,
          ),
      );
    expect(await ordinary()).toHaveLength(0);
    if (more) {
      const windows = await page.evaluate(() =>
        window.__mockHub!.inspect().historyRequests.filter((req) => req.window),
      );
      expect(windows.at(-1)?.window).toMatchObject({
        conv: "claude/builder",
        fromStart: false,
      });
      await expect(card(20)).toHaveCount(0);
    }
    if (more)
      await page.evaluate(() =>
        window.__mockHub!.holdPageReplies("chat.page", true),
      );
    const first = transcript.evaluate(async (log, msg) => {
      const painted = new Promise<{ msg: boolean; offset: number | null }>(
        (resolve) => {
          const sample = () => {
            if (
              log.getAttribute("data-event-count") !== "0" ||
              !log.querySelector("[data-chat-msg]")
            ) {
              requestAnimationFrame(sample);
              return;
            }
            const el = log.querySelector(`[data-chat-msg="${msg}"]`);
            resolve({
              msg: !!el,
              offset: el
                ? el.getBoundingClientRect().top -
                  log.getBoundingClientRect().top
                : null,
            });
          };
          requestAnimationFrame(sample);
        },
      );
      document
        .querySelector<HTMLButtonElement>('[data-testid="filter-chat"]')!
        .click();
      return painted;
    }, msg);
    await expect(page.getByTestId("filter-chat")).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect.poll(async () => (await ordinary()).length).toBe(1);
    if (more)
      await page.evaluate(() =>
        window.__mockHub!.holdPageReplies("chat.page", false),
      );
    const frame = await first;
    expect(frame.msg).toBe(true);
    expect(frame.offset).not.toBeNull();
    expect(Math.abs(frame.offset! - offset)).toBeLessThanOrEqual(1);
    expect((await ordinary()).map(({ before }) => !!before)).toEqual(
      more ? [false, true] : [false],
    );
  });
}

test("All keeps a message anchor when newer chat belongs to another transcript", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 620 });
  const { transcript, card, newest } = await scrollFixture(page, false, "all");
  const last = card(14);
  await page.evaluate((newest) => {
    for (let i = 0; i < 10; i++) {
      window.__mockHub!.appendChat({
        ...newest,
        msg: `msg_eeeeeeeeeeeeeee${i}`,
        createdAt: newest.createdAt + i + 1,
        slot: { key: "claude/another", event: "10:0" },
        body: `Another conversation message ${i + 1}`,
      });
    }
  }, newest);
  await expect(
    transcript.getByText("Another conversation message 10"),
  ).toHaveCount(0);
  await placeCard(last, 24);
  const offset = await cardOffset(last);
  await page.getByTestId("filter-chat").click();
  await expect.poll(() => cardOffset(last)).toBe(offset);
  await expect(
    transcript.getByText("Another conversation message 10"),
  ).toBeAttached();
});

test("Show in context opens the earlier All with its unread delivery states", async ({
  page,
}) => {
  await open(page);
  const clock = 1_800_000_000_000;
  const oldKey = "claude/earlier";
  const rows: ChatMessage[] = [
    {
      ...fixtureChat("Earlier cancelled message", 30, clock),
      conversation: oldKey,
      delivery: { state: "cancelled", cancellable: false },
    },
    {
      ...fixtureChat("Earlier anchored reply", 31, clock + 1),
      dir: "in",
      conversation: oldKey,
      slot: { key: oldKey, event: "10:0" },
    },
  ];
  await page.evaluate(
    (rows) => rows.forEach((row) => window.__mockHub!.appendChat(row)),
    rows,
  );
  const log = page.getByTestId("transcript");
  await expect(log.getByText("Earlier cancelled message")).toHaveCount(0);
  await page.getByTestId("filter-chat").click();
  await expect(log.getByText("Earlier cancelled message")).toBeVisible();
  await log
    .getByTestId("chat-message")
    .filter({ hasText: "Earlier anchored reply" })
    .getByTestId("chat-context")
    .click();
  await expect(page.getByTestId("filter-all")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(log.getByText("Earlier cancelled message")).toHaveCount(1);
  await expect(log.getByText("Open the draft now?")).toHaveCount(0);
});

for (const slots of ["all", "slotless", "other"] as const) {
  test(`Chat opens All at a slot when its anchor is ${slots}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height: 620 });
    const { transcript, card } = await scrollFixture(page, false, slots);
    await transcript.evaluate((log) => {
      log.scrollTop = log.scrollHeight;
    });
    await page.getByTestId("filter-chat").click();
    await expect(transcript.getByText("Start of chat")).toBeAttached();
    await placeCard(card(14), 24);
    const offset = await cardOffset(card(14));
    await page.getByTestId("filter-all").click();
    await expect(transcript.getByText("Transcript fixture 100")).toBeAttached();
    if (slots === "other") {
      await expect(card(14)).toHaveCount(0);
      await expect(card(15)).toBeInViewport();
    } else
      await expect
        .poll(async () => Math.abs((await cardOffset(card(14))) - offset))
        .toBeLessThanOrEqual(1);
  });
}

test("All and Chat share a message without a slot and All and Log share a transcript anchor", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 620 });
  const { transcript, card } = await scrollFixture(page, false);
  const tab = (filter: string) => page.getByTestId(`filter-${filter}`);
  await tab("chat").click();
  await expect(card(9)).toBeAttached();
  await placeCard(card(9), 24);
  const messageOffset = await cardOffset(card(9));
  await tab("all").click();
  await expect.poll(() => cardOffset(card(9))).toBe(messageOffset);
  const raw = transcript.locator('[data-event-id="160:0"]');
  await placeCard(raw, 0);
  const offset = await cardOffset(raw);
  for (const filter of ["log", "all"]) {
    await tab(filter).click();
    await expect.poll(() => cardOffset(raw)).toBe(offset);
  }
});

for (const filter of ["all", "chat", "log"]) {
  test(`only the loading row appears before the first page in ${filter}`, async ({
    page,
  }) => {
    await page.goto("/?mock=1&scenario=chat");
    const agent = page
      .getByTestId("needs-you")
      .getByTestId("agent-row")
      .filter({ hasText: "builder" });
    await expect(agent).toBeVisible();
    await page.evaluate((filter) => {
      window.__mockHub!.holdPageReplies("conv.page", true);
      if (filter === "chat")
        window.__mockHub!.holdPageReplies("chat.page", true);
    }, filter);
    await agent.click();
    await page.getByTestId(`filter-${filter}`).click();
    const transcript = page.getByTestId("transcript");
    await expect(transcript).toHaveText("Loading chat…");
    await expect(
      page.getByRole("button", { name: "Load earlier messages" }),
    ).toHaveCount(0);
    await page.evaluate(() =>
      window.__mockHub!.holdPageReplies("conv.page", false),
    );
    if (filter === "chat") {
      await expect(transcript).toHaveText("Loading chat…");
      await page.evaluate(() =>
        window.__mockHub!.holdPageReplies("chat.page", false),
      );
      await expect(transcript.getByText("Open the draft now?")).toBeVisible();
    } else {
      await expect(
        transcript.getByText(
          "Running the auth tests first to see the failure.",
        ),
      ).toBeVisible();
    }
    await expect(transcript.getByText("Loading chat…")).toHaveCount(0);
  });
}

test("wrapped and legacy sends render once in All and Chat", async ({
  page,
}) => {
  await open(page);
  const capture = slotCapture.claude;
  const key = "claude/builder";
  const [literal, wrapped] = capture.messages.slice(2, 4) as ChatMessage[];
  const rows: ChatMessage[] = [
    { ...literal!, slot: { key, event: "29:0" } },
    { ...wrapped!, body: "Wrapped command chat", slot: { key, event: "49:0" } },
    {
      ...wrapped!,
      msg: "msg_zzzzzzzzzzzzzzzz",
      body: "Legacy unplaced chat",
      senderConv: key,
    },
  ];
  const events = capture.events
    .filter(
      (event) =>
        !(
          "callId" in event &&
          event.callId === "call-2" &&
          event.kind === "result"
        ),
    )
    .map((event) => ({ ...event })) as TranscriptEvent[];
  const command = events.find(
    (event) => event.kind === "call" && event.callId === "call-2",
  );
  if (command?.kind === "call") delete command.channel;
  await page.evaluate(
    ({ events, rows }) => window.__mockHub!.replayChatTranscript(events, rows),
    { events, rows },
  );
  const transcript = page.getByTestId("transcript");
  const cards = transcript.getByTestId("chat-message").filter({
    hasText: /Sent at the slot|Wrapped command chat|Legacy unplaced chat/,
  });
  await expect(cards).toHaveCount(3);
  await expect(cards.nth(0)).toHaveAttribute("data-event-id", "20:0");
  await expect(cards.nth(1)).toHaveAttribute("data-event-id", "49:0");
  await expect(cards.nth(2)).toContainText("Legacy unplaced chat");
  await page.getByTestId("filter-chat").click();
  await expect(cards).toHaveCount(3);
  const slotless = cards.filter({ hasText: "Legacy unplaced chat" });
  await expect(slotless.getByTestId("chat-context")).toHaveCount(0);
  const wrappedCard = transcript.getByTestId("chat-message").filter({
    hasText: "Wrapped command chat",
  });
  await wrappedCard.getByTestId("chat-context").click();
  await expect(page.getByTestId("filter-all")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect(wrappedCard).toHaveAttribute("data-event-id", "49:0");
});

test("the composer and queued card reflect the idle wake state", async ({
  page,
}) => {
  await open(page);
  const composer = page.locator("#composer-hint");
  const queued = page.getByTestId("chat-pending").locator(".chat-meta");
  const expectHints = async (text: string) => {
    await expect(composer).toContainText(text);
    await expect(queued).toContainText(text);
  };
  await expectHints("builder gets it when its turn ends");
  await page.evaluate(() =>
    window.__mockHub!.setStatus("local", "builder", "idle"),
  );
  await expectHints("builder gets it now");
  await page.evaluate(() => window.__mockHub!.setChatIdleWake(false));
  await expectHints("builder gets it at its next turn");
  await page.evaluate(() => window.__mockHub!.setChatIdleWake(true));
  await expectHints("builder gets it now");
});

test("the chat switch holds each target after the acknowledgement", async ({
  page,
}) => {
  await open(page);
  await page.getByRole("button", { name: "More", exact: true }).click();
  const toggle = page.getByTestId("chat-switch");
  for (const target of [false, true]) {
    await expect(toggle).toHaveAttribute("aria-checked", String(!target));
    await page.evaluate(() => window.__mockHub!.holdChatSwitchUpdates(true));
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-disabled", "true");
    await expect(toggle).toHaveAttribute("aria-busy", "false");
    await expect(toggle).toHaveAttribute("aria-checked", String(target));
    await expect(toggle.getByText(/Turning (on|off)/)).toHaveCount(0);
    await expect(page.getByTestId("filter-all")).toHaveCount(target ? 0 : 1);
    await page.evaluate(() => window.__mockHub!.holdChatSwitchUpdates(false));
    await expect(toggle).toHaveAttribute("aria-disabled", "false");
    await expect(toggle).toHaveAttribute("aria-checked", String(target));
    await expect(page.getByTestId("filter-all")).toHaveCount(target ? 1 : 0);
  }
});

test("the chat switch shows the reported state after five seconds without an update", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.evaluate(() => window.__mockHub!.holdChatSwitchUpdates(true));
  const toggle = page.getByTestId("chat-switch");
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-disabled", "true");
  await expect(toggle).toHaveAttribute("aria-busy", "false");
  await expect(toggle).toHaveAttribute("aria-checked", "false");
  await page.clock.fastForward(5000);
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  await expect(toggle).toHaveAttribute("aria-disabled", "false");
});

// At a desk ⋯ is a menu, which has no close button.
for (const width of [360, 800]) {
  test(`the close button shares the chat sheet title row at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 800 });
    await open(page);
    await page.getByRole("button", { name: "More", exact: true }).click();
    const sheet = page.getByRole("dialog", { name: "Conversation" });
    await expect(sheet).toBeVisible();
    const distance = await sheet.evaluate((element) => {
      const center = (selector: string) => {
        const box = element.querySelector(selector)!.getBoundingClientRect();
        return box.top + box.height / 2;
      };
      return Math.abs(center(".sheet-close") - center(".chat-sheet-head"));
    });
    expect(distance).toBeLessThanOrEqual(2);
    await sheet.getByRole("button", { name: "Close dialog" }).click();
    await expect(sheet).toHaveCount(0);
  });
}

test("sheets without a chat title retain their close button layout", async ({
  page,
}) => {
  await page.goto("/a/local/claude?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.getByRole("button", { name: "More", exact: true }).click();
  const oldSheet = page.getByRole("dialog", { name: "Conversation" });
  const oldClose = oldSheet.getByRole("button", { name: "Close dialog" });
  await expect(oldSheet.locator(".chat-sheet-head")).toHaveCount(0);
  const [sheetBox, closeBox] = [
    (await oldSheet.boundingBox())!,
    (await oldClose.boundingBox())!,
  ];
  // In the corner: its mark ends where the text does.
  expect(closeBox.x + closeBox.width).toBeCloseTo(
    sheetBox.x + sheetBox.width - 13,
    0,
  );
  await oldClose.click();

  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await page.getByRole("button", { name: /^Connection: .*Details$/ }).click();
  const healthSheet = page.getByRole("dialog", { name: "Connection details" });
  const healthClose = healthSheet.getByRole("button", { name: "Close dialog" });
  await expect(healthSheet.locator(".chat-sheet-head")).toHaveCount(0);
  await expect(healthClose).toHaveCSS("float", "right");
  await expect(healthClose).toHaveCSS("position", "static");
  await healthClose.click();
  await expect(healthSheet).toHaveCount(0);
});

test("Show in context is quiet and leaves the message head height unchanged", async ({
  newPage,
}) => {
  const page = await newPage({
    viewport: { width: 360, height: 800 },
    hasTouch: true,
  });
  await open(page);
  const head = page.getByTestId("chat-reply");
  await expect(head).toBeVisible();
  const target = head.getByTestId("chat-context");
  await expect(target).toHaveCount(0);
  const height = (await head.boundingBox())!.height;

  await page.getByTestId("filter-chat").click();
  await expect(target).toBeVisible();
  await expect(target).toHaveCSS("border-width", "0px");
  await expect(target).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  expect((await target.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  expect((await head.boundingBox())!.height).toBe(height);
});

test("chat occupies transcript slots and the filter routes the same draft", async ({
  page,
}) => {
  await open(page);
  const log = page.getByTestId("transcript");
  await expect(log.getByTestId("chat-reply")).toHaveCount(1);
  await expect(log.getByTestId("chat-pending")).toContainText("◷ Queued");
  await expect(
    log.getByText("Running the auth tests first to see the failure."),
  ).toBeVisible();
  await page.getByTestId("composer-input").fill("Preserve this draft");
  await page.getByTestId("filter-chat").click();
  await expect(log.getByTestId("chat-reply")).toHaveCount(1);
  await expect(
    log.getByText("Running the auth tests first to see the failure."),
  ).toHaveCount(0);
  await expect(
    log.getByText("Also check what users see when the refresh fails."),
  ).toBeVisible();
  await expect(page.getByTestId("composer-input")).toHaveValue(
    "Preserve this draft",
  );
  await log
    .getByTestId("chat-message")
    .filter({ hasText: "Fixed." })
    .getByTestId("chat-context")
    .click();
  await expect(page.getByTestId("filter-all")).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await page.getByTestId("filter-log").click();
  await expect(log.getByTestId("chat-message")).toHaveCount(0);
  await expect(
    log.getByText("Running the auth tests first to see the failure."),
  ).toBeVisible();
  await expect(page.getByTestId("chat-attach")).toHaveCount(0);
  await expect(page.getByTestId("composer-input")).toHaveValue(
    "Preserve this draft",
  );
  await page.getByTestId("filter-all").click();
  await expect(page.getByTestId("chat-attach")).toBeVisible();
  await page.getByTestId("composer-send").click();
  const queued = log
    .getByTestId("chat-pending")
    .getByTestId("chat-message")
    .filter({ hasText: "Preserve this draft" });
  await expect(queued).toHaveAttribute("data-delivery", "queued");
  await queued
    .locator("+ .chat-meta")
    .getByRole("button", { name: "Cancel" })
    .click();
  await expect(queued).toHaveAttribute("data-delivery", "cancelled");
  await expect(page.getByTestId("composer-input")).toHaveValue("");
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().sends),
  ).toHaveLength(0);
});

test("chat question can be answered from the transcript", async ({ page }) => {
  await open(page);
  const card = page
    .getByTestId("chat-message")
    .filter({ hasText: "Open the draft now?" });
  await expect(card.getByTestId("chat-send")).toBeDisabled();
  await card.getByRole("radio", { name: "Open it now", exact: true }).click();
  await expect(card.getByTestId("chat-send")).toBeEnabled();
  await card.getByTestId("chat-send").click();
  await expect(card).toContainText("You chose Open it now");
  await expect(card.getByTestId("chat-option")).toHaveCount(0);
});

for (const multiSelect of [false, true]) {
  test(`chat ${multiSelect ? "checkboxes" : "radio buttons"} show their selection and leave room for the label at 360px`, async ({
    newPage,
  }) => {
    const page = await newPage({
      viewport: { width: 360, height: 800 },
      hasTouch: true,
    });
    await open(page);
    if (multiSelect) {
      const { messages } = slotCapture.claude;
      const question: ChatMessage = {
        ...(messages[2] as ChatMessage),
        msg: "msg_eeeeeeeeeeeeeeee",
        body: "Open the draft now?",
        awaitsReply: true,
        question: {
          question: "Open the draft now?",
          options: [
            { label: "Open it now" },
            { label: "Wait", hint: "Keep the current draft" },
          ],
          multiSelect: true,
          allowText: true,
          state: "open",
        },
      };
      await page.evaluate(
        (question) => window.__mockHub!.appendChat(question),
        question,
      );
    }
    await page.getByTestId("filter-chat").click();
    const card = page
      .getByTestId("chat-message")
      .filter({ hasText: "Open the draft now?" });
    const role = multiSelect ? "checkbox" : "radio";
    const first = card.getByRole(role, { name: "Open it now", exact: true });
    const label = card
      .locator(".opt .label")
      .filter({ hasText: "Open it now" });
    await expect(first).not.toBeChecked();
    expect(
      await label.evaluate((element) => {
        const range = document.createRange();
        range.selectNodeContents(element);
        return range.getClientRects().length;
      }),
    ).toBe(1);

    await first.press("1");
    await expect(first).toBeChecked();
    // T3 Code's control: 18 px on touch.
    expect(await first.boundingBox()).toMatchObject({ width: 18, height: 18 });
    if (multiSelect) {
      await expect(first).toHaveCSS("background-image", /^url\(/);
      await expect(card.locator(".opt .desc")).toHaveText(
        "Keep the current draft",
      );
    } else {
      // Checked is a filled accent disc with a white centre.
      await expect(first).toHaveCSS("background-image", /^radial-gradient\(/);
    }
    const second = card.getByRole(role, { name: /^Wait/ });
    await second.click();
    await expect(second).toBeChecked();
    await expect(first).toBeChecked({ checked: multiSelect });
  });
}

test("chat chrome follows the touch and desktop measurements", async ({
  newPage,
}) => {
  for (const colorScheme of ["light", "dark"] as const) {
    for (const [width, height] of [
      [390, 844],
      [390, 450],
      [1440, 900],
    ] as const) {
      const touch = width === 390;
      const page = await newPage({
        viewport: { width, height },
        colorScheme,
        hasTouch: touch,
        deviceScaleFactor: touch ? 2 : 1,
      });
      await open(page);
      const chrome = async () =>
        page.evaluate(() => {
          const box = (selector: string) =>
            document.querySelector(selector)?.getBoundingClientRect();
          return {
            header: box(".conv-header")?.height ?? 0,
            filter: box(".filter-bar")?.height ?? 0,
            dock: box(".conversation-dock")?.height ?? 0,
            attach: box("[data-testid=chat-attach]")?.width ?? 0,
            field: box("[data-testid=composer-input]")?.width ?? 0,
          };
        });
      const on = await chrome();
      expect(on.header).toBe(52);
      expect(on.filter).toBe(touch ? 45 : 37);
      // T3 Code's composer: 32 px controls with a mouse, the field across the card.
      expect(on.attach).toBe(touch ? 44 : 32);
      if (touch) expect(on.field).toBe(348);
      const send = page.getByTestId("chat-send");
      await send.scrollIntoViewIfNeeded();
      const pin = await send.evaluate((button) => {
        const r = button.getBoundingClientRect();
        const dock = document
          .querySelector(".conversation-dock")!
          .getBoundingClientRect();
        return (
          r.bottom <= dock.top &&
          r.top >= 0 &&
          button.contains(
            document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2),
          )
        );
      });
      expect(pin).toBe(true);
      await page.getByRole("button", { name: "More", exact: true }).click();
      const prompt = page.locator(".sheet-prompts .prompt-row");
      await expect(prompt.locator("time")).toHaveText(/\d\d:\d\d/);
      await expect
        .poll(async () => (await prompt.boundingBox())?.height ?? 0)
        .toBeGreaterThanOrEqual(touch ? 44 : 32);
      await page.getByTestId("chat-switch").click();
      await expect(page.getByTestId("filter-all")).toHaveCount(0);
      await page.keyboard.press("Escape");
      await page.evaluate(() =>
        window.__mockHub!.setStatus("local", "builder", "idle"),
      );
      await expect(page.locator("#composer-hint")).toHaveCount(0);
      const off = await chrome();
      console.log(JSON.stringify({ width, height, colorScheme, on, off }));
      // The state line sits inside the composer card's bottom row, so it adds no height.
      expect(on.dock - off.dock).toBe(0);
      await page.close();
    }
  }
});

test("attachment controls show the tray and the keyboard-accessible viewer", async ({
  page,
}) => {
  await page.route("**/v1/blob/**", async (route) => {
    if (route.request().method() === "PUT") {
      await route.fulfill({
        status: 201,
        contentType: "application/json",
        body: "{}",
      });
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "image/png",
      body: Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+hcKEAAAAASUVORK5CYII=",
        "base64",
      ),
    });
  });
  await open(page);
  const thumb = page.getByRole("button", { name: "Open image: Sign-in.png" });
  await thumb.click();
  const viewer = page.getByTestId("viewer");
  await expect(viewer).toContainText("1 of 2");
  await page.keyboard.press("ArrowRight");
  await expect(viewer).toContainText("2 of 2");
  await expect(viewer).toContainText("Expired.png");
  await page.keyboard.press("Escape");
  await expect(viewer).toHaveCount(0);
  await expect(thumb).toBeFocused();
  await page.locator("input[type=file]").setInputFiles([
    { name: "first.log", mimeType: "text/plain", buffer: Buffer.from("First") },
    {
      name: "second.log",
      mimeType: "text/plain",
      buffer: Buffer.from("Second"),
    },
  ]);
  const chips = page.getByTestId("chat-tray").getByTestId("chat-chip");
  await expect(chips).toHaveCount(2);
  await expect(chips.first()).toContainText("5 B");
  const draft =
    "Also check what users see when the refresh fails. Before and after the token expires:";
  await page.getByTestId("composer-input").fill(draft);
  for (const [width, height, expected] of [
    [390, 844, 182],
    [1440, 900, 158],
  ] as const) {
    await page.setViewportSize({ width, height });
    await expect
      .poll(
        async () =>
          (await page.locator(".conversation-dock").boundingBox())?.height,
      )
      .toBe(expected);
    console.log(
      JSON.stringify({ width, height, attachments: 2, dock: expected }),
    );
  }
  await page.getByRole("button", { name: "Remove first.log" }).click();
  await expect(chips).toHaveCount(1);
});

test("Chat pages older history and shows the exact start edge", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-earlier");
  await expect(
    page.getByTestId("transcript").getByText("Open the draft now?"),
  ).toBeAttached();
  await page.getByTestId("filter-chat").click();
  const transcript = page.getByTestId("transcript");
  const latest = transcript.getByText("Open the draft now?");
  const earliest = transcript.getByText(
    "Starting on the flaky test now. I'll report back here.",
  );
  await expect(latest).toBeVisible();
  await expect(earliest).toHaveCount(0);
  const earlier = transcript.getByRole("button", {
    name: "Load earlier messages",
  });
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("chat.page", true),
  );
  await earlier.click();
  await expect(transcript.getByText("Loading earlier messages…")).toBeVisible();
  await expect(latest).toBeVisible();
  await page.evaluate(() =>
    window.__mockHub!.holdPageReplies("chat.page", false),
  );
  await expect(
    transcript.getByText("Also check what users see when the refresh fails."),
  ).toBeVisible();
  await expect(earliest).toHaveCount(0);
  await earlier.click();
  await expect(earliest).toBeVisible();
  await expect(earlier).toHaveCount(0);
  await expect(transcript.locator(".chat-edge")).toHaveText("Start of chat");
  const requests = await page.evaluate(() =>
    window
      .__mockHub!.inspect()
      .historyRequests.filter((request) => !request.tail && !request.window),
  );
  expect(requests).toHaveLength(3);
  expect(requests.map(({ before }) => before)).toEqual([
    undefined,
    "msg_eeeeeeeeeeeeeeee",
    "msg_bbbbbbbbbbbbbbbb",
  ]);
  expect(requests.every((request) => request.conv === undefined)).toBe(true);
});

test("Chat keeps its own contiguous pages after All loaded an old tail", async ({
  page,
}) => {
  await page.goto("/a/local/builder?mock=1&scenario=chat-retained");
  const log = page.getByTestId("transcript");
  const tail = log.locator('[data-chat-msg="msg_expired"]');
  await expect(tail).toBeVisible();
  await page.getByTestId("filter-chat").click();
  await expect(log.getByTestId("chat-message")).toHaveCount(50);
  await expect(tail).toHaveCount(0);
  const row: ChatMessage = {
    msg: "msg_expired",
    thread: "thr_aaaaaaaaaaaaaaaa",
    seq: 1,
    dir: "out",
    peer: { addr: "local/builder", label: "builder" },
    createdAt: 1,
    conversation: "claude/builder",
    body: "Old tail after a live read",
    attachments: [],
    awaitsReply: false,
    autoReply: false,
    delivery: { state: "read", readAt: 50, cancellable: false },
  };
  await page.evaluate((old) => {
    window.__mockHub!.appendChat(old);
    window.__mockHub!.appendChat({
      ...old,
      msg: "msg_new_live",
      seq: 100,
      createdAt: 1_800_000_000_000,
      body: "New live owner message",
      delivery: { state: "queued", cancellable: true },
    });
  }, row);
  const fresh = log.getByText("New live owner message");
  await expect(fresh).toBeAttached();
  await page.evaluate(
    (old) =>
      window.__mockHub!.appendChat({
        ...old,
        msg: "msg_new_live",
        seq: 100,
        createdAt: 1_800_000_000_000,
        body: "New live owner message",
      }),
    row,
  );
  await expect(fresh).toBeAttached();
  await expect(tail).toHaveCount(0);
  await log.getByRole("button", { name: "Load earlier messages" }).click();
  await expect(tail).toContainText("Old tail after a live read");
  await expect(log.locator(".chat-edge")).toHaveText("Start of chat");
});

test("Chat appends live changes without transcript access and divides conversations", async ({
  page,
}) => {
  await open(page);
  const transcript = page.getByTestId("transcript");
  await expect(transcript.getByTestId("chat-reply")).toBeVisible();
  const reads = await page.evaluate(
    () => window.__mockHub!.inspect().conversationReads,
  );
  await page.getByTestId("filter-chat").click();
  await expect(transcript.locator(".chat-edge")).toHaveText("Start of chat");
  const row = {
    ...slotCapture.claude.messages[2]!,
    msg: "msg_wwwwwwwwwwwwwwww",
    body: "Live message without a conversation",
    createdAt: 1_800_000_000_000,
  } as ChatMessage;
  await page.evaluate((row) => window.__mockHub!.appendChat(row), row);
  await expect(transcript.getByText(row.body!)).toBeVisible();
  await expect(transcript.getByText("New conversation")).toHaveCount(0);
  const next = {
    ...row,
    msg: "msg_zzzzzzzzzzzzzzzz",
    createdAt: row.createdAt + 1,
    senderConv: "claude/next",
    body: "Live message from the next conversation",
  };
  await page.evaluate((row) => window.__mockHub!.appendChat(row), next);
  await expect(transcript.getByText("New conversation")).toBeVisible();
  const last = transcript.getByTestId("chat-message").last();
  await expect(last).toContainText(next.body);
  await page.evaluate((row) => window.__mockHub!.appendChat(row), {
    ...next,
    deleted: true as const,
  });
  await expect(last).toContainText("Message deleted");
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().conversationReads),
  ).toBe(reads);
});

test("offline chat has a cancellable Hold and sends remaining cards on reconnect", async ({
  page,
}) => {
  await open(page);
  const log = page.getByTestId("transcript");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(page.getByTestId("connection-state")).toBeVisible();
  expect(
    await page.getByTestId("filter-all").evaluate((button) => {
      const { x, y, width, height } = button.getBoundingClientRect();
      return button.contains(
        document.elementFromPoint(x + width / 2, y + height / 2),
      );
    }),
  ).toBe(true);
  const field = page.getByTestId("composer-input"),
    send = page.getByTestId("composer-send");
  await field.fill("Cancel this held message");
  await send.click();
  const first = log
    .getByTestId("chat-message")
    .filter({ hasText: "Cancel this held message" });
  await expect(first).toHaveAttribute("data-delivery", "held");
  await first
    .locator("+ .chat-meta")
    .getByRole("button", { name: "Cancel" })
    .click();
  await expect(first).toHaveCount(0);
  await field.fill("Send this message on reconnect");
  await send.click();
  const second = log
    .getByTestId("chat-message")
    .filter({ hasText: "Send this message on reconnect" });
  await expect(second).toHaveAttribute("data-delivery", "held");
  await page.evaluate(() => {
    window.__mockHub!.chatReadiness("connecting");
    window.__mockHub!.online(true);
  });
  await expect(page.getByTestId("connection-state")).toBeHidden();
  await expect(second).toHaveAttribute("data-delivery", "held");
  await page.evaluate(() => window.__mockHub!.chatReadiness("unrefreshed"));
  await expect(page.getByTestId("filter-all")).toHaveCount(0);
  expect(
    await page.evaluate(() => window.__mockHub!.inspect().chatRequests),
  ).toHaveLength(0);
  await page.evaluate(() => window.__mockHub!.chatReadiness("ready"));
  await expect(second).toHaveAttribute("data-delivery", "queued");
  await expect(second).toHaveCount(1);
});

// The capture keeps the wire tags, slot ordering and message bodies from the
// isolated CLIs. Offsets and identities are normalized and command text omitted.
for (const [kind, positions] of [
  ["claude", ["20:0", "40:0", "60:0", "60:0", "80:0", "100:0"]],
  ["codex", ["30:0", "60:0", "90:0", "90:0", "120:0", "140:0"]],
] as const) {
  test(`renders ${kind} CLI chat cards at the captured slots`, async ({
    page,
  }) => {
    await open(page);
    const { events, messages } = slotCapture[kind];
    await page.evaluate(
      ({ events, messages }) =>
        window.__mockHub!.replayChatTranscript(events, messages),
      {
        events: events as TranscriptEvent[],
        messages: messages as ChatMessage[],
      },
    );
    const cards = page
      .getByTestId("transcript")
      .locator(
        messages.map(({ msg }) => `[data-chat-msg="${msg}"]`).join(", "),
      );
    await expect(cards).toHaveCount(positions.length);
    for (const [index, messageIndex] of [2, 3, 0, 1, 4, 5].entries()) {
      const card = cards.nth(index);
      await expect(card).toHaveAttribute("data-event-id", positions[index]!);
      await expect(card).toContainText(messages[messageIndex]!.body);
    }
  });
}

for (const openContext of [false, true]) {
  test(`fills an unfiltered paging gap ${openContext ? "from Show in context" : "through Load earlier"}`, async ({
    page,
  }) => {
    await page.goto("/a/local/builder?mock=1&scenario=chat-gap");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const transcript = page.getByTestId("transcript");
    await expect(
      transcript.getByText("Running the auth tests first to see the failure."),
    ).toBeVisible();
    await page.evaluate(() => window.__mockHub!.advanceChatTail());
    await page.getByTestId("filter-chat").click();
    const card = transcript.locator('[data-chat-msg="msg_aaaaaaaaaaaaaaaa"]');
    await expect(card).toHaveAttribute("data-event-id", "219:0");
    if (openContext) {
      await card.getByTestId("chat-context").click();
    } else {
      await page.getByTestId("filter-all").click();
      await expect(transcript.getByText("The new tail")).toBeVisible();
      await expect(
        transcript.getByText("An ordinary event in the gap"),
      ).toHaveCount(0);
      // Not click(): scrolling up to the button reads by itself and may take it away.
      await transcript
        .getByRole("button", { name: "Load earlier messages" })
        .dispatchEvent("click");
    }
    await expect(page.getByTestId("filter-all")).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(
      transcript.getByText("An ordinary event in the gap"),
    ).toBeVisible();
    await expect(card).toHaveAttribute("data-event-id", "219:0");
  });
}

test("attachment names show the escaped bidi control in text and download links", async ({
  page,
}) => {
  await open(page);
  const { events, messages } = slotCapture.claude;
  const hostile = "invoice\u202egnp.sh";
  const safe = "invoice\\u202egnp.sh";
  const rows = [...messages] as ChatMessage[];
  rows[2] = {
    ...rows[2]!,
    attachments: [
      {
        id: "blb_gggggggggggggggg",
        name: hostile,
        bytes: 4,
        media: "text/plain",
        kind: "text",
        url: "/v1/blob/blb_gggggggggggggggg?t=fixture",
      },
    ],
  };
  await page.evaluate(
    ({ events, rows }) => window.__mockHub!.replayChatTranscript(events, rows),
    {
      events: events as TranscriptEvent[],
      rows,
    },
  );
  const link = page
    .getByTestId("transcript")
    .getByRole("link")
    .filter({ hasText: safe });
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("download", safe);
  await expect(link.locator(".file-detail b")).toHaveCSS(
    "unicode-bidi",
    "isolate",
  );
});

test("Retry uses the refused message's attachments and a new client ID", async ({
  page,
}) => {
  await page.route("**/v1/blob/**", (route) =>
    route.fulfill({ status: 201, contentType: "application/json", body: "{}" }),
  );
  await open(page);
  const input = page.locator("input[type=file]");
  await input.setInputFiles({
    name: "original.log",
    mimeType: "text/plain",
    buffer: Buffer.from("original"),
  });
  await page.getByTestId("composer-input").fill("Original draft");
  const send = page.getByTestId("composer-send");
  await expect(send).toBeEnabled();
  await page.evaluate(() => window.__mockHub!.failNextChat());
  await send.click();
  const failed = page
    .getByTestId("chat-message")
    .filter({ hasText: "Original draft" });
  await expect(failed).toHaveAttribute("data-delivery", "refused");
  await page.getByRole("button", { name: "Remove original.log" }).click();
  await input.setInputFiles({
    name: "other.log",
    mimeType: "text/plain",
    buffer: Buffer.from("other"),
  });
  await page.getByTestId("composer-input").fill("Unrelated draft");
  await expect(send).toBeEnabled();
  await failed
    .locator("+ .chat-meta")
    .getByRole("button", { name: "Retry" })
    .click();
  await expect(failed).toHaveAttribute("data-delivery", "queued");
  const requests = await page.evaluate(
    () => window.__mockHub!.inspect().chatRequests,
  );
  expect(requests).toHaveLength(2);
  expect(requests[0]!.attachments).toHaveLength(1);
  expect(requests[1]!.attachments).toEqual(requests[0]!.attachments);
  expect(requests[1]!.body).toBe("Original draft");
  expect(requests[1]!.cid).not.toBe(requests[0]!.cid);
  await expect(page.getByTestId("composer-input")).toHaveValue(
    "Unrelated draft",
  );
  await expect(page.getByTestId("chat-tray")).toContainText("other.log");
});

function checkedFileLinks(
  body: string,
  paths: { path: string; line?: number; heading?: string }[],
) {
  return scanFileMarkdown(body).links.flatMap((link, occurrence) => {
    const file = paths[occurrence];
    return file
      ? [
          {
            occurrence,
            digest: createHash("sha256")
              .update(`${link.start}:${link.end}:${link.target}`)
              .digest("hex"),
            machine: "local",
            ...file,
          },
        ]
      : [];
  });
}

test("a coordinator's file that comes late still opens", async ({ page }) => {
  await page.clock.install();
  await open(page);
  const path = "/fixtures/slow.txt";
  const body = "[Open the slow one](slow.txt)";
  const row = {
    ...fixtureChat("msg_slow_file", 20, 1_800_000_000_000),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: 5,
        modified: row.createdAt,
        data: btoa("here\n"),
      });
      window.__mockHub!.appendChat(row);
      window.__mockHub!.answerFiles("late");
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open the slow one" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await page.clock.runFor(30_000);
  await expect(view).toContainText(
    "No answer yet. The file shows here when it comes.",
  );
  await page.evaluate(() => window.__mockHub!.answerFiles("now"));
  await expect(view.locator("#L1")).toContainText("here");
});

test("a checked chat file link opens the current file at its line", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/notes.txt";
  const body = "[Open at line 42](notes.txt:42) and [older](old.txt)";
  const row = {
    ...fixtureChat("msg_file_fixture", 20, 1_800_000_000_000),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path, line: 42 }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      const text = Array.from(
        { length: 100 },
        (_, i) => `Content on line ${i + 1}`,
      ).join("\n");
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: text.length,
        modified: row.createdAt,
        data: btoa(text),
      });
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );

  const message = page.locator('[data-chat-msg="msg_file_fixture"]');
  await expect(message.getByText("older (old.txt)")).toBeVisible();
  const link = message.getByRole("link", { name: "Open at line 42" });
  await link.click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  const line = view.locator("#L42");
  await expect(line).toContainText("Content on line 42");
  await expect(line).toHaveClass(/file-line--selected/);
  await expect(line).toBeInViewport();
  await page.keyboard.press("Escape");
  await expect(view).toHaveCount(0);
  await expect(link).toBeFocused();

  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, {
      kind: "text",
      size: 3,
      modified: 1_800_000_000_001,
      data: btoa("new"),
    });
  }, path);
  await link.click();
  await expect(view.getByRole("status")).toHaveText(
    "Line 42 is past the end of the file (1 line). It may have changed since the link was sent.",
  );
});

test("linked raster images use the file download URL in the viewer", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/pixel.png";
  const download = "/v1/file?fixture=pixel";
  const png = Buffer.from(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGOor6//DwAFewJ94ITM6gAAAABJRU5ErkJggg==",
    "base64",
  );
  const row = {
    ...fixtureChat("msg_image_file", 21, 1_800_000_000_002),
    dir: "in",
    body: "![Open image](pixel.png)",
    fileLinks: checkedFileLinks("![Open image](pixel.png)", [{ path }]),
  } satisfies ChatMessage;
  await page.route("**/v1/file?fixture=pixel", (route) =>
    route.fulfill({ body: png, contentType: "image/png" }),
  );
  await page.evaluate(
    ({ row, path, download, size }) => {
      window.__mockHub!.setFile(
        path,
        { kind: "image", size, modified: row.createdAt },
        download,
      );
      window.__mockHub!.appendChat(row);
    },
    { row, path, download, size: png.length },
  );
  await page.getByRole("link", { name: "Open image" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(
    view.getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", download);
  const image = view.getByRole("img", { name: "pixel.png" });
  await expect(image).toHaveAttribute("src", download);
  await expect
    .poll(() =>
      image.evaluate((node) => (node as HTMLImageElement).naturalWidth),
    )
    .toBe(1);
});

test("a file record cannot activate a different occurrence", async ({
  page,
}) => {
  await open(page);
  const body = "[Wrong](other.txt)";
  const row = {
    ...fixtureChat("msg_wrong_file", 22, 1_800_000_000_003),
    dir: "in",
    body,
    fileLinks: checkedFileLinks("[Right](right.txt)", [
      { path: "/fixtures/right.txt" },
    ]),
  } satisfies ChatMessage;
  await page.evaluate((row) => window.__mockHub!.appendChat(row), row);
  const message = page.locator('[data-chat-msg="msg_wrong_file"]');
  await expect(message).toContainText("Wrong (other.txt)");
  // Include a matching record to wait for asynchronous verification on the row.
  const goodBody = "[Live](good.txt)";
  await page.evaluate((row) => window.__mockHub!.appendChat(row), {
    ...row,
    msg: "msg_right_file",
    body: goodBody,
    fileLinks: checkedFileLinks(goodBody, [{ path: "/fixtures/good.txt" }]),
  });
  await expect(page.getByRole("link", { name: "Live" })).toBeVisible();
  await expect(message.getByRole("link")).toHaveCount(0);
});

test("chat fences and code spans keep file links and never show marker characters", async ({
  page,
}) => {
  await open(page);
  const body =
    "````md\n```\n````\n[After backticks](a.txt)\n\n~~~md\n```\n~~~\n[After tildes](b.txt)\n\n``a ` b``\n[After inline code](c.txt)\n\n\\` [Inert fallback](d.txt) ` \ue006";
  const row = {
    ...fixtureChat("msg_code_file", 23, 1_800_000_000_004),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(
      body,
      ["a", "b", "c", "d"].map((name) => ({ path: `/fixtures/${name}.txt` })),
    ),
  } satisfies ChatMessage;
  await page.evaluate((row) => window.__mockHub!.appendChat(row), row);
  const message = page.locator('[data-chat-msg="msg_code_file"]');
  for (const name of ["After backticks", "After tildes", "After inline code"]) {
    await expect(message.getByRole("link", { name })).toBeVisible();
  }
  await expect(message).toContainText("Inert fallback (d.txt)");
  await expect(
    message.getByRole("link", { name: "Inert fallback" }),
  ).toHaveCount(0);
  await expect(message).not.toContainText("\ue006");
});

test("large linked text bounds the line window around a late line", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/long.txt";
  const body = "[Start](long.txt) and [Late](long.txt:30000)";
  const row = {
    ...fixtureChat("msg_long_file", 24, 1_800_000_000_005),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }, { path, line: 30_000 }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      const text = "x\n".repeat(50_000);
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: text.length,
        modified: row.createdAt,
        data: btoa(text),
      });
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  const view = page.getByRole("dialog", { name: "File viewer" });
  await page.getByRole("link", { name: "Start", exact: true }).click();
  await expect(view.getByRole("status")).toHaveText(
    "Showing lines 1–20,000 of 50,000. Download for the rest.",
  );
  await expect(view.locator(".file-line")).toHaveCount(20_000);
  await view.getByRole("button", { name: "Close file" }).click();
  await page.getByRole("link", { name: "Late", exact: true }).click();
  await expect(view.getByRole("status")).toHaveText(
    "Showing lines 20,000–39,999 of 50,000. Download for the rest.",
  );
  await expect(view.locator(".file-line")).toHaveCount(20_000);
  await expect(view.locator("#L30000")).toHaveClass(/file-line--selected/);
  await expect(view.locator("#L30000")).toBeInViewport();
});

test("file Escape works after clicking text and the header escapes bidi controls", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/dir\u202e/name\u202e.txt";
  const body = "[Escaped name](note.txt)";
  const row = {
    ...fixtureChat("msg_escaped_file", 25, 1_800_000_000_006),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: 4,
        modified: row.createdAt,
        data: btoa("text"),
      });
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  const link = page.getByRole("link", { name: "Escaped name" });
  await link.click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(view.locator(".viewer-details b")).toHaveText("name\\u202e.txt");
  await expect(view.locator(".viewer-details small")).toContainText(
    "/fixtures/dir\\u202e",
  );
  await view.locator(".file-line-text").click();
  await expect(
    view.getByRole("button", { name: "Close file" }),
  ).not.toBeFocused();
  await page.keyboard.press("Escape");
  await expect(view).toHaveCount(0);
  await expect(link).toBeFocused();
});

test("Download renews an expiring link before a native click", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  const path = "/fixtures/sample.bin";
  const body = "[Binary sample](sample.bin)";
  const row = {
    ...fixtureChat("msg_download_file", 26, 1_800_000_000_007),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(
        path,
        { kind: "binary", size: 24, modified: row.createdAt },
        "/v1/file?t=expired",
        120_000,
      );
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  await page.route("**/v1/file?t=expired", (route) =>
    route.fulfill({ status: 403 }),
  );
  await page.route("**/v1/file?t=fresh", (route) =>
    route.fulfill({
      body: "fixture",
      headers: {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": 'attachment; filename="sample.bin"',
      },
    }),
  );
  await page.getByRole("link", { name: "Binary sample" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(
    view.getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", "/v1/file?t=expired");
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, { error: "gone" }, "/v1/file?t=fresh");
  }, path);
  await page.clock.fastForward(65_000);
  const downloadLink = view.getByRole("link", {
    name: "Download",
    exact: true,
  });
  await expect(downloadLink).toHaveAttribute("href", "/v1/file?t=fresh");
  // Let the original URL expire before activating its replacement.
  await page.clock.fastForward(60_000);
  await page.evaluate(() => {
    document.addEventListener("click", (event) => {
      if (
        !(event.target instanceof HTMLAnchorElement) ||
        !event.target.download
      )
        return;
      queueMicrotask(() => {
        document.body.dataset.directDownload = String(
          event.isTrusted && !event.defaultPrevented,
        );
      });
    });
  });
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    downloadLink.click(),
  ]);
  expect(download.url()).toMatch(/t=fresh$/);
  await expect(page.locator("body")).toHaveAttribute(
    "data-direct-download",
    "true",
  );
  await expect(view.getByText("Not a text file.")).toBeVisible();
});

test("large linked Markdown finds a late reference heading with an earlier definition", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/chapters.md";
  const body = "[Open later chapter](chapters.md#topic-1)";
  const row = {
    ...fixtureChat("msg_late_heading", 27, 1_800_000_000_008),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path, heading: "topic-1" }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      const text =
        "[docs]: https://example.test/guide\n\n# Topic\n\n" +
        "Body line\n".repeat(30_000) +
        "\n# [Topic][docs]\nLater section.";
      window.__mockHub!.setFile(path, {
        kind: "text",
        size: text.length,
        modified: row.createdAt,
        data: btoa(text),
      });
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open later chapter" }).click();
  const view = page.getByRole("dialog", { name: "File viewer" });
  await expect(view.getByRole("status")).toHaveText(
    "Showing lines 10,008–30,007 of 30,007. Download for the rest.",
  );
  await expect(view.getByRole("heading", { name: "Topic" })).toBeInViewport();
  await expect(
    view.getByRole("heading", { name: "Topic" }).getByRole("link"),
  ).toHaveAttribute("href", "https://example.test/guide");
  await expect(view.getByText("Later section.")).toBeVisible();
});

for (const withFileLink of [false, true]) {
  test(`chat Markdown caps padded cells ${withFileLink ? "with" : "without"} file link substitutions`, async ({
    page,
  }) => {
    await open(page);
    const table = [
      Array(100).fill("Heading").join("|"),
      Array(100).fill("---").join("|"),
      ...Array(120).fill("item|detail"),
    ].join("\n");
    const row = {
      ...fixtureChat("msg_table_budget", 28, 1_800_000_000_009),
      dir: "in",
      body:
        (withFileLink ? "[Sample](notes.txt)\n\n" : "") +
        table +
        "\n\n" +
        table,
    } satisfies ChatMessage;
    await page.evaluate((row) => window.__mockHub!.appendChat(row), row);
    const message = page.locator('[data-chat-msg="msg_table_budget"]');
    await expect(message.locator("table")).toHaveCount(2);
    await expect(message.locator("th, td")).toHaveCount(20_000);
  });
}

test("file views explain busy reads and hide downloads for unknown oversize files", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/sample.txt";
  const body = "[Open sample](sample.txt)";
  const row = {
    ...fixtureChat("msg_busy_file", 29, 1_800_000_000_010),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(path, { error: "read_pending" });
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  const link = page.getByRole("link", { name: "Open sample" });
  const view = page.getByRole("dialog", { name: "File viewer" });
  await link.click();
  await expect(view.getByRole("status")).toHaveText(
    "Still waiting for an earlier read of this file. Try again later.",
  );
  await view.getByRole("button", { name: "Close file" }).click();
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, { error: "busy" });
  }, path);
  await link.click();
  await expect(view.getByRole("status")).toHaveText(
    /^Too many files are being read on .+\. Try again shortly\.$/,
  );
  await view.getByRole("button", { name: "Close file" }).click();
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, {
      kind: "unknown_large",
      size: 0,
      modified: 1_800_000_000_010,
    });
  }, path);
  await link.click();
  await expect(view.getByText("Over 1 MiB, not shown here.")).toBeVisible();
  await expect(view.locator(".viewer-details small")).toContainText(
    "Over 1 MiB",
  );
  await expect(view.getByRole("link", { name: /Download/ })).toHaveCount(0);
});

for (const extension of ["md", "txt"]) {
  test(`file view escapes a missing heading in .${extension}`, async ({
    page,
  }) => {
    await open(page);
    const path = `/fixtures/example.${extension}`;
    const body = `[Open example](example.${extension}#left%E2%80%AEright)`;
    const row = {
      ...fixtureChat("msg_missing_heading", 30, 1_800_000_000_011),
      dir: "in",
      body,
      fileLinks: checkedFileLinks(body, [{ path, heading: "left\u202eright" }]),
    } satisfies ChatMessage;
    await page.evaluate(
      ({ row, path }) => {
        window.__mockHub!.setFile(path, {
          kind: "text",
          size: 6,
          modified: row.createdAt,
          data: btoa("sample"),
        });
        window.__mockHub!.appendChat(row);
      },
      { row, path },
    );
    await page.getByRole("link", { name: "Open example" }).click();
    const view = page.getByRole("dialog", { name: "File viewer" });
    await expect(view.getByRole("status")).toHaveText(
      "No heading “left\\u202eright” in the file now. It may have changed since the link was sent.",
    );
  });
}

test("a detached file view discards the open response and its ticket", async ({
  page,
}) => {
  await open(page);
  const path = "/fixtures/detached.txt";
  const body = "[Open detached file](detached.txt)";
  const row = {
    ...fixtureChat("msg_detached_view", 31, 1_800_000_000_012),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(
        path,
        {
          kind: "text",
          size: 6,
          modified: row.createdAt,
          data: btoa("sample"),
        },
        "/v1/file?t=detached",
      );
      const view = document.querySelector<HubFileView>("hub-file-view")!;
      const chat = view.model.chat;
      const request = chat.request.bind(chat);
      chat.request = async (message) => {
        const response = await request(message);
        if (message.t === "file.open" && message.path === path) {
          view.remove();
          setTimeout(async () => {
            await view.updateComplete;
            const ticket = view.querySelector(
              'a[aria-label="Download file"][href]',
            );
            document.body.dataset.detachedDownload = ticket
              ? "installed"
              : "discarded";
          }, 0);
        }
        return response;
      };
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open detached file" }).click();
  await expect(page.locator("body")).toHaveAttribute(
    "data-detached-download",
    "discarded",
  );
});

test("file ticket renewal backs off and resumes when the page becomes visible", async ({
  page,
}) => {
  await page.clock.install();
  await open(page);
  const path = "/fixtures/renew.txt";
  const body = "[Open renewable file](renew.txt)";
  const row = {
    ...fixtureChat("msg_ticket_backoff", 32, 1_800_000_000_013),
    dir: "in",
    body,
    fileLinks: checkedFileLinks(body, [{ path }]),
  } satisfies ChatMessage;
  await page.evaluate(
    ({ row, path }) => {
      window.__mockHub!.setFile(
        path,
        {
          kind: "text",
          size: 6,
          modified: row.createdAt,
          data: btoa("sample"),
        },
        "/v1/file?t=initial",
        120_000,
      );
      const view = document.querySelector<HubFileView>("hub-file-view")!;
      const chat = view.model.chat;
      const request = chat.request.bind(chat);
      let calls = 0;
      chat.request = async (message) => {
        if (message.t === "file.ticket" && message.path === path) {
          document.body.dataset.ticketCalls = String(++calls);
          if (document.hidden || calls < 6) return undefined;
        }
        return request(message);
      };
      window.__mockHub!.appendChat(row);
    },
    { row, path },
  );
  await page.getByRole("link", { name: "Open renewable file" }).click();
  const download = page.getByRole("link", { name: "Download file" });
  await expect(download).toHaveAttribute("href", "/v1/file?t=initial");
  await page.clock.pauseAt(
    new Date(await page.evaluate(() => Date.now() + 1_000)),
  );
  const calls = (count: number) =>
    expect(page.locator("body")).toHaveAttribute(
      "data-ticket-calls",
      String(count),
    );
  await page.clock.fastForward(65_000);
  await calls(1);
  for (const [attempt, delay] of [3_000, 6_000, 12_000, 30_000].entries()) {
    await page.clock.fastForward(delay - 100);
    await calls(attempt + 1);
    await page.clock.fastForward(100);
    await calls(attempt + 2);
  }

  const visibility = (hidden: boolean) =>
    page.evaluate((hidden) => {
      Object.defineProperty(document, "hidden", {
        configurable: true,
        value: hidden,
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }, hidden);
  await visibility(true);
  await page.clock.fastForward(60_000);
  await calls(5);
  await expect(download).toHaveCount(0);
  await page.evaluate((path) => {
    window.__mockHub!.setFile(path, { error: "gone" }, "/v1/file?t=renewed");
  }, path);
  await visibility(false);
  await calls(6);
  await expect(download).toHaveAttribute("href", "/v1/file?t=renewed");
  await expect(
    page.getByRole("dialog", { name: "File viewer" }).getByText("sample"),
  ).toBeVisible();
});
