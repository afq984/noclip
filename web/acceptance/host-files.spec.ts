import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import { crc32, deflateSync } from "node:zlib";

// Files with a host agent's message: the three ways in, the chips and what stands under the
// field, and the message in the conversation. The mock hub takes the bytes (scripts/server.mjs).

/** A real picture of one colour. */
function png(width: number, height: number) {
  const chunk = (type: string, data: Buffer) => {
    const body = Buffer.concat([Buffer.from(type), data]);
    const sized = Buffer.alloc(data.length + 12);
    sized.writeUInt32BE(data.length, 0);
    body.copy(sized, 4);
    sized.writeUInt32BE(crc32(body), data.length + 8);
    return sized;
  };
  const head = Buffer.alloc(13);
  head.writeUInt32BE(width, 0);
  head.writeUInt32BE(height, 4);
  head.set([8, 2], 8);
  const row = Buffer.from([0, ...Array(width).fill([70, 110, 180]).flat()]);
  return Buffer.concat([
    Buffer.from("\x89PNG\r\n\x1a\n", "latin1"),
    chunk("IHDR", head),
    chunk("IDAT", deflateSync(Buffer.concat(Array(height).fill(row)))),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}
const picture = (name = "screen.png") => ({
  name,
  mimeType: "image/png",
  buffer: png(240, 160),
});
const notes = (name = "notes.md", text = "# Notes\n") => ({
  name,
  mimeType: "text/markdown",
  buffer: Buffer.from(text),
});

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const paperclip = (page: Page) => page.getByTestId("attach");
const input = (page: Page) =>
  page.locator('[data-testid="attach"] + input[type=file]');
const chips = (page: Page) => page.getByTestId("file-chip");
const line = (page: Page) => page.locator("#composer-hint");
const said = (page: Page) =>
  page.locator('[data-testid="transcript"] hub-event .msg-user');
const pending = (page: Page) => page.getByTestId("pending-message");

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
}
async function ready(page: Page, url = idle) {
  await open(page, url);
  await expect(paperclip(page)).toBeVisible();
}
const reconnect = (page: Page) =>
  page.evaluate(() => {
    window.__mockHub!.online(false);
    window.__mockHub!.online(true);
  });

type Given = { name: string; type: string; text?: string };
/** A paste into the field, or a drag and drop on what `on` finds, as the browser would send. */
function give(
  page: Page,
  how: "paste" | "drop" | "dragenter" | "dragover",
  on: string,
  files: Given[],
  text?: string,
) {
  return page.evaluate(
    ({ how, on, files, text }) => {
      const data = new DataTransfer();
      for (const f of files)
        data.items.add(new File([f.text ?? "x"], f.name, { type: f.type }));
      if (text !== undefined) data.setData("text/plain", text);
      const init = { bubbles: true, cancelable: true };
      const event =
        how === "paste"
          ? new ClipboardEvent("paste", { ...init, clipboardData: data })
          : new DragEvent(how, { ...init, dataTransfer: data });
      document.querySelector(on)!.dispatchEvent(event);
      return event.defaultPrevented;
    },
    { how, on, files, text },
  );
}
const composer = "[data-testid=composer-input]";
const conversation = "[data-testid=conversation]";

for (const size of [
  { name: "phone", width: 390, height: 844 },
  { name: "desktop", width: 1440, height: 900 },
])
  test.describe(size.name, () => {
    test.use({ viewport: { width: size.width, height: size.height } });

    test("a picture pasted into a box can go on its own", async ({ page }) => {
      await ready(
        page,
        "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-models",
      );
      const data = png(240, 160).toString("base64");
      await field(page).evaluate((field, base64) => {
        const transfer = new DataTransfer();
        transfer.items.add(
          new File(
            [Uint8Array.from(atob(base64), (c) => c.charCodeAt(0))],
            "image.png",
            { type: "image/png" },
          ),
        );
        field.dispatchEvent(
          new ClipboardEvent("paste", {
            clipboardData: transfer,
            bubbles: true,
            cancelable: true,
          }),
        );
      }, data);
      await expect(chips(page)).toContainText("B");
      await send(page).click();
      await expect(said(page).last().locator("img")).toHaveJSProperty(
        "naturalWidth",
        240,
      );
    });

    test("picked files go with the message and are there after a reload", async ({
      page,
    }) => {
      await ready(page);
      await expect(paperclip(page)).toHaveAccessibleName(
        "Attach photos or files",
      );
      await expect(input(page)).not.toHaveAttribute("accept");
      await input(page).setInputFiles([notes(), picture()]);
      await expect(chips(page)).toHaveCount(2);
      await expect(chips(page).first()).toContainText("notes.md8 B");
      await field(page).fill("Look at these.");
      await expect(send(page)).toBeEnabled();
      await send(page).click();
      await expect(chips(page)).toHaveCount(0);
      await expect(field(page)).toHaveValue("");
      for (const reloaded of [false, true]) {
        if (reloaded) await page.reload();
        const bubble = said(page).last();
        await expect(bubble.locator(".message-text")).toHaveText(
          "Look at these.",
        );
        // The picture first, then the file.
        await expect(bubble.locator("hub-sent-files > *")).toHaveCount(2);
        await expect(
          bubble.locator("hub-sent-files > :first-child img"),
        ).toHaveJSProperty("naturalWidth", 240);
        await expect(bubble.locator("hub-sent-files > a.file")).toContainText(
          "notes.md8 B · text",
        );
        await expect(bubble).not.toContainText("Image ·");
      }
      await said(page)
        .last()
        .getByRole("button", { name: "Open image: screen.png" })
        .click();
      await expect(page.getByTestId("viewer")).toContainText(
        /screen\.png.*B · from\s+you · \d\d:\d\d/s,
      );
      await page.keyboard.press("Escape");
      const download = page.waitForEvent("download");
      await said(page).last().locator("a.file").click();
      expect((await download).suggestedFilename()).toBe("notes.md");
    });
  });

test("a message can be only a file", async ({ page }) => {
  await ready(page);
  await expect(send(page)).toBeDisabled();
  await input(page).setInputFiles(picture());
  await expect(chips(page)).toContainText("B");
  await send(page).click();
  await expect(said(page).last().locator("img")).toBeVisible();
  await expect(pending(page)).toHaveCount(0);
});

test("a pasted picture is named for the minute, and copied cells paste as text", async ({
  page,
}) => {
  await page.clock.setFixedTime(new Date("2026-12-25T14:03:05"));
  await ready(page);
  const image = { name: "image.png", type: "image/png" };
  expect(await give(page, "paste", composer, [image])).toBe(true);
  expect(await give(page, "paste", composer, [image])).toBe(true);
  await expect(chips(page)).toHaveCount(2);
  await expect(chips(page).first()).toContainText("Pasted image 14:03.png");
  await expect(chips(page).last()).toContainText("Pasted image 14:03 (2).png");
  // Cells of a spreadsheet come with a picture of them: the text is what was meant.
  expect(await give(page, "paste", composer, [image], "a\tb\n1\t2")).toBe(
    false,
  );
  await expect(chips(page)).toHaveCount(2);
  // A copied file keeps its name, and its path isn't pasted.
  const copied = { name: "run log.txt", type: "text/plain" };
  expect(
    await give(
      page,
      "paste",
      composer,
      [copied],
      "file:///home/u/run%20log.txt",
    ),
  ).toBe(true);
  await expect(chips(page).last()).toContainText("run log.txt");
});

test("a drop on the conversation attaches, and one beside it does nothing", async ({
  page,
}) => {
  await ready(page);
  const file = { name: "a.txt", type: "text/plain" };
  await give(page, "dragenter", conversation, [file]);
  await expect(page.locator(".drop-box")).toHaveText(
    /Drop to attach\s*Images up to 10 MB, text files up to 1 MB/,
  );
  await give(page, "drop", conversation, [file]);
  await expect(page.locator(".drop-box")).toHaveCount(0);
  await expect(chips(page)).toContainText("a.txt");
  // The browser would open a file let go anywhere else.
  expect(await give(page, "dragover", "hub-app header", [file])).toBe(true);
  expect(await give(page, "drop", "body", [file])).toBe(true);
  await expect(chips(page)).toHaveCount(1);
});

test("a harness without files and hubs without attach have no paperclip", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  await page.evaluate(() =>
    window.__mockHub!.offerHarnesses([
      {
        kind: "claude",
        name: "Example",
        agents: true,
        places: ["box"],
        files: false,
      },
    ]),
  );
  await expect(paperclip(page)).toHaveCount(0);
  const file = { name: "a.txt", type: "text/plain" };
  await give(page, "dragenter", conversation, [file]);
  await expect(page.locator(".drop-box")).toHaveText(
    /Can't send files\s*Example can't take files here\./,
  );
  await give(page, "drop", conversation, [file]);
  await expect(chips(page)).toHaveCount(0);
  await expect(page.getByText("Example can't take files here.")).toBeVisible();

  await ready(page);
  await page.evaluate(() => window.__mockHub!.offerAttach(false));
  await reconnect(page);
  await expect(paperclip(page)).toHaveCount(0);
  expect(await give(page, "paste", composer, [file])).toBe(false);
  await give(page, "dragenter", conversation, [file]);
  await expect(page.locator(".drop-box")).toContainText(
    "This hub doesn't take files",
  );
  await give(page, "drop", conversation, [file]);
  await expect(chips(page)).toHaveCount(0);
});

