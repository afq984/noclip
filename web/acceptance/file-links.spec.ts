import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

// Paths in a host agent's text that open as files (api.md §2.9, "Files a host agent names").
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const root = "/home/wh/website";
const main = `${root}/src/main.go`;
const png =
  "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

const field = (page: Page) => page.getByTestId("composer-input");
const transcript = (page: Page) => page.getByTestId("transcript");
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const link = (page: Page, name: string) =>
  transcript(page).locator("a.file-link", { hasText: name });
const lines = Array.from({ length: 200 }, (_, i) => `line ${i + 1}`);

/** A file the mock hub has, as text of `lines`. */
const give = (
  page: Page,
  path: string,
  body = lines.join("\n") + "\n",
  modified = 1794016800000,
) =>
  page.evaluate(
    ({ path, body, modified }) =>
      window.__mockHub!.setFile(
        path,
        { kind: "text", size: body.length, modified, data: btoa(body) },
        "/v1/file?t=one",
      ),
    { path, body, modified },
  );

/** The agent says `text`, of which the hub lists `links`. */
async function say(
  page: Page,
  text: string,
  links: { target: string; path: string; line?: number }[],
  id: `${number}:${number}` = "900:0",
) {
  const event: TranscriptEvent = {
    id,
    kind: "text",
    text,
    links,
    ts: new Date(1794016800000).toISOString(),
  };
  await page.evaluate(
    (event) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
    event,
  );
}

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
  await expect(transcript(page)).toBeVisible();
}

const said = [
  "I changed [the server](src/main.go:120) and `src/util.go:2`.",
  "",
  "`nope.go` is not there, [the docs](https://example.com/docs) are elsewhere,",
  "and `main.go` stays as it is.",
  "",
  "```",
  "src/util.go:2",
  "```",
].join("\n");
const listed = [
  { target: "src/main.go:120", path: main, line: 120 },
  { target: "src/util.go:2", path: `${root}/src/util.go`, line: 2 },
];

async function named(page: Page, url = idle) {
  await open(page, url);
  // Enough before it that the text can be scrolled away from.
  await say(page, "Earlier.\n\n".repeat(60), [], "800:0");
  await say(page, said, listed);
  await say(page, "Later.\n\n".repeat(60), [], "901:0");
  await give(page, main);
  await give(page, `${root}/src/util.go`);
  await link(page, "the server").scrollIntoViewIfNeeded();
}

const place = (page: Page) =>
  link(page, "the server").evaluate((e) => e.getBoundingClientRect().top);
/** Where the digits of line 120's number start. */
const digits = (page: Page) =>
  view(page)
    .locator("#L120 .file-line-number")
    .evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      return range.getBoundingClientRect().left;
    });
const opens = (page: Page) =>
  page.evaluate(
    () => (window.__mockHub!.inspect() as { fileOpens: unknown[] }).fileOpens,
  );

test("only the paths the hub lists are file links", async ({ page }) => {
  await named(page);
  await expect(transcript(page).locator("a.file-link")).toHaveCount(2);
  await expect(link(page, "src/util.go:2").locator("code")).toHaveText(
    "src/util.go:2",
  );
  const web = transcript(page).getByRole("link", { name: "the docs" });
  await expect(web).toHaveAttribute("href", "https://example.com/docs");
  await expect(web).toHaveAttribute("target", "_blank");
});

test("links on lines one above another each open their own file", async ({
  page,
}) => {
  await open(page);
  // At this width the second link starts the line under the first.
  await say(
    page,
    "[the server](src/main.go:120) starts the slow read in the hub, and `src/util.go:2` is the other place.",
    listed,
  );
  await give(page, main);
  await give(page, `${root}/src/util.go`);
  const first = link(page, "the server").locator(".words"),
    second = link(page, "src/util.go:2").locator(".words");
  const one = (await first.boundingBox())!,
    two = (await second.boundingBox())!;
  expect(two.y - one.y).toBeLessThan(30);
  expect(two.y).toBeGreaterThan(one.y + one.height - 1);
  expect(two.x).toBeLessThan(one.x + one.width);
  // Low on the upper link's words, where the lower one's room for a finger reaches up.
  await first.click({ position: { x: 5, y: one.height - 1 } });
  await expect(view(page).locator(".viewer-details")).toHaveAttribute(
    "title",
    main,
  );
});

