import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// Reload in an open file: the text changes only by it, and what was being read stays.

test.use({ viewport: { width: 1106, height: 723 } });

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const reload = (page: Page) =>
  view(page).getByRole("button", { name: "Reload file" });
const head = (page: Page) => view(page).locator(".viewer-details small");
const row = (page: Page, line: number) =>
  view(page).locator(`#L${line} .file-line-text`);
/** What the head announces to a screen reader. */
const said = (page: Page) => view(page).locator("header [aria-live]");
/** "Couldn't reload" as it's seen. */
const failed = (page: Page) =>
  view(page)
    .locator(".file-word, .file-word-in")
    .filter({ hasText: "Couldn't reload", visible: true });
const writing = (page: Page) =>
  view(page).getByRole("textbox", { name: /^Comment on/ });

const day = 86_400_000;
const first = Date.UTC(2026, 0, 5, 12);

/** What the hub has at the file's path from now on. */
const write = (
  page: Page,
  name: string,
  body: string,
  modified = first + day,
  url = "/v1/file?t=two",
) =>
  page.evaluate(
    ({ name, body, modified, url }) =>
      window.__mockHub!.setFile(
        `/home/jo/website/${name}`,
        { kind: "text", size: body.length, modified, data: btoa(body) },
        url,
      ),
    { name, body, modified, url },
  );
const fail = (page: Page, name: string, error: "gone" | "busy" | "denied") =>
  page.evaluate(
    ({ name, error }) =>
      window.__mockHub!.setFile(`/home/jo/website/${name}`, { error }),
    { name, error },
  );

async function open(page: Page, name: string, body: string, line?: number) {
  await at(page);
  await write(page, name, body, first, "/v1/file?t=one");
  await follow(page, name, line);
  await expect(head(page)).toContainText("modified");
}
/** The agent whose conversation the links are sent in. */
async function at(page: Page) {
  await page.goto(idle);
  await expect(page.getByTestId("composer-input")).toBeVisible();
}
/** Has the agent link to the file, at a line or a heading of it, and follows the link. */
async function follow(
  page: Page,
  name: string,
  line?: number,
  heading?: string,
) {
  await page.evaluate(
    ({ name, line, heading }) => {
      const target = line
        ? `${name}:${line}`
        : heading
          ? `${name}#${heading}`
          : name;
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "900:0",
          kind: "text",
          text: `See [${name}](${target}).`,
          links: [
            {
              target,
              path: `/home/jo/website/${name}`,
              ...(line ? { line } : {}),
              ...(heading ? { heading } : {}),
            },
          ],
          ts: "2026-11-07T12:00:00Z",
        },
      ]);
    },
    { name, line, heading },
  );
  await page.getByRole("link", { name, exact: true }).click();
}

const lines = (n: number, word = "line") =>
  Array.from({ length: n }, (_, i) => `${word} ${i + 1}`).join("\n") + "\n";

test("the text changes only by Reload, which is left of Download", async ({
  page,
}) => {
  await open(page, "a.txt", "before\n");
  await expect(head(page)).toContainText("5 Jan");
  const download = view(page).getByRole("link", { name: "Download file" });
  await expect(download).toHaveAttribute("href", "/v1/file?t=one");
  expect((await reload(page).boundingBox())!.x).toBeLessThan(
    (await download.boundingBox())!.x,
  );
  await write(page, "a.txt", "after\n");
  await expect(row(page, 1)).toHaveText("before");
  await reload(page).click();
  await expect(row(page, 1)).toHaveText("after");
  await expect(head(page)).toContainText("6 Jan");
  await expect(download).toHaveAttribute("href", "/v1/file?t=two");
  await expect(reload(page)).toHaveAttribute("aria-busy", "false");
});

test("the old text stays until the new one is there", async ({ page }) => {
  await open(page, "a.txt", "before\n");
  await write(page, "a.txt", "after\n");
  await page.evaluate(() => window.__mockHub!.answerFiles("late"));
  await reload(page).click();
  await expect(reload(page)).toHaveAttribute("aria-busy", "true");
  await expect(row(page, 1)).toHaveText("before");
  await expect(view(page).locator(".spinner")).toHaveCount(0);
  await page.evaluate(() => window.__mockHub!.answerFiles("now"));
  await expect(row(page, 1)).toHaveText("after");
});