test("a file pasted in a box gets an answer even while Stop is showing", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  );
  const file = { name: "notes.txt", type: "text/plain" };
  await field(page).fill("Keep this draft");
  expect(await give(page, "paste", composer, [file], "a\tb")).toBe(false);
  await page.evaluate(() =>
    window.__mockHub!.patchBox("b-scenario", { filesIn: false, label: "work" }),
  );
  const notice = page.getByText(
    "Box work was started before it could take files. Restart this box once, after its agents are done.",
  );
  await paperclip(page).click();
  await expect(notice).toBeVisible();
  expect(await give(page, "paste", composer, [file], "file:///notes.txt")).toBe(
    true,
  );
  await expect(notice).toBeVisible();
  await expect(field(page)).toHaveValue("Keep this draft");
  await expect(chips(page)).toHaveCount(0);
});

test("a file that can't be sent says why and holds Send", async ({ page }) => {
  await ready(page);
  await field(page).fill("See this.");
  const cases = [
    [
      { name: "a.zip", mimeType: "application/zip", buffer: Buffer.alloc(4) },
      "Can't send .zip files",
    ],
    [
      { name: "blob", mimeType: "", buffer: Buffer.alloc(4) },
      "Can't send this kind of file",
    ],
    [notes("big.md", "x".repeat((1 << 20) + 1)), "Too large · max 1 MB"],
  ] as const;
  for (const [file, why] of cases) {
    await input(page).setInputFiles(file);
    await expect(chips(page)).toContainText(why);
    await expect(line(page)).toHaveText("Remove the file that can't be sent");
    await expect(send(page)).toBeDisabled();
    // The two lines lie inside the chip, clear of its edges.
    const [chip, name, meta] = await Promise.all(
      [chips(page), chips(page).locator("b"), chips(page).locator("small")].map(
        async (one) => (await one.boundingBox())!,
      ),
    );
    expect(name!.y - chip!.y).toBeGreaterThanOrEqual(2);
    expect(
      chip!.y + chip!.height - meta!.y - meta!.height,
    ).toBeGreaterThanOrEqual(2);
    // The reason is said whole.
    expect(
      await chips(page)
        .locator("small")
        .evaluate((e) => e.scrollWidth <= e.clientWidth),
    ).toBe(true);
    await page.getByRole("button", { name: `Remove ${file.name}` }).click();
    await expect(chips(page)).toHaveCount(0);
    await expect(send(page)).toBeEnabled();
  }
});

