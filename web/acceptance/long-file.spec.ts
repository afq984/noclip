import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// Comments in a file of more lines than are shown of one (api.md, "Comments on lines"). Apart
// from line-comments.spec.ts for the trace: a picture of 60,000 elements at every step took half
// of each test's time, which under load was more than it has. The trace's steps are still kept.
test.use({
  trace: { mode: "retain-on-failure", snapshots: false },
  viewport: { width: 1106, height: 723 },
});

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";

const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const number = (page: Page, line: number) =>
  view(page).locator(`#L${line} .file-line-number`);
/** The words of the comments that wait. */
const added = (page: Page) => view(page).locator(".comment-added span");
const transcript = (page: Page) => page.getByTestId("transcript");

/** Gives the hub a file of 20,100 lines, and follows a link to one of the last. */
async function far(
  page: Page,
  name: string,
  at: number,
  line: (i: number) => string,
) {
  const path = `/home/wh/website/${name}`;
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("composer-input")).toBeVisible();
  await page.evaluate(
    ({ path, name, at, body }) => {
      const hub = window.__mockHub!;
      hub.setFile(
        path,
        { kind: "text", size: body.length, modified: 1, data: btoa(body) },
        "/v1/file?t=one",
      );
      hub.appendEvents("box:host", "claude/a-2-idle", [
        {
          id: "900:0",
          kind: "text",
          text: `See [far down](${name}:${at}).`,
          links: [{ target: `${name}:${at}`, path, line: at }],
          ts: "2026-11-07T12:00:00Z",
        },
      ]);
    },
    {
      path,
      name,
      at,
      body: Array.from({ length: 20_100 }, (_, i) => line(i)).join("\n") + "\n",
    },
  );
  await transcript(page).getByRole("link", { name: "far down" }).click();
}

/** Comments on a line, closes the file, and opens the comment from the chip's list. */
async function commentAndReturn(page: Page, line: number) {
  await number(page, line).click();
  const field = view(page).getByRole("textbox", { name: /^Comment on/ });
  await field.fill("down here");
  await field.press("Enter");
  await expect(field).toHaveCount(0);
  await view(page).getByRole("button", { name: "Close file" }).click();
  await page.getByTestId("comment-chip").click();
  await page
    .getByRole("dialog", { name: "Comments" })
    .getByText("down here")
    .click();
}

test("a comment past what's shown of a very long file opens with its lines", async ({
  page,
}) => {
  await far(page, "serve.go", 20_090, (i) => `line ${i + 1}`);
  await commentAndReturn(page, 20_090);
  await expect(added(page)).toBeInViewport();
  await expect(view(page).locator("#L20090")).toBeInViewport();
});

// A link to a line shows a Markdown file's source, where the comment is made. Opened from its
// comment the file shows as a page, and the part with those lines.
test("a comment far down a very long Markdown file opens with its part", async ({
  page,
}) => {
  await far(page, "notes.md", 20_091, (i) => (i % 2 ? "" : `para ${i + 1}`));
  await commentAndReturn(page, 20_091);
  await expect(
    view(page)
      .locator('[data-from="20091"]')
      .locator("xpath=following-sibling::*[1]")
      .locator("span"),
  ).toHaveText("down here");
  await expect(added(page)).toBeInViewport();
});
