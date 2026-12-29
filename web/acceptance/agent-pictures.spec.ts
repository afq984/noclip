import { crc32, deflateSync } from "node:zlib";
import type { Page, Route } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";
import type { TextLink, TranscriptEvent } from "../shared/protocol.ts";

// A host agent's pictures in its conversation (api.md §2.9): in an answer, and in a step.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const root = "/home/jo/website";
const at = 1794016800000;

/** A real picture of one colour. */
function png(width: number, height: number, colour = [70, 110, 180]) {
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
  const row = Buffer.from([0, ...Array(width).fill(colour).flat()]);
  return Buffer.concat([
    Buffer.from("\x89PNG\r\n\x1a\n", "latin1"),
    chunk("IHDR", head),
    chunk("IDAT", deflateSync(Buffer.concat(Array(height).fill(row)))),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

const transcript = (page: Page) => page.getByTestId("transcript");
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const viewer = (page: Page) =>
  page.getByRole("dialog", { name: "Image viewer" });
const frames = (page: Page) => transcript(page).locator(".picture-frame");
const shown = (page: Page) => transcript(page).locator(".picture-frame img");
const box = (page: Page, nth = 0) =>
  frames(page)
    .nth(nth)
    .evaluate((e) => {
      const { width, height } = e.getBoundingClientRect();
      return { width, height };
    });
const opens = (page: Page) =>
  page.evaluate(
    () =>
      (window.__mockHub!.inspect() as { fileOpens: { path: string }[] })
        .fileOpens.length,
  );

type Served = { asked: string[]; hold?: Promise<void> | undefined };
/** The bytes behind the addresses: `/v1/file` and `/v1/picture`, by their `t`. */
async function serve(
  page: Page,
  pictures: Record<string, Buffer | number>,
): Promise<Served> {
  const served: Served = { asked: [] };
  await page.route(/\/v1\/(file|picture)\?/, async (route: Route) => {
    const t = new URL(route.request().url()).searchParams.get("t")!;
    served.asked.push(t);
    await served.hold;
    const found = pictures[t] ?? 404;
    await route.fulfill(
      typeof found === "number"
        ? { status: found, body: "" }
        : { status: 200, contentType: "image/png", body: found },
    );
  });
  return served;
}

/** A picture's file as the mock hub has it. */
const give = (page: Page, path: string, t: string, modified = at - 1000) =>
  page.evaluate(
    ({ path, t, modified }) =>
      window.__mockHub!.setFile(
        path,
        { kind: "image", size: 40_000, modified },
        `/v1/file?t=${t}`,
      ),
    { path, t, modified },
  );

const append = (page: Page, events: TranscriptEvent[]) =>
  page.evaluate(
    (events) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events),
    events,
  );
const say = (
  page: Page,
  text: string,
  links: TextLink[] = [],
  id: `${number}:${number}` = "900:0",
) =>
  append(page, [
    { id, kind: "text", text, links, ts: new Date(at).toISOString() },
  ]);
const link = (name: string, more: Partial<TextLink> = {}): TextLink => ({
  target: name,
  path: `${root}/${name}`,
  ...more,
});
const seen = (t: string, width = 400, height = 200) => ({
  media: "image/png",
  bytes: 12_000,
  width,
  height,
  url: `/v1/picture?t=${t}`,
});

async function open(page: Page) {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(transcript(page)).toBeVisible();
}

/** A picture with much text after it, all at once: the reader, at the end, isn't near it. */
const farAbove = (page: Page) =>
  append(page, [
    {
      id: "800:0",
      kind: "text",
      text: "![The header](shot.png)",
      links: [link("shot.png", { width: 800, height: 400 })],
      ts: new Date(at).toISOString(),
    },
    {
      id: "901:0",
      kind: "text",
      text: "Later.\n\n".repeat(200),
      ts: new Date(at).toISOString(),
    },
  ]);

test("a picture alone in its paragraph shows in place, one in a sentence is a link", async ({
  page,
}) => {
  const web: string[] = [];
  await page.route("https://example.com/**", (route) => {
    web.push(route.request().url());
    return route.abort();
  });
  await serve(page, { shot: png(800, 400) });
  await open(page);
  await give(page, `${root}/shot.png`, "shot");
  await say(
    page,
    [
      "Here it is:",
      "![The header](shot.png)",
      "Or see ![it](other.png) in a sentence.",
      "![From the web](https://example.com/x.png)",
      "[By name](shot.png)",
    ].join("\n\n"),
    [
      link("shot.png", { width: 800, height: 400 }),
      link("other.png", { width: 10, height: 10 }),
    ],
  );
  await expect(shown(page)).toHaveCount(1);
  await expect(shown(page)).toHaveAttribute("src", "/v1/file?t=shot");
  await expect(shown(page)).toHaveAttribute("alt", "The header");
  await expect(transcript(page).locator("a.file-link")).toHaveText([
    "it",
    "By name",
  ]);
  await expect(
    transcript(page).getByRole("link", { name: "From the web" }),
  ).toHaveAttribute("href", "https://example.com/x.png");
  const { width, height } = await box(page);
  expect(width / height).toBeCloseTo(2, 1);
  expect(height).toBeLessThanOrEqual(240);
  expect(web).toEqual([]);

  await page.getByRole("button", { name: "Open image: The header" }).click();
  await expect(view(page).locator("img")).toHaveAttribute(
    "src",
    "/v1/file?t=shot",
  );
});

test("pictures one after another stand in two columns", async ({ page }) => {
  await serve(page, { a: png(400, 300), b: png(400, 300) });
  await open(page);
  await give(page, `${root}/a.png`, "a");
  await give(page, `${root}/b.png`, "b");
  await say(page, "![A](a.png)\n![B](b.png)", [
    link("a.png", { width: 400, height: 300 }),
    link("b.png", { width: 400, height: 300 }),
  ]);
  await expect(shown(page)).toHaveCount(2);
  const first = (await frames(page).nth(0).boundingBox())!;
  const second = (await frames(page).nth(1).boundingBox())!;
  expect(second.y).toBeCloseTo(first.y, 0);
  expect(second.x).toBeGreaterThan(first.x + first.width);
});

for (const [shape, width, height] of [
  ["wide", 1600, 200],
  ["tall", 500, 1600],
  ["tiny", 16, 16],
] as const)
  test(`nothing moves when a ${shape} picture comes`, async ({ page }) => {
    const served = await serve(page, { shot: png(width, height) });
    let come = () => {};
    served.hold = new Promise((resolve) => (come = resolve));
    await open(page);
    await give(page, `${root}/shot.png`, "shot");
    await say(page, "Earlier.\n\n".repeat(30), [], "800:0");
    await say(page, "![The header](shot.png)", [
      link("shot.png", { width, height }),
    ]);
    await say(page, "After it.\n\n".repeat(30), [], "901:0");
    // The reader is above the end, with the picture and what follows it on screen.
    await frames(page).first().scrollIntoViewIfNeeded();
    const after = transcript(page).getByText("After it.").first();
    const place = () => after.evaluate((e) => e.getBoundingClientRect().top);
    await expect.poll(() => served.asked).toContain("shot");
    const before = [await box(page), await place()];
    come();
    await expect
      .poll(() => shown(page).evaluate((e: HTMLImageElement) => e.naturalWidth))
      .toBe(width);
    expect([await box(page), await place()]).toEqual(before);
  });

test("two narrow pictures stand side by side, with nothing between them", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await serve(page, { a: png(390, 844), b: png(390, 844) });
  await open(page);
  await give(page, `${root}/a.png`, "a");
  await give(page, `${root}/b.png`, "b");
  await say(page, "![A](a.png)\n![B](b.png)", [
    link("a.png", { width: 390, height: 844 }),
    link("b.png", { width: 390, height: 844 }),
  ]);
  await expect(shown(page)).toHaveCount(2);
  const first = (await frames(page).nth(0).boundingBox())!;
  const second = (await frames(page).nth(1).boundingBox())!;
  expect(second.y).toBeCloseTo(first.y, 0);
  expect(second.x - first.x - first.width).toBeCloseTo(8, 0);
  expect(first.width / first.height).toBeCloseTo(390 / 844, 1);
});

test("a whole page shows its top, wide enough to see, and a phone's screen all of it", async ({
  page,
}) => {
  await serve(page, { page: png(800, 4000), phone: png(390, 844) });
  await open(page);
  await give(page, `${root}/page.png`, "page");
  await give(page, `${root}/phone.png`, "phone");
  await say(page, "![Page](page.png)\n\n![Phone](phone.png)", [
    link("page.png", { width: 800, height: 4000 }),
    link("phone.png", { width: 390, height: 844 }),
  ]);
  await expect(shown(page)).toHaveCount(2);
  const fit = (nth: number) =>
    shown(page)
      .nth(nth)
      .evaluate((e) => {
        const { objectFit, objectPosition } = getComputedStyle(e);
        return `${objectFit} ${objectPosition}`;
      });
  expect((await box(page)).width).toBeGreaterThanOrEqual(96);
  expect(await fit(0)).toBe("cover 50% 0%");
  expect(await fit(1)).toMatch(/^scale-down/);
});

test("a wide picture the agent saw shows whole, though the file is a tall one now", async ({
  page,
}) => {
  await serve(page, { now: png(800, 4000), then: png(400, 200) });
  await open(page);
  await give(page, `${root}/shot.png`, "now", at + 60_000);
  await say(page, "![The header](shot.png)", [
    link("shot.png", { width: 800, height: 4000, seen: seen("then") }),
  ]);
  await expect(shown(page)).toHaveAttribute("src", "/v1/picture?t=then");
  await expect(shown(page)).toHaveCSS("object-fit", "scale-down");
});

test("a picture is fetched once the reader comes near it", async ({ page }) => {
  await serve(page, { shot: png(800, 400) });
  await open(page);
  await give(page, `${root}/shot.png`, "shot");
  await farAbove(page);
  await expect(transcript(page).getByText("Later.").last()).toBeInViewport();
  expect(await opens(page)).toBe(0);
  await transcript(page).evaluate((e) => (e.scrollTop = 0));
  await expect(shown(page)).toBeVisible();
  expect(await opens(page)).toBe(1);
});

test("a picture changed since the message shows as the agent saw it", async ({
  page,
}) => {
  await serve(page, { now: png(400, 200), then: png(400, 200, [200, 80, 80]) });
  await open(page);
  await give(page, `${root}/shot.png`, "now", at + 60_000);
  await say(page, "![The header](shot.png)", [
    link("shot.png", { width: 400, height: 200, seen: seen("then") }),
  ]);
  await expect(shown(page)).toHaveAttribute("src", "/v1/picture?t=then");
  await expect(frames(page)).not.toContainText("Changed");
  await page.getByRole("button", { name: "Open image: The header" }).click();
  await expect(view(page).locator("img")).toHaveAttribute(
    "src",
    "/v1/picture?t=then",
  );
  await expect(view(page)).toContainText("12 KB · as the agent saw it");
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", "/v1/picture?t=then");
  // What the agent saw never changes: there's nothing to read again.
  await expect(
    view(page).getByRole("button", { name: "Reload file" }),
  ).toHaveCount(0);
});

test("a picture that's gone shows as the agent saw it, or says it's gone", async ({
  page,
}) => {
  await serve(page, { then: png(400, 200) });
  await open(page);
  await say(page, "![One](one.png)\n\n![Two](two.png)", [
    link("one.png", { seen: seen("then") }),
    link("two.png"),
  ]);
  await expect(shown(page)).toHaveCount(1);
  await expect(shown(page)).toHaveAttribute("src", "/v1/picture?t=then");
  await expect(frames(page).nth(1)).toHaveText("two.png · not there anymore");
});

test("a changed picture the agent never saw says so, in place and opened", async ({
  page,
}) => {
  await serve(page, { now: png(400, 200) });
  await open(page);
  await give(page, `${root}/shot.png`, "now", at + 60_000);
  await say(page, "![The header](shot.png)", [
    link("shot.png", { width: 400, height: 200 }),
  ]);
  await expect(shown(page)).toHaveAttribute("src", "/v1/file?t=now");
  await expect(frames(page)).toContainText("Changed since this message");
  const { width, height } = await box(page);
  expect(width / height).toBeCloseTo(2, 1);
  await page.getByRole("button", { name: "Open image: The header" }).click();
  await expect(view(page)).toContainText("Changed since this message.");
  await expect(view(page).locator("img")).toBeInViewport();
});

test("a picture that doesn't come can be asked for again", async ({ page }) => {
  const pictures: Record<string, Buffer | number> = { shot: 500 };
  await serve(page, pictures);
  await open(page);
  await give(page, `${root}/shot.png`, "shot");
  await say(page, "![The header](shot.png)", [
    link("shot.png", { width: 800, height: 400 }),
  ]);
  await expect(frames(page)).toContainText("shot.png · couldn't be loaded");
  const before = await box(page);
  pictures.shot = png(800, 400);
  await frames(page).getByRole("button", { name: "Retry" }).click();
  await expect(shown(page)).toBeVisible();
  expect(await box(page)).toEqual(before);
});

test("a picture too large to show in place opens as a file", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(
    (path) =>
      window.__mockHub!.setFile(
        path,
        { kind: "large", size: 11_000_000, modified: 1 },
        "/v1/file?t=big",
      ),
    `${root}/big.png`,
  );
  await say(page, "![Big](big.png)", [
    link("big.png", { width: 4000, height: 3000 }),
  ]);
  await frames(page)
    .getByRole("button", { name: /big\.png/ })
    .click();
  await expect(view(page)).toContainText("not shown here");
});