test("the files stand in the message field, and a refused one comes into view", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await ready(page);
  await field(page).fill("Look at these.");
  await input(page).setInputFiles([
    notes("the first long name of notes.md"),
    notes("the second long name of notes.md"),
    { name: "a.zip", mimeType: "application/zip", buffer: Buffer.alloc(4) },
  ]);
  const form = page.locator("form.composer");
  await expect(form.getByTestId("file-chip")).toHaveCount(3);
  // Above the words, and clear of the field's edges.
  const [whole, first, words] = await Promise.all(
    [form, chips(page).first(), field(page)].map(
      async (one) => (await one.boundingBox())!,
    ),
  );
  expect(first!.y).toBeGreaterThan(whole!.y);
  expect(first!.y + first!.height).toBeLessThanOrEqual(words!.y);
  await expect(chips(page).last()).toContainText("Can't send .zip files");
  await expect(chips(page).last()).toBeInViewport({ ratio: 1 });
  // A tap on a chip isn't one on the field.
  await field(page).blur();
  await chips(page).last().locator("small").click();
  await expect(field(page)).not.toBeFocused();
  // Scrolled away from, it isn't brought back by what's typed.
  const row = page.getByTestId("file-tray");
  await row.evaluate((row) => (row.scrollLeft = 0));
  await field(page).fill("Look at these two.");
  await expect(chips(page).last()).not.toBeInViewport({ ratio: 1 });
});