test("a long path leaves Download on the screen", async ({ page }) => {
  await open(page);
  const path = `${root}/${"a-long-folder-name/".repeat(6)}main.go`;
  await say(page, "[deep](deep.go)", [{ target: "deep.go", path }]);
  await give(page, path);
  await link(page, "deep").click();
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toBeInViewport({ ratio: 1 });
});

test("a file with long lines starts at its left edge", async ({ page }) => {
  // At a desk a long line doesn't wrap.
  await page.setViewportSize({ width: 1106, height: 723 });
  await named(page);
  await give(page, main, `${"long ".repeat(40)}\n`.repeat(130));
  await link(page, "the server").click();
  await expect(view(page).locator("#L120")).toBeInViewport();
  expect(await digits(page)).toBeGreaterThanOrEqual(16);
});

test("the line's number stays in sight when the text scrolls sideways", async ({
  page,
}) => {
  // At a desk a long line doesn't wrap.
  await page.setViewportSize({ width: 1106, height: 723 });
  await named(page);
  await give(page, main, `\t${"long ".repeat(60)}\n`.repeat(130));
  await link(page, "the server").click();
  const line = view(page).locator("#L120");
  await expect(line).toBeInViewport();
  const before = await digits(page);
  const text = line.locator(".file-line-text");
  const x = (await text.boundingBox())!.x;
  await view(page)
    .locator(".viewer-stage")
    .evaluate((el) => (el.scrollLeft = 150));
  await expect
    .poll(async () => (await text.boundingBox())!.x)
    .toBeCloseTo(x - 150, 0);
  expect(await digits(page)).toBeCloseTo(before, 0);
  // The text passes under the number, so the number's ground has to be solid.
  for (const at of ["#L120", "#L119"])
    expect(
      await view(page)
        .locator(`${at} .file-line-number`)
        .evaluate((el) => getComputedStyle(el).backgroundColor),
    ).not.toMatch(/^rgba\(|\/ |transparent/);
});

test("the line a link names isn't marked in the colour of a question", async ({
  page,
}) => {
  await named(page);
  await link(page, "the server").click();
  const line = view(page).locator("#L120");
  await expect(line).toHaveClass(/file-line--selected/);
  const [marked, plain, attention] = await line.evaluate((el) => {
    const probe = document.createElement("i");
    probe.style.background = "var(--attention-bg)";
    el.append(probe);
    const colours = [el, el.previousElementSibling!, probe].map(
      (e) => getComputedStyle(e).backgroundColor,
    );
    probe.remove();
    return colours;
  });
  expect(marked).not.toBe(plain);
  expect(marked).not.toBe(attention);
});

test("only a web link has the arrow, and its name leaves it out", async ({
  page,
}) => {
  await named(page);
  const arrow = (name: string) =>
    transcript(page)
      .getByRole("link", { name, exact: true })
      .locator(".words")
      .evaluate((el) => getComputedStyle(el, "::after").content);
  // With the selector for text: phones may draw the bare arrow as an emoji.
  expect(await arrow("the docs")).toContain("\u2197\ufe0e");
  expect(await arrow("the server")).toBe("none");
  expect(await arrow("src/util.go:2")).toBe("none");
});

test("a link opens the file at its line, and Back returns to the same place", async ({
  page,
}) => {
  await named(page);
  await field(page).fill("half a thought");
  const before = await place(page);
  const url = page.url();

  await link(page, "the server").click();
  await expect(view(page)).toBeVisible();
  await expect(view(page).locator(".viewer-details b")).toHaveText("main.go");
  await expect(view(page).locator(".viewer-details small")).toContainText(
    "~/website/src",
  );
  await expect(view(page).locator("#L120")).toHaveClass(/file-line--selected/);
  await expect(view(page).locator("#L120")).toBeInViewport();
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toHaveAttribute("href", "/v1/file?t=one");
  expect(await opens(page)).toEqual([{ m: "box:host", path: main }]);

  await page.goBack();
  await expect(view(page)).toHaveCount(0);
  expect(page.url()).toBe(url);
  await expect(field(page)).toHaveValue("half a thought");
  expect(Math.abs((await place(page)) - before)).toBeLessThan(2);

  await page.goForward();
  await expect(view(page).locator("#L120")).toBeVisible();
});

test("closing it leaves a folded question folded", async ({ page }) => {
  await named(page);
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
  const card = page.getByTestId("ask-card");
  await page.getByTestId("ask-toggle").click();
  await expect(card).toHaveAttribute("data-collapsed", "true");
  await link(page, "the server").click();
  await expect(view(page).locator("#L120")).toBeVisible();
  await page.goBack();
  await expect(view(page)).toHaveCount(0);
  await expect(card).toHaveAttribute("data-collapsed", "true");
});

test("× and Escape close it once, and a second press goes no further", async ({
  page,
}) => {
  await named(page);
  const url = page.url();

  await link(page, "the server").click();
  await view(page).getByRole("button", { name: "Close file" }).dblclick();
  await expect(view(page)).toHaveCount(0);
  await expect(link(page, "the server")).toBeFocused();
  expect(page.url()).toBe(url);

  await link(page, "src/util.go:2").click();
  await expect(view(page).locator("#L2")).toHaveClass(/file-line--selected/);
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(view(page)).toHaveCount(0);
  expect(page.url()).toBe(url);
  // What was under the file is the entry on show: Back leaves the agent, not a file.
  await link(page, "the server").click();
  await expect(view(page)).toBeVisible();
  expect(
    await page.evaluate(() => !!(history.state as { file?: unknown }).file),
  ).toBe(true);
});

test("a reload keeps the file open, and Back still closes it", async ({
  page,
}) => {
  await named(page);
  await link(page, "the server").click();
  await expect(view(page).locator("#L120")).toBeVisible();
  await page.reload();
  // The mock hub begins again without the file.
  await expect(view(page)).toContainText(
    "There's no file here now: ~/website/src/main.go",
  );
  await page.goBack();
  await expect(view(page)).toHaveCount(0);
  await expect(field(page)).toBeVisible();
});

for (const [name, file, words] of [
  [
    "a missing file",
    { error: "gone" },
    "There's no file here now: ~/website/src/main.go",
  ],
  [
    "a folder",
    { error: "folder" },
    "This is a folder. noclip can't show folders yet.",
  ],
  [
    "a file that may not be read",
    { error: "denied" },
    "noclip can't read this file: permission denied",
  ],
  [
    "a file that can't be read",
    { error: "unreadable", reason: "input/output error" },
    "noclip can't read this file: input/output error",
  ],
  [
    "a hub with too many reads under way",
    { error: "busy" },
    "Too many files are being read on Host. Try again shortly.",
  ],
  [
    "a file too big to show",
    { kind: "large", size: 3 << 20, modified: 1 },
    "3 MB, not shown here.",
  ],
] as const)
  test(`${name} is a plain sentence`, async ({ page }) => {
    await named(page);
    await page.evaluate(
      ({ path, file }) => window.__mockHub!.setFile(path, file),
      { path: main, file },
    );
    await link(page, "the server").click();
    await expect(view(page).locator(".viewer-stage")).toContainText(words);
    await expect(view(page).locator(".viewer-details b")).toHaveText("main.go");
  });

test("a picture shows", async ({ page }) => {
  await named(page);
  await page.evaluate(
    ({ path, src }) =>
      window.__mockHub!.setFile(
        path,
        { kind: "image", size: 70, modified: 1794016800000 },
        src,
      ),
    { path: main, src: png },
  );
  await link(page, "the server").click();
  await expect(view(page).locator(".file-image img")).toHaveAttribute(
    "src",
    png,
  );
});

test("a file changed since the message says that the line may be another", async ({
  page,
}) => {
  await named(page);
  await give(page, main, undefined, 1794016800000 + 60_000);
  await link(page, "the server").click();
  const note = view(page).getByRole("status");
  await expect(note).toHaveText(
    "Changed since this message. Line 120 may be a different one now.",
  );
  // The file opens far down, and the note is seen there: under the head, outside what scrolls,
  // and still there further on.
  await expect(view(page).locator("#L120")).toBeInViewport();
  await expect(note).toBeInViewport({ ratio: 1 });
  const bottom = async (of: typeof note) => {
    const box = (await of.boundingBox())!;
    return box.y + box.height;
  };
  const stage = view(page).locator(".viewer-stage");
  expect((await stage.boundingBox())!.y).toBeGreaterThanOrEqual(
    await bottom(note),
  );
  await stage.evaluate((el) => el.scrollTo(0, el.scrollHeight));
  await expect(note).toBeInViewport({ ratio: 1 });
  await view(page).getByRole("button", { name: "Close file" }).click();
  await give(page, main, undefined, 1794016800000 - 60_000);
  await link(page, "the server").click();
  await expect(view(page).locator("#L120")).toBeVisible();
  await expect(view(page).getByRole("status")).toHaveCount(0);
});

for (const again of [false, true])
  test(`a file that comes late still opens${again ? ", asked twice" : ""}`, async ({
    page,
  }) => {
    await page.clock.install();
    await named(page);
    await page.evaluate(() => window.__mockHub!.answerFiles("late"));
    await link(page, "the server").click();
    await page.clock.runFor(30_000);
    await expect(view(page)).toContainText(
      "No answer yet. The file shows here when it comes.",
    );
    await expect(view(page)).not.toContainText("offline");
    if (again) {
      await view(page).getByRole("button", { name: "Try again" }).click();
      await expect(
        view(page).getByRole("status", { name: "Loading file" }),
      ).toBeVisible();
    }
    await page.evaluate(() => window.__mockHub!.answerFiles("now"));
    await expect(view(page).locator("#L120")).toBeVisible();
    await page.clock.runFor(30_000);
    await expect(view(page).locator("#L120")).toBeVisible();
  });

test("a file that never comes can be asked for again", async ({ page }) => {
  await page.clock.install();
  await named(page);
  await page.evaluate(() => window.__mockHub!.answerFiles("never"));
  await link(page, "the server").click();
  await page.clock.runFor(600_000);
  const again = view(page).getByRole("button", { name: "Try again" });
  await expect(again).toBeVisible();
  await page.evaluate(() => window.__mockHub!.answerFiles("now"));
  await again.click();
  await expect(view(page).locator("#L120")).toBeVisible();
  await expect(again).toHaveCount(0);
});

test("paths behind Show more are links", async ({ page }) => {
  await open(page);
  await page.evaluate(
    ({ event, full }) => {
      window.__mockHub!.setFetch("long1", "claude/a-2-idle", full);
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]);
    },
    {
      event: {
        id: "900:0" as const,
        kind: "text" as const,
        text: "A long answer begins.",
        more: { h: "long1", lines: 90, bytes: 4000 },
        links: listed,
      },
      full: `A long answer begins.\n\n${"Words.\n\n".repeat(20)}And [the server](src/main.go:120) is last.`,
    },
  );
  await give(page, main);
  await expect(transcript(page)).toContainText("A long answer begins.");
  await page.getByRole("button", { name: /^Show more/ }).click();
  await expect(transcript(page)).toContainText("is last.");
  // Once, as text, and not again as it stands in the file of the session.
  await expect(transcript(page).getByText("A long answer begins.")).toHaveCount(
    1,
  );
  await link(page, "the server").click();
  await expect(view(page).locator("#L120")).toBeVisible();
});

