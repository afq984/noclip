import { expect, test } from "../shared/browser-test.ts";
import type { Page, Route } from "@playwright/test";
import type { TranscriptEvent } from "../shared/protocol.ts";

// A text file too large for the answer to file.open is fetched by the address it gives.
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const root = "/home/jo/website";
const main = `${root}/src/main.go`;
const notes = `${root}/notes.md`;
const at = 1794016800000;
/** Large enough that the hub sends it apart from its answer. */
const long =
  Array.from({ length: 6000 }, (_, i) => `line ${i + 1}`).join("\n") + "\n";

const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const loading = (page: Page) =>
  view(page).getByRole("status", { name: "Loading file" });
const again = (page: Page) =>
  view(page).getByRole("button", { name: "Try again" });
const link = (page: Page, name = "the server") =>
  page.getByTestId("transcript").locator("a.file-link", { hasText: name });
const marked = (page: Page) => view(page).locator("#L120");
const opens = (page: Page) =>
  page.evaluate(
    () =>
      (window.__mockHub!.inspect() as { fileOpens: unknown[] }).fileOpens
        .length,
  );

/** A file of the mock hub's: its text goes apart from the answer if it's `long`. */
const give = (page: Page, path: string, body = long) =>
  page.evaluate(
    ({ path, body, modified, content }) =>
      window.__mockHub!.setFile(
        path,
        { kind: "text", size: body.length, modified, data: btoa(body) },
        "/v1/file?t=one",
        600_000,
        content,
      ),
    {
      path,
      body,
      modified: at,
      content: body.length > 32_768 ? "/v1/content?t=one" : undefined,
    },
  );

/** The GETs of texts. Each is answered by the next of `answers`, then with `body`. */
async function serve(page: Page, body = long) {
  const served = {
    asked: [] as string[],
    stopped: [] as string[],
    answers: [] as (number | "lost" | Promise<void>)[],
  };
  page.on("requestfailed", (request) => served.stopped.push(request.url()));
  await page.route("**/v1/content?*", async (route: Route) => {
    served.asked.push(route.request().url());
    const answer = served.answers.shift();
    if (answer === "lost") return route.abort();
    if (typeof answer === "number")
      return route.fulfill({ status: answer, body: "" });
    await answer;
    // It may have been given up meanwhile.
    await route
      .fulfill({ contentType: "text/plain", body })
      .catch(() => undefined);
  });
  return served;
}
function held() {
  let release!: () => void;
  return { until: new Promise<void>((done) => (release = done)), release };
}

async function named(page: Page, path = main, body = long) {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("transcript")).toBeVisible();
  const event: TranscriptEvent = {
    id: "900:0",
    kind: "text",
    text: "I changed [the server](src/main.go:120).",
    links: [
      {
        target: "src/main.go:120",
        path,
        ...(path === main ? { line: 120 } : {}),
      },
    ],
    ts: new Date(at).toISOString(),
  };
  await page.evaluate(
    (event) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
    event,
  );
  await give(page, path, body);
}

test("size and date show while a large text is on its way", async ({
  page,
}) => {
  const served = await serve(page);
  const hold = held();
  served.answers.push(hold.until);
  await named(page);
  await link(page).click();
  await expect.poll(() => served.asked.length).toBe(1);
  await expect(view(page).locator(".viewer-details")).toContainText(
    /58 KB\s+·\s+modified [^·]+·\s+~\/website\/src/,
  );
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toBeVisible();
  await expect(loading(page)).toBeVisible();
  hold.release();
  await expect(marked(page)).toHaveClass(/selected/);
  await expect(marked(page)).toBeInViewport();
  await expect(loading(page)).toHaveCount(0);
  await expect(view(page).locator(".file-line")).toHaveCount(6000);
});

test("a small text comes with the answer", async ({ page }) => {
  const served = await serve(page);
  await named(page, main, "package main\n".repeat(200));
  await link(page).click();
  await expect(marked(page)).toBeVisible();
  expect(served.asked).toEqual([]);
});

test("a large Markdown file shows as prose", async ({ page }) => {
  const body = "# Notes\n\n" + "Some words here.\n\n".repeat(3000);
  const served = await serve(page, body);
  await named(page, notes, body);
  await link(page).click();
  await expect(
    view(page).getByRole("heading", { name: "Notes" }),
  ).toBeVisible();
  expect(served.asked).toHaveLength(1);
});