test("a refused file with a long name keeps its reason and Remove on a narrow phone", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await ready(page);
  await input(page).setInputFiles([
    notes(),
    notes("two.md"),
    {
      name: "Review notes 2026-12-28 signed copy of the whole thing.zip",
      mimeType: "application/zip",
      buffer: Buffer.alloc(4),
    },
  ]);
  const chip = chips(page).last();
  const remove = chip.getByRole("button", { name: /^Remove / });
  const seen = async () => {
    await expect(remove).toBeInViewport();
    // Within its row from side to side.
    const row = (await page.getByTestId("file-tray").boundingBox())!;
    const button = (await remove.boundingBox())!;
    expect(button.x).toBeGreaterThanOrEqual(row.x);
    expect(button.x + button.width).toBeLessThanOrEqual(row.x + row.width);
    await expect(chip.locator("small")).toBeInViewport({ ratio: 1 });
    expect(
      await chip
        .locator("small")
        .evaluate((e) => e.scrollWidth <= e.clientWidth),
    ).toBe(true);
  };
  await seen();
  // With the keyboard up.
  await field(page).focus();
  await page.setViewportSize({ width: 320, height: 305 });
  await seen();
});

test("too much for one message, and too many files", async ({ page }) => {
  await ready(page);
  await page.evaluate(() =>
    window.__mockHub!.offerAttach({ messageBytes: 2 << 20 }),
  );
  await reconnect(page);
  const big = (name: string) => ({
    name,
    mimeType: "image/png",
    buffer: Buffer.concat([png(2, 2), Buffer.alloc(1.5 * (1 << 20))]),
  });
  await input(page).setInputFiles([big("one.png"), big("two.png")]);
  await expect(chips(page).last()).toContainText(
    "Too much for one message · max 2 MB",
  );
  await expect(line(page)).toHaveText("Too much for one message · max 2 MB");
  await expect(send(page)).toBeDisabled();
  // Without the first, the second fits and goes.
  await page.getByRole("button", { name: "Remove one.png" }).click();
  await expect(chips(page)).toContainText("1.6 MB");
  await expect(send(page)).toBeEnabled();
  await page.getByRole("button", { name: "Remove two.png" }).click();

  await input(page).setInputFiles(
    Array.from({ length: 13 }, (_, i) => notes(`${i}.md`)),
  );
  await expect(chips(page)).toHaveCount(10);
  await expect(line(page)).toHaveText(
    "Only 10 files per message. 3 weren't added.",
  );
});

test("a failed upload is retried by hand, a broken connection by itself", async ({
  page,
}) => {
  await ready(page);
  let fail: "refuse" | "break" | "full" | undefined = "refuse";
  await page.route("**/v1/blob/**", async (route) => {
    if (route.request().method() !== "PUT" || !fail) return route.fallback();
    if (fail === "break") {
      fail = undefined;
      return route.abort();
    }
    await route.fulfill(
      fail === "full"
        ? { status: 507, json: { code: "storage_full" } }
        : { status: 500, body: "" },
    );
  });
  await input(page).setInputFiles(notes());
  await expect(chips(page)).toContainText("Upload failed · Retry");
  await expect(line(page)).toHaveText(
    "Retry or remove the file that wasn't uploaded",
  );
  await expect(send(page)).toBeDisabled();
  fail = undefined;
  await chips(page).locator("button.att-text").click();
  await expect(chips(page)).toContainText("8 B");
  await expect(send(page)).toBeEnabled();

  fail = "break";
  await input(page).setInputFiles(notes("two.md"));
  await expect(chips(page).last()).toContainText("Uploading");
  await expect(line(page)).toHaveText("Waiting for 1 upload");
  await expect(chips(page).last()).toContainText("8 B", { timeout: 10_000 });

  fail = "full";
  await input(page).setInputFiles(notes("three.md"));
  await expect(chips(page).last()).toContainText("No room left on the hub");
  await expect(line(page)).toHaveText("No room left on the hub");
});

