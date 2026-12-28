import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

const m = "box:b-scenario";
const path = "/work/notes.md";
const shot = "/work/shot.png";
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const link = (page: Page) =>
  page.locator("a.file-link", { hasText: "the line" });
const opens = (page: Page) =>
  page.evaluate(
    () => (window.__mockHub!.inspect() as { fileOpens: unknown[] }).fileOpens,
  );

async function open(page: Page) {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
}

async function notes(page: Page) {
  await page.evaluate(
    ({ m, path }) => {
      const hub = window.__mockHub!;
      const body = "[local destination](./host.txt)\nsecond line in box\n";
      hub.setFile(path, {
        kind: "text",
        size: 4,
        modified: 0,
        data: btoa("Host"),
      });
      hub.setFile(
        path,
        { kind: "text", size: body.length, modified: 0, data: btoa(body) },
        "/v1/file?t=notes",
        600000,
        undefined,
        m,
      );
      hub.appendEvents(m, "claude/a-scenario", [
        {
          id: "900:0",
          kind: "text",
          text: "See [the line](notes.md:2) and [the preview](notes.md).",
          boxLinks: [
            { target: "notes.md:2", path, line: 2 },
            { target: "notes.md", path },
          ],
        },
      ]);
    },
    { m, path },
  );
}

test("box files out open at the line, return with Back and keep Markdown local", async ({
  page,
}) => {
  await open(page);
  await notes(page);
  await link(page).click();
  await expect(view(page).locator("#L2")).toHaveClass(/file-line--selected/);
  await expect(view(page)).toContainText("second line in box");
  await expect(view(page)).toContainText("Box agent-working");
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("download", /Box agent-working.*notes.md/);
  await page.goBack();
  await expect(view(page)).toBeHidden();
  await page.locator("a.file-link", { hasText: "the preview" }).click();
  await expect(view(page)).toContainText("local destination");
  await expect(
    view(page).getByRole("link", { name: "local destination" }),
  ).toHaveCount(0);
  expect(await opens(page)).toEqual([
    { m, path },
    { m, path },
  ]);
});

async function picture(
  page: Page,
  step: boolean,
  sized = true,
  /** What an answer goes on to say under its picture. */
  rest = "",
) {
  const events: TranscriptEvent[] = step
    ? [
        {
          id: "900:0",
          kind: "call",
          callId: "r",
          tool: "read",
          name: "Read",
          title: "shot.png",
          path: shot,
        },
        {
          id: "901:0",
          kind: "result",
          callId: "r",
          status: "ok",
          lines: 0,
          text: "",
          images: [{ media: "image/png", bytes: 100, width: 600, height: 400 }],
        },
      ]
    : [
        {
          id: "900:0",
          kind: "text",
          text: `![Screen](shot.png)${rest}`,
          boxLinks: [
            {
              target: "shot.png",
              path: shot,
              ...(sized ? { width: 600, height: 400 } : {}),
            },
          ],
        },
      ];
  const png = await page.evaluate(() => {
    const canvas = document.createElement("canvas");
    canvas.width = 600;
    canvas.height = 400;
    const context = canvas.getContext("2d")!;
    context.fillStyle = "#426ba0";
    context.fillRect(0, 0, 600, 400);
    return canvas.toDataURL().split(",")[1]!;
  });
  await page.route("**/v1/file?*", (route) =>
    route.fulfill({
      contentType: "image/png",
      body: Buffer.from(png, "base64"),
    }),
  );
  await page.evaluate(
    ({ events, shot, m }) => {
      window.__mockHub!.setFile(
        shot,
        { kind: "image", size: 100, modified: 0 },
        "/v1/file?t=shot&v=signed",
        2000,
        undefined,
        m,
      );
      window.__mockHub!.appendEvents(m, "claude/a-scenario", events);
    },
    { events, shot, m },
  );
}