test("an answer that it couldn't be read leaves the text, and says so", async ({
  page,
}) => {
  await open(page, "a.txt", "before\n");
  await expect(said(page).filter({ hasText: "reload" })).toHaveCount(0);
  await fail(page, "a.txt", "busy");
  await reload(page).click();
  await expect(said(page)).toHaveText("Couldn't reload");
  await expect(failed(page)).toHaveCount(1);
  // Beside the button, the file's time still there.
  expect((await failed(page).boundingBox())!.x).toBeLessThan(
    (await reload(page).boundingBox())!.x,
  );
  await expect(head(page)).toContainText("modified");
  await expect(row(page, 1)).toHaveText("before");
  // The next press takes the word away, and here brings the file.
  await write(page, "a.txt", "after\n");
  await reload(page).click();
  await expect(row(page, 1)).toHaveText("after");
  await expect(failed(page)).toHaveCount(0);
});

test("a narrow head says it in place of the file's time", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, "a.txt", "before\n");
  await fail(page, "a.txt", "busy");
  await reload(page).click();
  await expect(failed(page)).toHaveCount(1);
  await expect(view(page).getByText(/^modified /)).toBeHidden();
  const word = (await failed(page).boundingBox())!,
    small = (await head(page).boundingBox())!;
  expect(word.y).toBeGreaterThanOrEqual(small.y - 1);
  expect(word.y + word.height).toBeLessThanOrEqual(small.y + small.height + 1);
});

test("a connection that goes while it reads is said too", async ({ page }) => {
  await open(page, "a.txt", "before\n");
  await page.evaluate(() => window.__mockHub!.answerFiles("late"));
  await reload(page).click();
  await expect(reload(page)).toHaveAttribute("aria-busy", "true");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(failed(page)).toHaveCount(1);
  await expect(reload(page)).toHaveAttribute("aria-busy", "false");
  await expect(row(page, 1)).toHaveText("before");
});

test("another file opened has no word of the last one", async ({ page }) => {
  await open(page, "a.txt", "before\n");
  await fail(page, "a.txt", "busy");
  await reload(page).click();
  await expect(failed(page)).toHaveCount(1);
  await view(page).getByRole("button", { name: "Close file" }).click();
  await write(page, "a.txt", "before\n", first);
  await page.getByRole("link", { name: "a.txt", exact: true }).click();
  await expect(row(page, 1)).toHaveText("before");
  await expect(failed(page)).toHaveCount(0);
});

test("a file that's gone is said as on opening, and Reload finds it again", async ({
  page,
}) => {
  await open(page, "a.txt", "before\n");
  await fail(page, "a.txt", "gone");
  await reload(page).click();
  await expect(view(page)).toContainText("There's no file here now");
  await write(page, "a.txt", "back\n");
  await reload(page).click();
  await expect(row(page, 1)).toHaveText("back");
});

test("offline it's off", async ({ page }) => {
  await open(page, "a.txt", "before\n");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(reload(page)).toBeDisabled();
  // And looks it, under the pointer too.
  await reload(page).hover({ force: true });
  await expect(reload(page)).toHaveCSS("opacity", "0.5");
  await expect(reload(page)).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  await expect(row(page, 1)).toHaveText("before");
});

/** The first of these in sight in the view, and how far up it begins. */
const atTop = (page: Page, selector: string) =>
  view(page)
    .locator(".viewer-stage")
    .evaluate((stage, selector) => {
      const top = stage.getBoundingClientRect().top;
      const at = [...stage.querySelectorAll<HTMLElement>(selector)].find(
        (part) => part.getBoundingClientRect().bottom > top,
      )!;
      return [
        at.id || at.textContent!.slice(0, 14),
        Math.round(at.getBoundingClientRect().top - top),
      ];
    }, selector);
/** Puts the element at the top of the view, and this much above it. */
const putAtTop = (page: Page, selector: string, above: number) =>
  view(page)
    .locator(".viewer-stage")
    .evaluate(
      (stage, [selector, above]) => {
        const part = stage.querySelector(selector)!;
        part.scrollIntoView({ block: "start" });
        stage.scrollTop += above;
      },
      [selector, above] as const,
    );

test("a long file keeps its line at the top", async ({ page }) => {
  await open(page, "a.txt", lines(3000));
  await putAtTop(page, "#L1503", 7);
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
  // Shorter lines and longer, and more of them below: the number is what's kept.
  await write(page, "a.txt", lines(3200, "changed"));
  await reload(page).click();
  await expect(row(page, 1503)).toHaveText("changed 1503");
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
  // Fewer lines than the one at the top: the last one stands for it.
  await write(page, "a.txt", lines(100, "short"), first + 2 * day, "/v1/x");
  await reload(page).click();
  await expect(row(page, 100)).toHaveText("short 100");
  await expect(row(page, 100)).toBeInViewport();
});

