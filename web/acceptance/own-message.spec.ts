import { expect, test } from "../shared/browser-test.ts";

// The user's own messages in a conversation.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

test("a message the hub cut stands once, and whole after Show more", async ({
  page,
}) => {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(() => {
    window.__mockHub!.setFetch(
      "long1",
      "claude/a-2-idle",
      "Here is the report.\nthe middle of it\nIts last line.",
    );
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "user",
        source: "prompt",
        text: "Here is the report.",
        more: { h: "long1", lines: 900, bytes: 40000, tail: "Its last line." },
      },
    ]);
  });
  const said = page.locator(".msg-user");
  await expect(said).toContainText("Its last line.");
  const transcript = page.getByTestId("transcript");
  await expect(transcript.getByText("Here is the report.")).toHaveCount(1);
  await said.getByRole("button", { name: /^Show more/ }).click();
  await expect(said).toContainText("the middle of it");
  await expect(said.getByRole("button", { name: /^Show more/ })).toHaveCount(0);
  await expect(transcript.getByText("Here is the report.")).toHaveCount(1);
});

const report = Array.from(
  { length: 40 },
  (_, i) => `Line ${i + 1} of it.`,
).join("\n");

for (const [at, viewport] of [
  ["a desk", { width: 1150, height: 800 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test(`a long message of one's own is folded until Show all, at ${at}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await page.goto(idle);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const transcript = page.getByTestId("transcript");
    await expect(transcript).toBeVisible();
    await page.evaluate((report) => {
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        { id: "900:0", kind: "user", source: "prompt", text: report },
        {
          id: "901:0",
          kind: "user",
          source: "prompt",
          text: report.split("\n").slice(0, 13).join("\n"),
        },
      ]);
    }, report);
    const [long, short] = [
      page.locator(".msg-user").first(),
      page.locator(".msg-user").last(),
    ];
    const lines = (words: typeof long) =>
      words.locator(".message-text").evaluate((el) => {
        const bubble = el.closest(".msg-user")!;
        const style = getComputedStyle(bubble);
        return Math.round(
          (bubble.getBoundingClientRect().height -
            parseFloat(style.paddingTop) -
            parseFloat(style.paddingBottom)) /
            parseFloat(style.lineHeight),
        );
      });
    // One line over what folds to is no reason to fold.
    await expect(short.getByRole("button")).toHaveCount(0);
    expect(await lines(short)).toBe(13);
    const all = long.getByRole("button", { name: "Show all" });
    await expect(all).toBeVisible();
    // Twelve lines and the button.
    expect(await lines(long)).toBeLessThan(16);
    // Opening it at the end of the conversation keeps its beginning where it is.
    await all.scrollIntoViewIfNeeded();
    await long.evaluate((el) =>
      el.closest("[data-testid=transcript]")!.scrollTo(0, 1e6),
    );
    const top = () => long.evaluate((el) => el.getBoundingClientRect().top);
    const before = await top();
    await all.click();
    await expect(all).toHaveCount(0);
    expect(await lines(long)).toBe(40);
    await expect.poll(top).toBe(before);
    // It stays open when the conversation is come back to.
    await page.evaluate(() => history.pushState(null, "", "/?mock=1"));
    await page.evaluate(() => dispatchEvent(new PopStateEvent("popstate")));
    await page.goBack();
    await expect(long).toContainText("Line 40 of it.");
    await expect(all).toHaveCount(0);
    expect(await lines(long)).toBe(40);
  });

test("a message that failed is folded, with what's to be done about it in sight", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  await expect(field).toBeVisible();
  await page.evaluate(() => window.__mockHub!.failNextBox("not_written"));
  await field.fill(report);
  await page.getByTestId("composer-send").click();
  const failed = page.getByTestId("pending-message");
  await expect(failed.getByTestId("send-refusal")).toBeInViewport();
  await expect(failed.getByRole("button", { name: "Show all" })).toBeVisible();
});

test("Show all on a folded message the hub cut asks for the rest of it too", async ({
  page,
}) => {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate((report) => {
    window.__mockHub!.setFetch(
      "long2",
      "claude/a-2-idle",
      `${report}\nthe middle of it\nIts last line.`,
    );
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "user",
        source: "prompt",
        text: report,
        more: { h: "long2", lines: 900, bytes: 40000, tail: "Its last line." },
      },
    ]);
  }, report);
  // One button while it's folded, with what its press reads.
  const said = page.locator(".msg-user");
  await expect(said.getByRole("button")).toHaveText(
    /^\s*Show all · 900 lines · 40 KB\s*$/,
  );
  await said.getByRole("button").click();
  await expect(said).toContainText("the middle of it");
  await expect(said.getByRole("button")).toHaveCount(0);
});

test("wide words that fill the screen are folded however few they are", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  // Fourteen lines of twenty, under 300 characters, each of which wraps.
  await page.evaluate(() =>
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        kind: "user",
        source: "prompt",
        text: Array(14).fill("W".repeat(20)).join("\n"),
      },
    ]),
  );
  await expect(page.getByRole("button", { name: "Show all" })).toBeVisible();
});

const opening = "The same words open both reports. ".repeat(40);

test("opening one message leaves another that begins alike folded", async ({
  page,
}) => {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  await page.evaluate(
    (texts) =>
      window.__mockHub!.appendEvents(
        "box:host",
        "claude/a-2-idle",
        texts.map((text, i) => ({
          id: `${900 + i}:0`,
          kind: "user",
          source: "prompt",
          text,
        })),
      ),
    ["first", "second"].map((end) => `${opening}\n${report}\n${end}`),
  );
  const said = page.locator(".msg-user");
  await said.first().getByRole("button", { name: "Show all" }).click();
  // Drawn anew, as when the conversation is come back to.
  await page.evaluate(() => history.pushState(null, "", "/?mock=1"));
  await page.evaluate(() => dispatchEvent(new PopStateEvent("popstate")));
  await page.goBack();
  await expect(said.last()).toContainText("second");
  await expect(said.first().getByRole("button")).toHaveCount(0);
  await expect(
    said.last().getByRole("button", { name: "Show all" }),
  ).toBeVisible();
});

test("opened while it waited, a message stays open in the conversation", async ({
  page,
}) => {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  await expect(field).toBeVisible();
  await page.evaluate(() => window.__mockHub!.failNextBox("unacknowledged"));
  await field.fill(report);
  await page.getByTestId("composer-send").click();
  const waiting = page.getByTestId("pending-message");
  await waiting.getByRole("button", { name: "Show all" }).click();
  await page.evaluate((text) => {
    const { rid } = window.__mockHub!.inspect().sends[0]!.request;
    window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
      {
        id: "900:0",
        uid: `u${rid.slice(1, 17)}`,
        kind: "user",
        source: "prompt",
        text,
      },
    ]);
  }, report);
  await expect(waiting).toHaveCount(0);
  const filed = page.locator(".msg-user");
  await expect(filed).toContainText("Line 40 of it.");
  await expect(filed.getByRole("button")).toHaveCount(0);
});