for (const step of [false, true])
  test(`box files out load a picture in ${step ? "an opened step" : "an answer"} and renew that version`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1150, height: 800 });
    await open(page);
    await picture(page, step);
    if (step) {
      const row = page.getByTestId("tool-toggle").last();
      await expect(row).toContainText("shot.png");
      expect(await opens(page)).toEqual([]);
      await row.click();
      await expect(page.getByText("Open file", { exact: true })).toBeVisible();
    }
    await expect(page.locator(".picture-frame img")).toHaveAttribute(
      "src",
      "/v1/file?t=shot&v=signed",
    );
    expect(await opens(page)).toEqual([{ m, path: shot }]);
    const frame = (await page.locator(".picture-frame").boundingBox())!;
    expect(frame.width / frame.height).toBeCloseTo(1.5, 1);
    await page
      .locator(".picture-frame img")
      .evaluate((img) => (img as HTMLImageElement).decode());
    await page.locator(".picture-open").click();
    await expect(view(page)).toContainText("Box agent-working");
    await expect
      .poll(() =>
        page.evaluate(
          () =>
            (window.__mockHub!.inspect() as { fileVersions: unknown[] })
              .fileVersions,
        ),
      )
      .toContainEqual({ m, v: "signed" });
  });

const state = (page: Page, phase: "stopped" | "running" | "starting") =>
  page.evaluate(
    (phase) => window.__mockHub!.patchBox("b-scenario", { phase }),
    phase,
  );
const download = (page: Page) =>
  view(page).locator('[aria-label="Download file"]');

test("a picture that the hub couldn't measure, its box stopped, takes its shape once it loads", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1150, height: 800 });
  await open(page);
  await state(page, "stopped");
  await picture(page, false, false);
  const frame = page.locator(".picture-frame");
  await expect(frame).toContainText("is stopped");
  await state(page, "running");
  await expect(frame.locator("img")).toBeVisible();
  await expect
    .poll(async () => {
      const { width, height } = (await frame.boundingBox())!;
      return width / height;
    })
    .toBeCloseTo(1.5, 1);
});