test("a link's address on a line of its own is hidden only if a link uses it", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(
    (event) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
    {
      id: "900:0" as const,
      kind: "text" as const,
      text: "See [the server][s].\n\n[s]: src/main.go:120\n[FAIL]: TestFoo",
      links: listed,
    },
  );
  await give(page, main);
  await expect(link(page, "the server")).toBeVisible();
  await expect(transcript(page)).toContainText("[FAIL]: TestFoo");
  await expect(transcript(page)).not.toContainText("[s]:");
});

test("without the hub, the file waits and opens when it's back", async ({
  page,
}) => {
  await named(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await link(page, "the server").click();
  await expect(view(page)).toContainText(
    "noclip isn't connected. The file opens when it's back.",
  );
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(view(page).locator("#L120")).toBeVisible();
});

// From 1400 px the list stays beside the conversation and the file (file-pane.spec.ts).
test.describe("wide desk", () => {
  test.use({ viewport: { width: 1400, height: 800 } });

  test("the list stays beside an open file, and another agent closes it", async ({
    page,
  }) => {
    await named(page);
    const list = page.locator(".desktop-agents");
    await link(page, "the server").click();
    await expect(view(page)).toBeVisible();
    const side = (await list.boundingBox())!,
      file = (await view(page).boundingBox())!;
    expect(file.x).toBeGreaterThanOrEqual(side.x + side.width - 1);
    expect(file.x + file.width).toBeCloseTo(1400, 0);
    await expect(view(page)).toHaveAttribute("aria-modal", "false");

    await list.locator('[data-agent="box:host/a-6-working"]').click();
    await expect(view(page)).toHaveCount(0);
    await expect(page).toHaveURL(/a-6-working/);
    await page.goBack();
    await expect(page).toHaveURL(/a-2-idle/);
    await expect(view(page)).toHaveCount(0);
    await expect(link(page, "the server")).toBeVisible();
  });

  test("its own row only closes the file", async ({ page }) => {
    await named(page);
    const entries = await page.evaluate(() => history.length);
    await link(page, "the server").click();
    await page
      .locator('.desktop-agents [data-agent="box:host/a-2-idle"]')
      .click();
    await expect(view(page)).toHaveCount(0);
    // Nothing was added to go back through: the file's entry is still the one ahead.
    expect(await page.evaluate(() => history.length)).toBe(entries + 1);
    await page.goForward();
    await expect(view(page)).toBeVisible();
  });

  test("typing goes on where it was", async ({ page }) => {
    await page.setViewportSize({ width: 1106, height: 723 });
    await named(page);
    await field(page).fill("half a thought");
    await field(page).evaluate((e: HTMLTextAreaElement) =>
      e.setSelectionRange(4, 4),
    );
    await link(page, "the server").click();
    await expect(view(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(field(page)).toBeFocused();
    await page.keyboard.type("!");
    await expect(field(page)).toHaveValue("half! a thought");
  });

  test("a sheet of the list lies over the file, and Escape closes it first", async ({
    page,
  }) => {
    await named(page);
    await link(page, "the server").click();
    await expect(view(page).locator("#L120")).toBeVisible();
    // The list says what's wrong only while something is.
    await page.evaluate(() => window.__mockHub!.online(false));
    await page.locator(".desktop-agents button.health").click();
    const sheet = page.getByRole("dialog", { name: "Connection details" });
    await expect(sheet).toBeVisible();
    await sheet.click({ position: { x: 20, y: 20 } });
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
    await expect(view(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(view(page)).toHaveCount(0);
  });
});