test("files added offline upload on reconnecting", async ({ page }) => {
  await ready(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await input(page).setInputFiles(notes());
  await expect(chips(page)).toContainText("Uploads when you reconnect");
  await expect(line(page)).toHaveText(
    "Offline. You can send files when you reconnect.",
  );
  await expect(send(page)).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(chips(page)).toContainText("8 B");
  await expect(send(page)).toBeEnabled();
});

test("chips are part of the draft, through another page and a reload", async ({
  page,
}) => {
  await ready(page);
  // One that never finishes.
  await page.route("**/v1/blob/**", (route) =>
    route.request().method() === "PUT" &&
    route.request().postData()?.startsWith("slow")
      ? undefined
      : route.fallback(),
  );
  await input(page).setInputFiles([picture(), notes("slow.md", "slow")]);
  await expect(chips(page).first()).toContainText("B");
  await expect(chips(page).last()).toContainText("Uploading");
  await page.goto("/?mock=1&scenario=box-host-mixed");
  const row = page.locator('[data-agent="box:host/a-2-idle"]');
  await expect(row.getByLabel("Draft saved")).toHaveCount(1);
  await ready(page);
  await expect(chips(page)).toHaveCount(2);
  await expect(chips(page).first().locator("img.chip-thumb")).toHaveJSProperty(
    "naturalWidth",
    240,
  );
  // The one that wasn't uploaded was kept, and its upload begins again.
  await expect(chips(page).last()).toContainText("Uploading");
  await expect(send(page)).toBeDisabled();
  await page.getByRole("button", { name: "Cancel upload of slow.md" }).click();
  await expect(send(page)).toBeEnabled();

  // The hub no longer has the other.
  await page.evaluate(() => window.__mockHub!.loseBlobs());
  await reconnect(page);
  await expect(chips(page)).toContainText("Not uploaded · attach it again");
  await expect(send(page)).toBeDisabled();
});

test("a message the hub refuses for its files can be taken back", async ({
  page,
}) => {
  await ready(page);
  await input(page).setInputFiles(notes());
  await expect(chips(page)).toContainText("8 B");
  await page.evaluate(() => window.__mockHub!.loseBlobs());
  await field(page).fill("Read it.");
  await send(page).click();
  await expect(pending(page)).toContainText(
    "a file is no longer on the hub. Attach it again.",
  );
  await expect(pending(page)).toContainText("notes.md");
  await pending(page).getByRole("button", { name: "Edit" }).click();
  await expect(field(page)).toHaveValue("Read it.");
  await expect(chips(page)).toContainText("Not uploaded · attach it again");
});

test("a waiting message shows its files", async ({ page }) => {
  await ready(page, "/a/box:host/a-6-working?mock=1&scenario=box-host-mixed");
  const wide = { ...picture(), buffer: png(900, 560) };
  await input(page).setInputFiles([wide, notes()]);
  await expect(chips(page).first()).toContainText("B");
  await expect(chips(page).last()).toContainText("B");
  await field(page).fill("After this.");
  await send(page).click();
  await expect(pending(page).locator(".msg-user.pending img")).toBeVisible();
  await expect(pending(page).locator(".msg-user.pending")).toContainText(
    "notes.md",
  );
  // However wide the picture, the message stays on the screen.
  const box = await pending(page).locator(".msg-user").boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(390);
  await page.evaluate(() =>
    window.__mockHub!.setStatus("box:host", "a-6-working", "idle"),
  );
  await expect(pending(page)).toHaveCount(0);
  await expect(said(page).last().locator("img")).toBeVisible();
});

test("with a question open, a file waits behind it", async ({ page }) => {
  await ready(page);
  await input(page).setInputFiles(notes());
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", {
      status: "blocked",
      turn: "t1",
      questions: [
        {
          id: "q1",
          kind: "ask",
          since: 0,
          parts: [{ question: "Which?", options: [{ label: "One" }] }],
        },
      ],
    }),
  );
  await expect(line(page)).toHaveText(
    "With a file, it goes in once the question is answered",
  );
  // Said whole, on a narrow screen too.
  expect(await line(page).evaluate((e) => e.scrollWidth <= e.clientWidth)).toBe(
    true,
  );
  await field(page).fill("Also this.");
  await send(page).click();
  await expect(pending(page)).toContainText("notes.md");
});