for (const [size, viewport] of [
  ["a desk", { width: 1150, height: 800 }],
  ["a phone", { width: 390, height: 844 }],
] as const)
  test(`the text stays as a picture just above it takes its shape, ${size}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await open(page);
    await state(page, "stopped");
    const lines = Array.from(
      { length: 60 },
      (_, i) => `Line ${i} of what follows.`,
    );
    await picture(page, false, false, `\n\n${lines.join("\n\n")}`);
    const frame = page.locator(".picture-frame");
    await expect(frame).toContainText("is stopped");
    // The reader is further down the same message, the card just out of sight.
    await frame.evaluate((card) => {
      const log = card.closest("[data-testid=transcript]")!;
      log.scrollTop +=
        card.getBoundingClientRect().bottom -
        log.getBoundingClientRect().top +
        20;
    });
    await page.waitForTimeout(200);
    const line = page.getByText("Line 5 of what follows.");
    await expect(line).toBeInViewport();
    const before = (await line.boundingBox())!.y;
    await state(page, "running");
    await expect
      .poll(async () => (await frame.boundingBox())!.height)
      .toBeGreaterThan(100);
    await page.waitForTimeout(200);
    expect((await line.boundingBox())!.y).toBeCloseTo(before, -0.5);
  });

test("box files out on a phone wait for Start box and keep the open file after Stop", async ({
  page,
}) => {
  await open(page);
  await notes(page);
  await state(page, "stopped");
  await link(page).click();
  await expect(view(page)).toContainText("Box agent-working is stopped.");
  expect(await opens(page)).toEqual([]);
  const start = view(page).getByRole("button", {
    name: "Start box",
    exact: true,
  });
  await page.evaluate(() => window.__mockHub!.failNextBox("setup"));
  await start.click();
  await expect(view(page).getByRole("alert")).toHaveText(
    "Couldn't start. The hub's log says why.",
  );
  await expect(start).toBeEnabled();
  expect(await opens(page)).toEqual([]);
  await start.click();
  await expect(view(page).locator("#L2")).toContainText("second line");
  await expect(view(page).getByRole("alert")).toHaveCount(0);
  await expect(download(page)).toHaveAttribute("href", "/v1/file?t=notes");
  await state(page, "stopped");
  await expect(view(page)).toContainText(
    "Box agent-working is stopped. Start it to download this file.",
  );
  await expect(download(page)).not.toHaveAttribute("href");
  await expect(view(page).locator("#L2")).toContainText("second line");
  expect(await opens(page)).toEqual([{ m, path }]);
});

test("box files out keep a picture's frame while stopped and load after a start", async ({
  page,
}) => {
  await open(page);
  await state(page, "stopped");
  await picture(page, false);
  const frame = page.locator(".picture-frame");
  await expect(frame).toContainText("shot.png · Box agent-working is stopped");
  await expect(frame.getByRole("button")).toHaveCount(0);
  const height = (await frame.boundingBox())!.height;
  await state(page, "starting");
  await expect(frame).toContainText("isn't ready yet");
  expect(await opens(page)).toEqual([]);
  await state(page, "running");
  await expect(frame.locator("img")).toBeVisible();
  expect((await frame.boundingBox())!.height).toBe(height);
  expect(await opens(page)).toEqual([{ m, path: shot }]);
});

test("box files out explain an older program in the viewer, with no stop button", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(
    ({ shot, m }) =>
      window.__mockHub!.setFile(
        shot,
        { error: "box_old" },
        undefined,
        undefined,
        undefined,
        m,
      ),
    { shot, m },
  );
  await page.evaluate(
    ({ shot, m }) =>
      window.__mockHub!.appendEvents(m, "claude/a-scenario", [
        {
          id: "900:0",
          kind: "text",
          text: "![shot](shot.png)",
          boxLinks: [{ path: shot, target: "shot.png" }],
        },
      ]),
    { shot, m },
  );
  await page
    .locator(".picture-frame")
    .getByRole("button", { name: "shot.png" })
    .click();
  await expect(view(page)).toContainText(
    "Box agent-working was started before noclip could open its files. Stop it and start it again once its agents are done.",
  );
  await expect(
    view(page).getByRole("button", { name: /Start box|Stop|Retry|Try again/ }),
  ).toHaveCount(0);
});

test("box files out use the same file errors and offer another read", async ({
  page,
}) => {
  await open(page);
  await notes(page);
  for (const [error, words] of [
    [
      "timeout",
      "noclip can't read this file: the file could not be read in time",
    ],
    [
      "box_reply",
      "noclip can't read this file: Box agent-working gave no usable answer",
    ],
    ["box_offline", "Box agent-working isn't ready yet."],
    ["changed", "The file changed while it was being read."],
    ["special", "noclip can't read this file: not a regular file"],
  ] as const) {
    await page.evaluate(
      ({ m, path, error }) =>
        window.__mockHub!.setFile(
          path,
          { error },
          undefined,
          undefined,
          undefined,
          m,
        ),
      { m, path, error },
    );
    if (error === "timeout") await link(page).click();
    else await view(page).getByRole("button", { name: "Try again" }).click();
    await expect(view(page)).toContainText(words);
  }
});

test("box files out keep line and selection comments over reload and reopen from a message", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1150, height: 800 });
  await open(page);
  await notes(page);
  await link(page).click();
  const second = view(page).locator("#L2");
  const writing = view(page).getByRole("textbox", { name: /^Comment on/ });
  await second.locator(".file-line-number").click();
  await writing.fill("A line");
  await writing.press("Enter");
  const rect = await second.locator(".file-line-text").evaluate((el) => {
    const range = document.createRange();
    const first = document
      .createTreeWalker(el, NodeFilter.SHOW_TEXT)
      .nextNode()!;
    range.setStart(first, 0);
    range.setEnd(first, 6);
    const { left, right, top, height } = range.getBoundingClientRect();
    return { left, right, y: top + height / 2 };
  });
  await page.mouse.move(rect.left + 1, rect.y);
  await page.mouse.down();
  await page.mouse.move(rect.right, rect.y, { steps: 5 });
  await page.mouse.up();
  await view(page).locator(".select-comment").click();
  await writing.fill("A word");
  await writing.press("Enter");
  await state(page, "stopped");
  await expect(view(page).locator(".comment-added")).toHaveCount(2);
  await view(page).getByRole("button", { name: "Close file" }).click();
  const chip = page.getByTestId("comment-chip");
  await expect(chip).toContainText("Box agent-working");
  await page.reload();
  await expect(chip).toContainText("2 comments");
  await notes(page);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-scenario", { status: "idle" }),
  );
  await chip.click();
  const row = page.locator(".comment-row", { hasText: "A word" });
  await expect(row).toContainText("Box agent-working");
  await row.click();
  await expect(view(page)).toContainText("second line in box");
  await view(page).getByRole("button", { name: "Close file" }).click();
  await page.getByTestId("composer-send").click();
  const sent = page.locator("hub-event hub-sent-comments");
  await expect(sent).toContainText("A line");
  await expect(sent).toContainText("A word");
  await expect(sent).toContainText("Box agent-working");
  await sent.locator(".comment-row").first().click();
  await expect(view(page)).toContainText("second line in box");
  expect(await opens(page)).toEqual([
    { m, path },
    { m, path },
  ]);
});