test("a busy hub is asked again", async ({ page }) => {
  await serve(page, { shot: png(800, 400) });
  await open(page);
  await page.evaluate(
    (path) => window.__mockHub!.setFile(path, { error: "busy" }),
    `${root}/shot.png`,
  );
  await say(page, "![The header](shot.png)", [
    link("shot.png", { width: 800, height: 400 }),
  ]);
  await expect.poll(() => opens(page)).toBe(1);
  await give(page, `${root}/shot.png`, "shot");
  await expect(shown(page)).toBeVisible();
  expect(await opens(page)).toBe(2);
});

test("a picture that comes into view without a connection loads when it's back", async ({
  page,
}) => {
  await serve(page, { shot: png(800, 400) });
  await open(page);
  await give(page, `${root}/shot.png`, "shot");
  await farAbove(page);
  await expect(transcript(page).getByText("Later.").last()).toBeInViewport();
  expect(await opens(page)).toBe(0);
  await page.evaluate(() => window.__mockHub!.online(false));
  await transcript(page).evaluate((e) => (e.scrollTop = 0));
  await expect(frames(page)).toBeInViewport();
  await expect(frames(page)).toHaveText("");
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(shown(page)).toBeVisible();
});

const step = (url: string | undefined): TranscriptEvent[] => [
  {
    id: "900:0",
    kind: "call",
    callId: "r1",
    tool: "read",
    name: "Read",
    title: "shot.png",
    path: `${root}/shot.png`,
    ts: new Date(at).toISOString(),
  },
  {
    id: "901:0",
    kind: "result",
    callId: "r1",
    status: "ok",
    lines: 0,
    text: "",
    images: [
      {
        media: "image/png",
        bytes: 40_960,
        width: 600,
        height: 400,
        ...(url ? { url } : {}),
      },
    ],
    ts: new Date(at).toISOString(),
  },
];