test("an address that has ended is renewed once, then said", async ({
  page,
}) => {
  await ready(page);
  await input(page).setInputFiles(picture());
  await send(page).click();
  await expect(said(page).last().locator("img")).toBeVisible();
  // The first address it has after the reload has ended.
  let first: string | undefined;
  let all = false;
  await page.route("**/v1/blob/**?t=*", (route) => {
    const url = route.request().url();
    first ??= url;
    return all || url === first
      ? route.fulfill({ status: 403, body: "" })
      : route.fallback();
  });
  await page.reload();
  const image = said(page).last().locator("img");
  await expect(image).toHaveJSProperty("naturalWidth", 240);
  expect(await image.getAttribute("src")).not.toBe(
    new URL(first!).pathname + new URL(first!).search,
  );

  all = true;
  await page.reload();
  await expect(said(page).last()).toContainText(
    /Picture · \d+ B · not available/,
  );
  await expect(said(page).last().locator("img")).toHaveCount(0);
});

/** A message with files that is still on its way when the start fails, and "Start again…". */
async function startAgainWith(
  page: Page,
  words: string,
  files: readonly string[],
  before?: () => Promise<void>,
) {
  await ready(page);
  await page.evaluate(() => {
    window.__mockHub!.boxScene("a-2-idle", {
      driver: { state: "starting", run: "j-scenario" },
    });
    window.__mockHub!.holdSendRequests(true);
  });
  await input(page).setInputFiles(files.map((name) => notes(name)));
  await expect(chips(page).last()).toContainText("8 B");
  await field(page).fill(words);
  await send(page).click();
  await expect(pending(page)).toContainText(files[0]!);
  await page.evaluate(() =>
    window.__mockHub!.boxScene("a-2-idle", {
      driver: { state: "failed", run: "j-scenario", reason: "init_failed" },
    }),
  );
  await before?.();
  await page.getByRole("button", { name: "Start again…" }).click();
  const form = page.getByTestId("new-agent");
  await expect(form.locator("textarea")).toHaveValue(words);
  return form;
}

for (const [words, files] of [
  ["Read these.", ["a.md"]],
  ["", ["a.md", "b.md"]],
] as const)
  test(`Start again brings the ${files.length} of a message that didn't arrive`, async ({
    page,
  }) => {
    const form = await startAgainWith(page, words, files);
    await expect(form.getByTestId("file-chip")).toHaveText(
      files.map((name) => new RegExp(name)),
    );
    await expect(form).not.toContainText("taken along");
  });