test("a link's line doesn't take the reader back to it", async ({ page }) => {
  await open(page, "a.txt", lines(3000), 2000);
  await expect(row(page, 2000)).toBeInViewport();
  await putAtTop(page, "#L1503", 7);
  await write(page, "a.txt", lines(3000, "changed"));
  await reload(page).click();
  await expect(row(page, 1503)).toHaveText("changed 1503");
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
});

const paragraphs = (n: number) =>
  Array.from(
    { length: n },
    (_, i) =>
      `Paragraph ${i}. ${"What was being read stays where it was. ".repeat(3)}`,
  );

test("a Markdown page keeps its block, with more written above it", async ({
  page,
}) => {
  await open(page, "notes.md", paragraphs(80).join("\n\n"));
  await putAtTop(page, ".prose .line-block p, .prose p", 0);
  await view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => {
      const top = stage.getBoundingClientRect().top;
      const part = stage.querySelectorAll("p")[40]!;
      stage.scrollTop += part.getBoundingClientRect().top - top;
    });
  await expect.poll(() => atTop(page, "p")).toEqual(["Paragraph 40. ", 0]);
  await write(
    page,
    "notes.md",
    ["A new first paragraph.", "And another.", ...paragraphs(80)].join("\n\n"),
  );
  await reload(page).click();
  await expect(view(page)).toContainText("A new first paragraph.");
  await expect.poll(() => atTop(page, "p")).toEqual(["Paragraph 40. ", 0]);
});

test("a comment half written stays, and follows its line", async ({ page }) => {
  await open(page, "a.txt", lines(40));
  await view(page).locator("#L20 .file-line-number").click();
  await writing(page).fill("why twen");
  await write(page, "a.txt", `new\nnew\n${lines(40)}`);
  await reload(page).click();
  await expect(row(page, 1)).toHaveText("new");
  await expect(writing(page)).toHaveValue("why twen");
  await expect(writing(page)).toHaveAccessibleName("Comment on line 22");
  await writing(page).press("Enter");
  await expect(view(page).locator(".comment-added")).toContainText("why twen");
});

test("a phone has it too", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, "a.txt", "before\n");
  await write(page, "a.txt", "after\n");
  await reload(page).click();
  await expect(row(page, 1)).toHaveText("after");
});

test("Reload waits for the file to be there", async ({ page }) => {
  await at(page);
  // The text comes apart from the answer, and is held back.
  let send = () => {};
  const held = new Promise<void>((resolve) => (send = resolve));
  await page.route(/t=body/, async (route) => {
    await held;
    await route.fulfill({ body: "before\n" });
  });
  await page.evaluate((modified) => {
    window.__mockHub!.setFile(
      "/home/jo/website/a.txt",
      { kind: "text", size: 7, modified },
      "/v1/file?t=one",
      600_000,
      "/v1/file?t=body",
    );
    window.__mockHub!.answerFiles("late");
  }, first);
  await follow(page, "a.txt");
  await expect(reload(page)).toBeDisabled();
  await page.evaluate(() => window.__mockHub!.answerFiles("now"));
  await expect(head(page)).toContainText("modified");
  await expect(reload(page)).toBeDisabled();
  send();
  await expect(row(page, 1)).toHaveText("before");
  await expect(reload(page)).toBeEnabled();
});

/** Keeps the next answer about a file until `window.come()`. */
const holdAnswer = (page: Page) =>
  page.evaluate(() => {
    const model = document.querySelector("hub-agents")!.model;
    const inbox = model as unknown as {
      receive(message: { t: string }): void;
    };
    const receive = inbox.receive.bind(model);
    let held: (() => void) | undefined;
    inbox.receive = (message) => {
      if (message.t !== "file.content" || held) return receive(message);
      held = () => receive(message);
    };
    Object.assign(window, { come: () => held!() });
  });
const come = (page: Page) =>
  page.evaluate(() => (window as unknown as { come(): void }).come());
/** A file that couldn't be read in time, with Try again beside Reload. */
async function timedOut(page: Page) {
  await at(page);
  await page.evaluate(() =>
    window.__mockHub!.setFile("/home/jo/website/a.txt", { error: "timeout" }),
  );
  await follow(page, "a.txt");
  await expect(view(page)).toContainText("could not be read in time");
}
const tryAgain = (page: Page) =>
  view(page).getByRole("button", { name: "Try again" });