test("a step shows its picture once opened, and a tap has it whole", async ({
  page,
}) => {
  const served = await serve(page, { step: png(600, 400) });
  await open(page);
  await append(page, step("/v1/picture?t=step"));
  const row = transcript(page).getByTestId("tool-toggle").last();
  await expect(row).toContainText("picture");
  expect(served.asked).toEqual([]);
  await row.click();
  await expect(shown(page)).toHaveAttribute("src", "/v1/picture?t=step");
  // The row names the file; below it are only the way to it and the picture.
  await expect(transcript(page).getByTestId("tool-body").last()).toHaveText(
    "Open file",
    { useInnerText: true },
  );
  const { width, height } = await box(page);
  expect(width / height).toBeCloseTo(1.5, 1);
  await frames(page).getByRole("button", { name: "Open image" }).click();
  await expect(viewer(page).locator("img")).toHaveAttribute(
    "src",
    "/v1/picture?t=step",
  );
  await expect(viewer(page)).toContainText("picture.png");
  await expect(viewer(page)).toContainText("40 KB · from the agent");
});

test("a step opened without a connection loads its picture when it's back", async ({
  page,
}) => {
  const served = await serve(page, { step: png(600, 400) });
  await open(page);
  await append(page, step("/v1/picture?t=step"));
  await page.evaluate(() => window.__mockHub!.online(false));
  await transcript(page).getByTestId("tool-toggle").last().click();
  await expect(frames(page)).toBeInViewport();
  expect(served.asked).toEqual([]);
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(shown(page)).toBeVisible();
});

