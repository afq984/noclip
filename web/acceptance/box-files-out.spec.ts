import { expect, test, type Page } from "@playwright/test";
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

async function picture(page: Page, step: boolean) {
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
          text: "![Screen](shot.png)",
          boxLinks: [
            { target: "shot.png", path: shot, width: 600, height: 400 },
          ],
        },
      ];
  await page.route("**/v1/file?*", (route) =>
    route.fulfill({
      contentType: "image/png",
      body: Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
        "base64",
      ),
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