test("Try again works while the text is loading", async ({ page }) => {
  await page.clock.install();
  const served = await serve(page);
  const hold = held();
  served.answers.push(hold.until);
  await named(page);
  await link(page).click();
  await expect.poll(() => served.asked.length).toBe(1);
  await expect(again(page)).toHaveCount(0);
  await page.clock.runFor(11_000);
  await expect(view(page)).toContainText("Still loading.");
  await again(page).click();
  await expect(marked(page)).toBeVisible();
  await expect(
    view(page).getByRole("button", { name: "Close file" }),
  ).toBeFocused();
  expect(served.asked).toHaveLength(2);
  expect(served.asked[1]).not.toBe(served.asked[0]);
  // The first one was given up, and its end changes nothing.
  expect(served.stopped).toEqual([served.asked[0]]);
  expect(await opens(page)).toBe(2);
  hold.release();
  await page.clock.runFor(30_000);
  await expect(marked(page)).toBeVisible();
  await expect(again(page)).toHaveCount(0);
});

for (const [how, leave] of [
  [
    "closing it",
    (page: Page) =>
      view(page).getByRole("button", { name: "Close file" }).click(),
  ],
  ["going back", (page: Page) => page.goBack()],
  [
    "another agent",
    (page: Page) =>
      page.evaluate(() => {
        history.pushState(
          {},
          "",
          "/a/box:host/a-6-working?mock=1&scenario=box-host-mixed",
        );
        dispatchEvent(new PopStateEvent("popstate"));
      }),
  ],
] as const)
  test(`leaving the view by ${how} stops the download`, async ({ page }) => {
    const served = await serve(page);
    served.answers.push(held().until);
    await named(page);
    await link(page).click();
    await expect.poll(() => served.asked.length).toBe(1);
    expect(served.stopped).toEqual([]);
    await leave(page);
    await expect.poll(() => served.stopped).toEqual(served.asked);
  });

test("a file gone since its answer is said to be gone", async ({ page }) => {
  const served = await serve(page);
  served.answers.push(404);
  await named(page);
  await link(page).click();
  await expect(view(page)).toContainText(
    "There's no file here now: ~/website/src/main.go",
  );
  await expect(
    view(page).getByRole("link", { name: "Download file" }),
  ).toHaveCount(0);
});

test("a file grown past what's shown is offered as a download", async ({
  page,
}) => {
  const served = await serve(page);
  served.answers.push(413);
  await named(page);
  await link(page).click();
  await expect(view(page)).toContainText("Over 1 MiB, not shown here.");
  await expect(view(page).locator(".viewer-details")).toContainText(
    "Over 1 MiB · modified",
  );
  await expect(
    view(page).getByRole("link", { name: "Download", exact: true }),
  ).toBeVisible();
});

test("an address that has run out is asked for afresh, once", async ({
  page,
}) => {
  const served = await serve(page);
  served.answers.push(403);
  await named(page);
  await link(page).click();
  await expect(marked(page)).toBeVisible();
  expect(served.asked).toHaveLength(2);
  expect(await opens(page)).toBe(2);
  await view(page).getByRole("button", { name: "Close file" }).click();

  served.answers.push(403, 403);
  await link(page).click();
  await expect(view(page)).toContainText("The file couldn't be loaded.");
  expect(served.asked).toHaveLength(4);
  await again(page).click();
  await expect(marked(page)).toBeVisible();
  expect(served.asked).toHaveLength(5);
});

test("a busy hub is asked again, a few times", async ({ page }) => {
  await page.clock.install();
  const served = await serve(page);
  served.answers.push(503);
  await named(page);
  await link(page).click();
  await expect.poll(() => served.asked.length).toBe(1);
  await expect(loading(page)).toBeVisible();
  await page.clock.runFor(2_500);
  await expect(marked(page)).toBeVisible();
  expect(served.asked).toHaveLength(2);
  await view(page).getByRole("button", { name: "Close file" }).click();

  served.answers.push(503, 503, 503, 503);
  await link(page).click();
  for (let asked = 3; asked <= 6; asked++) {
    await expect.poll(() => served.asked.length).toBe(asked);
    await page.clock.runFor(2_500);
  }
  await expect(view(page)).toContainText("The file couldn't be loaded.");
  await page.clock.runFor(30_000);
  expect(served.asked).toHaveLength(6);
});

test("leaving while the hub is busy asks no more", async ({ page }) => {
  await page.clock.install();
  const served = await serve(page);
  served.answers.push(503);
  await named(page);
  await link(page).click();
  await expect.poll(() => served.asked.length).toBe(1);
  await view(page).getByRole("button", { name: "Close file" }).click();
  await page.clock.runFor(30_000);
  expect(served.asked).toHaveLength(1);
  expect(await opens(page)).toBe(1);
});

test("a download cut off with the connection is made again when it's back", async ({
  page,
}) => {
  const served = await serve(page);
  served.answers.push("lost");
  await named(page);
  await link(page).click();
  await expect(view(page)).toContainText("The file couldn't be loaded.");
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect(view(page)).toContainText(
    "noclip isn't connected. The file opens when it's back.",
  );
  await page.evaluate(() => window.__mockHub!.online(true));
  await expect(marked(page)).toBeVisible();
  expect(served.asked).toHaveLength(2);
});