test("a step's picture that can't be had says so", async ({ page }) => {
  await serve(page, { step: 404 });
  await open(page);
  await append(page, step("/v1/picture?t=step"));
  await transcript(page).getByTestId("tool-toggle").last().click();
  await expect(transcript(page)).toContainText(
    "Picture · 40 KB · not available",
  );
});

test("a step's picture with no address yet is only counted", async ({
  page,
}) => {
  await open(page);
  await append(page, step(undefined));
  const row = transcript(page).getByTestId("tool-toggle").last();
  await row.click();
  await expect(row).toContainText("picture");
  await expect(frames(page)).toHaveCount(0);
  await expect(transcript(page).getByTestId("tool-body").last()).toHaveText(
    "Open file No result so far.",
    { useInnerText: true },
  );
});

test("a step without a result says so, and its whole path is in the row", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page);
  const [call] = step(undefined);
  const path = `${root}/${"a-long-folder-name/".repeat(4)}shot.png`;
  await append(page, [{ ...call, path } as TranscriptEvent]);
  const row = transcript(page).getByTestId("tool-toggle").last();
  const top = (part: string) =>
    row.locator(part).evaluate((e) => {
      const { top, height } = e.getBoundingClientRect();
      return top + height / 2;
    });
  await row.click();
  await expect(transcript(page).getByTestId("tool-body").last()).toHaveText(
    "Open file No result so far.",
    { useInnerText: true },
  );
  const target = row.locator(".target");
  expect(
    await target.evaluate((e) => e.scrollWidth - e.clientWidth),
  ).toBeLessThanOrEqual(0);
  expect((await target.boundingBox())!.height).toBeGreaterThan(40);
  // The icon and the arrow stay beside the tool's name, on the first line.
  for (const part of [".step-icon", ".chev"])
    expect(Math.abs((await top(part)) - (await top(".tool")))).toBeLessThan(3);
});