for (const [files, said_] of [
  [
    ["a.md"],
    "1 file wasn't taken along. Attach it again once the agent has started.",
  ],
  [
    ["a.md", "b.md"],
    "2 files weren't taken along. Attach them again once the agent has started.",
  ],
] as const)
  test(`where a start takes none, Start again says that ${files.length} stayed`, async ({
    page,
  }) => {
    const form = await startAgainWith(page, "Read these.", files, () =>
      page.evaluate(() => {
        window.__mockHub!.offerAttach(false);
        window.__mockHub!.online(false);
        window.__mockHub!.online(true);
      }),
    );
    await expect(form.getByRole("status")).toHaveText(said_);
    await expect(form.getByTestId("file-chip")).toHaveCount(0);
    // Said of this visit only.
    await form.getByRole("button", { name: "Back to Agents" }).click();
    await page.getByRole("button", { name: "New agent" }).click();
    await expect(form).toBeVisible();
    await expect(form).not.toContainText("taken along");
  });

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("picked files go to the agent the picker was opened on", async ({
    page,
  }) => {
    await ready(page);
    const chooser = page.waitForEvent("filechooser");
    await paperclip(page).click();
    const picker = await chooser;
    // The screen becomes another agent's while the picker is open.
    const row = (agent: string) =>
      page.locator(`[data-agent="box:host/${agent}"]`).first();
    await row("a-6-working").click();
    await expect(page.locator(".conv-header .name")).toHaveText("a-6-working");
    await picker.setFiles(notes());
    await expect(row("a-2-idle").getByLabel("Draft saved")).toHaveCount(1);
    await expect(chips(page)).toHaveCount(0);
    await row("a-2-idle").click();
    await expect(chips(page)).toContainText("8 B");
  });

  test("the cursor goes back to the field after the picker", async ({
    page,
  }) => {
    await ready(page);
    await field(page).click();
    const chooser = page.waitForEvent("filechooser");
    await paperclip(page).click();
    await (await chooser).setFiles(notes());
    await expect(field(page)).toBeFocused();
    // Also when the picker is closed with nothing picked.
    const again = page.waitForEvent("filechooser");
    await paperclip(page).click();
    await again;
    await input(page).dispatchEvent("cancel");
    await expect(field(page)).toBeFocused();
  });

  for (const [kind, url, attach, chip] of [
    ["a host agent's", idle, '[data-testid="attach"] + input', "file-chip"],
    [
      "chat's",
      "/a/local/builder?mock=1&scenario=chat",
      '[data-testid="chat-attach"] + input',
      "chat-chip",
    ],
  ] as const)
    test(`removing one of ${kind} chips by key leaves the next alone`, async ({
      page,
    }) => {
      await page.route("**/v1/blob/**", (route) =>
        kind === "chat's" && route.request().method() === "PUT"
          ? route.fulfill({ status: 201, json: {} })
          : route.fallback(),
      );
      await open(page, url);
      await page.locator(attach).setInputFiles([notes(), notes("two.md")]);
      const left = page.getByTestId(chip);
      await expect(left).toHaveCount(2);
      await expect(left.last()).toContainText("8 B");
      await field(page).fill("Not yet.");
      await page.getByRole("button", { name: "Remove notes.md" }).focus();
      await page.keyboard.press("Enter");
      await expect(left).toHaveCount(1);
      await expect(field(page)).toBeFocused();
      // Pressed again by habit: it neither removes the next nor sends the message.
      await page.keyboard.press("Enter");
      await expect(left).toHaveCount(1);
      await expect(field(page)).toHaveValue("Not yet.");
    });
});

test("a file that another's fitting lets back in is uploaded", async ({
  page,
}) => {
  await ready(page);
  await page.evaluate(() =>
    window.__mockHub!.offerAttach({ messageBytes: 2 << 20 }),
  );
  await reconnect(page);
  // The hub keeps less of the first than was sent, as of a picture it strips.
  await page.route("**/v1/blob/**", async (route) => {
    if (route.request().method() !== "PUT") return route.fallback();
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), bytes: 100 },
    });
  });
  const big = (name: string) => ({
    name,
    mimeType: "image/png",
    buffer: Buffer.concat([png(2, 2), Buffer.alloc(1.5 * (1 << 20))]),
  });
  await input(page).setInputFiles([big("one.png"), big("two.png")]);
  await expect(chips(page).first()).toContainText("100 B");
  await expect(chips(page).last()).toContainText("100 B");
  await expect(send(page)).toBeEnabled();
});

test("a stopped box keeps a file in the draft across a reload", async ({
  page,
}) => {
  await ready(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-ended-stopped-box",
  );
  await input(page).setInputFiles(notes());
  await expect(chips(page)).toContainText("notes.md8 B");
  await expect(line(page)).toContainText(
    "Can't send yet: box agent-ended-stopped-box · Stopped",
  );
  await page.reload();
  await expect(chips(page)).toContainText("notes.md8 B");
  await expect(send(page)).toBeDisabled();
});