test("an older Try again's answer doesn't come over what Reload found", async ({
  page,
}) => {
  await timedOut(page);
  await write(page, "a.txt", "older\n");
  await holdAnswer(page);
  await tryAgain(page).click();
  await fail(page, "a.txt", "gone");
  await reload(page).click();
  await expect(view(page)).toContainText("There's no file here now");
  await come(page);
  await expect(view(page)).toContainText("There's no file here now");
  await expect(view(page).locator(".file-line")).toHaveCount(0);
});

test("Try again takes the place of a Reload that's still out", async ({
  page,
}) => {
  await timedOut(page);
  await fail(page, "a.txt", "gone");
  await holdAnswer(page);
  await reload(page).click();
  await write(page, "a.txt", "newer\n");
  await tryAgain(page).click();
  await expect(row(page, 1)).toHaveText("newer");
  await come(page);
  await expect(reload(page)).toHaveAttribute("aria-busy", "false");
  await expect(row(page, 1)).toHaveText("newer");
});

const scrolled = (page: Page) =>
  view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => stage.scrollTop);

test("at the very start the reader stays there, also after a link to a line", async ({
  page,
}) => {
  await open(page, "a.txt", lines(3000), 80);
  await expect(row(page, 80)).toBeInViewport();
  await view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => (stage.scrollTop = 0));
  await write(page, "a.txt", `new\n${lines(3000)}`);
  await reload(page).click();
  await expect(row(page, 1)).toHaveText("new");
  await expect.poll(() => scrolled(page)).toBe(0);
});

test("the line at the top stays there when a warning comes above the text", async ({
  page,
}) => {
  await open(page, "a.txt", lines(3000), 2000);
  await expect(row(page, 2000)).toBeInViewport();
  await putAtTop(page, "#L1503", 7);
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
  // Written after the link was sent.
  await write(page, "a.txt", lines(3000, "changed"), Date.UTC(2027, 0, 1));
  await reload(page).click();
  await expect(view(page)).toContainText("Changed since this message.");
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
});

test("a file grown too long to show whole keeps the reader's line in the part shown", async ({
  page,
}) => {
  await open(page, "a.txt", lines(20_100), 20_090);
  await expect(view(page)).toContainText("Showing lines 101–20,100");
  await putAtTop(page, "#L1503", 7);
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
  await write(page, "a.txt", lines(40_000));
  await reload(page).click();
  await expect(view(page)).toContainText("of 40,000");
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L1503", -7]);
  // Line numbers can be reached by keyboard, though the link's line isn't shown.
  await expect(view(page).locator('[data-gutter][tabindex="0"]')).toHaveCount(
    1,
  );
});

test("a long Markdown page shows the same part again", async ({ page }) => {
  // A paragraph takes two lines; the heading is near the end.
  const markdown = (n: number) =>
    [
      ...Array.from({ length: 10_040 }, (_, i) => `P ${i}.`),
      "## Setup",
      ...Array.from({ length: n }, (_, i) => `Q ${i}.`),
    ].join("\n\n");
  await at(page);
  await write(page, "notes.md", markdown(10), first, "/v1/file?t=one");
  await follow(page, "notes.md", undefined, "setup");
  const setup = view(page).getByRole("heading", { name: "Setup" });
  await expect(setup).toBeInViewport();
  await view(page)
    .locator(".viewer-stage")
    .evaluate((stage) => {
      const part = [...stage.querySelectorAll("p")].find(
        (p) => p.textContent === "P 700.",
      )!;
      part.scrollIntoView({ block: "start" });
    });
  await expect.poll(async () => (await atTop(page, "p"))[0]).toBe("P 700.");
  await write(page, "notes.md", markdown(10_000));
  await reload(page).click();
  await expect(view(page)).toContainText("of 40,");
  await expect.poll(async () => (await atTop(page, "p"))[0]).toBe("P 700.");
  // The heading is in the file still, if not in the part shown.
  await expect(view(page)).not.toContainText("No heading");
});

test("reading near the end of the part shown, the lines after stay", async ({
  page,
}) => {
  await open(page, "a.txt", lines(20_100), 20_090);
  await expect(view(page)).toContainText("Showing lines 101–20,100");
  await putAtTop(page, "#L20000", 0);
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L20000", 0]);
  await reload(page).click();
  await expect(reload(page)).toHaveAttribute("aria-busy", "false");
  await expect(view(page)).toContainText("Showing lines 101–20,100");
  await expect.poll(() => atTop(page, ".file-line")).toEqual(["L20000", 0]);
});