test("a narrow picture that changed says only that, and reads out the rest", async ({
  page,
}) => {
  await serve(page, { now: png(390, 844) });
  await open(page);
  await give(page, `${root}/shot.png`, "now", at + 60_000);
  await say(page, "![The phone](shot.png)", [
    link("shot.png", { width: 390, height: 844 }),
  ]);
  const note = frames(page).locator(".picture-note");
  await expect(note).toHaveText("Changed since this message");
  // One line of 20 px, its padding and its edge.
  expect((await note.boundingBox())!.height).toBeLessThan(30);
  expect((await note.boundingBox())!.width).toBeLessThan(80);
});

/** The address `one` answers as the hub does once the file has changed, and the hub then has the
 * picture at `now`. */
async function changed(page: Page, path: string, now: string) {
  await page.route(/\/v1\/file\?t=one/, async (route) => {
    await give(page, path, now);
    await route.fulfill({ status: 409, body: "" });
  });
}

test("a picture that changed since the hub's answer is asked for again", async ({
  page,
}) => {
  await serve(page, { two: png(800, 400) });
  await open(page);
  await changed(page, `${root}/shot.png`, "two");
  await give(page, `${root}/shot.png`, "one");
  await say(page, "![The header](shot.png)", [
    link("shot.png", { width: 800, height: 400 }),
  ]);
  await expect(frames(page).locator("img")).toHaveAttribute(
    "src",
    "/v1/file?t=two",
  );
  expect(await opens(page)).toBe(2);
});

test("so is one in the file view, and its download has a ticket of its own", async ({
  page,
}) => {
  await serve(page, { two: png(800, 400) });
  await open(page);
  await changed(page, `${root}/shot.png`, "two");
  await give(page, `${root}/shot.png`, "one");
  await say(page, "Here is [the header](shot.png).", [link("shot.png")]);
  await transcript(page).locator("a.file-link").click();
  await expect(view(page).locator("img")).toHaveAttribute(
    "src",
    "/v1/file?t=two",
  );
  expect(await opens(page)).toBe(2);
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (window.__mockHub!.inspect() as { fileTickets: string[] })
            .fileTickets,
      ),
    )
    .toContain(`${root}/shot.png`);
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", "/v1/file?t=two");
});

test("a picture's file is asked for without its text", async ({ page }) => {
  await serve(page, { shot: png(800, 400) });
  await open(page);
  await give(page, `${root}/shot.png`, "shot");
  await say(page, "![The header](shot.png)", [link("shot.png")]);
  await expect(frames(page).locator("img")).toBeVisible();
  expect(
    await page.evaluate(
      () =>
        (window.__mockHub!.inspect() as { fileFetches: string[] }).fileFetches,
    ),
  ).toEqual([`${root}/shot.png`]);
});
