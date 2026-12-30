import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// At a desk a file stands beside the conversation it was opened from, which stays usable
// (tasks/changes.md, "At a desk it opens beside the conversation").
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const path = "/home/jo/website/serve.go";
const code = Array.from({ length: 30 }, (_, i) => `line ${i + 1}`);

const transcript = (page: Page) => page.getByTestId("transcript");
const conversation = (page: Page) => page.getByTestId("conversation");
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const list = (page: Page) => page.locator("hub-agents");
const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const chip = (page: Page) => page.getByTestId("comment-chip");
const back = (page: Page) => page.getByTestId("back-agents");
const link = (page: Page) =>
  transcript(page).getByRole("link", { name: "serve.go" });
const row = (page: Page, line: number) => view(page).locator(`#L${line}`);
const writing = (page: Page) =>
  view(page).getByRole("textbox", { name: /^Comment on/ });
const said = (page: Page) => transcript(page).locator("hub-event .msg-user");
const places = async (page: Page) => ({
  conversation: (await conversation(page).boundingBox())!,
  file: (await view(page).boundingBox())!,
});

const linked: TranscriptEvent = {
  id: "900:0",
  kind: "text",
  text: "It's in [serve.go](serve.go).",
  links: [{ target: "serve.go", path }],
  ts: "2026-11-07T12:00:00Z",
};
const give = (page: Page) =>
  page.evaluate(
    ({ path, body }) =>
      window.__mockHub!.setFile(
        path,
        { kind: "text", size: body.length, modified: 1, data: btoa(body) },
        "/v1/file?t=one",
      ),
    { path, body: code.join("\n") + "\n" },
  );
async function open(page: Page) {
  await page.goto(idle);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
  await give(page);
  await page.evaluate(
    (event) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
    linked,
  );
}
async function file(page: Page) {
  await link(page).click();
  await expect(row(page, 1)).toBeVisible();
}
/** A comment whose field is still open. */
async function half(page: Page, text: string) {
  await row(page, 3).locator(".file-line-number").click();
  await writing(page).fill(text);
}

test.describe("at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("a file opens beside the conversation, where a message can be written and sent", async ({
    page,
  }) => {
    await open(page);
    await expect(list(page)).toBeVisible();
    await expect(back(page)).toBeHidden();
    await file(page);
    await expect(list(page)).toBeHidden();
    const at = await places(page);
    expect([at.conversation.x, at.conversation.width]).toEqual([0, 400]);
    expect([at.file.x, at.file.width]).toEqual([400, 706]);
    await expect(conversation(page)).not.toHaveAttribute("inert", "");
    // With the margin of its own width, not of the window's.
    expect((await link(page).locator("..").boundingBox())!.x).toBeLessThan(24);
    await field(page).click();
    await field(page).fill("Beside it");
    await field(page).press("Enter");
    await expect(said(page).getByText("Beside it")).toBeVisible();
    await expect(view(page)).toBeVisible();
    await view(page).getByRole("button", { name: "Close file" }).click();
    await expect(view(page)).toHaveCount(0);
    await expect(list(page)).toBeVisible();
    await expect(back(page)).toBeHidden();
    await expect(link(page)).toBeFocused();
    expect((await conversation(page).boundingBox())!.width).toBe(818);
  });

  test("the link that was pressed stays where it is as the text wraps anew", async ({
    page,
  }) => {
    await open(page);
    // The link between long paragraphs, which take more lines in a narrow conversation.
    const long = "Long enough to wrap onto one more line when narrow. ".repeat(
      4,
    );
    const events = Array.from({ length: 30 }, (_, i) => ({
      id: `${901 + i}:0` as const,
      kind: "text" as const,
      text: i === 15 ? "See [the other](serve.go)." : long,
      ...(i === 15 ? { links: [{ target: "serve.go", path }] } : {}),
      ts: "2026-11-07T12:00:00Z",
    }));
    await page.evaluate(
      (events) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", events),
      events,
    );
    const other = transcript(page).getByRole("link", { name: "the other" });
    const y = async () => (await other.boundingBox())!.y;
    await expect(transcript(page)).toContainText("Long enough");
    await expect(async () => {
      await other.evaluate((el) => el.scrollIntoView({ block: "center" }));
      await expect(other).toBeInViewport();
    }).toPass();
    const at = await y();
    await other.click();
    await expect(row(page, 1)).toBeVisible();
    expect(Math.abs((await y()) - at)).toBeLessThan(2);
    await view(page).getByRole("button", { name: "Close file" }).click();
    await expect(view(page)).toHaveCount(0);
    expect(Math.abs((await y()) - at)).toBeLessThan(2);
  });

  test("a link pressed while writing leaves the cursor in the field", async ({
    page,
  }) => {
    await open(page);
    await field(page).click();
    await field(page).fill("see ");
    await file(page);
    await expect(field(page)).toBeFocused();
    await page.keyboard.type("this");
    await expect(field(page)).toHaveValue("see this");
  });

  test("Escape in the message field closes the file, and the cursor stays", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await field(page).click();
    await field(page).fill("half");
    await field(page).press("Escape");
    await expect(view(page)).toHaveCount(0);
    await expect(field(page)).toBeFocused();
    await expect(field(page)).toHaveValue("half");
  });

  test("Escape closes the command menu before the file", async ({ page }) => {
    await open(page);
    await file(page);
    await field(page).click();
    await field(page).fill("/");
    const menu = page.getByRole("listbox", { name: "Commands" });
    await expect(menu).toBeVisible();
    await field(page).press("Escape");
    await expect(menu).toHaveCount(0);
    await expect(view(page)).toBeVisible();
    await field(page).press("Escape");
    await expect(view(page)).toHaveCount(0);
  });

  test("an Escape that's held, or an input method's, doesn't close the file", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await field(page).click();
    await field(page).fill("/");
    const menu = page.getByRole("listbox", { name: "Commands" });
    await expect(menu).toBeVisible();
    await page.keyboard.down("Escape");
    await expect(menu).toHaveCount(0);
    await page.keyboard.down("Escape");
    await page.keyboard.up("Escape");
    await field(page).dispatchEvent("keydown", {
      key: "Escape",
      isComposing: true,
      bubbles: true,
    });
    await expect(view(page)).toBeVisible();
  });

  test("Escape on a prompt's card beside the file collapses the card first", async ({
    page,
  }) => {
    await page.goto("/a/local/claude?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await give(page);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("local", "claude/fixture", [event]),
      linked,
    );
    await file(page);
    await page.evaluate(() =>
      window.__mockHub!.setStatus("local", "claude", "blocked"),
    );
    const card = page.locator("hub-ask .ask");
    const head = card.locator(".ask-head");
    await expect(head).toHaveAttribute("aria-expanded", "true");
    await head.focus();
    await head.press("Escape");
    await expect(head).toHaveAttribute("aria-expanded", "false");
    await expect(view(page)).toBeVisible();
  });

  for (const [where, focused] of [
    ["on ⋯", (page: Page) => page.getByRole("button", { name: "More" })],
    ["in the field", field],
    [
      "in the sheet",
      (page: Page) =>
        page
          .getByRole("dialog", { name: "Conversation" })
          .getByRole("button")
          .first(),
    ],
  ] as const)
    test(`Escape with the focus ${where} closes the sheet of ⋯, and only it`, async ({
      page,
    }) => {
      await open(page);
      await file(page);
      await page.getByRole("button", { name: "More" }).click();
      const sheet = page.getByRole("dialog", { name: "Conversation" });
      await expect(sheet).toBeVisible();
      await focused(page).focus();
      await page.keyboard.press("Escape");
      await expect(sheet).toHaveCount(0);
      await expect(view(page)).toBeVisible();
    });

  test("a picture opened over the file closes first", async ({ page }) => {
    await open(page);
    await file(page);
    await transcript(page).evaluate((from) =>
      from.dispatchEvent(
        new CustomEvent("attachment-media", {
          bubbles: true,
          detail: {
            images: [{ name: "a.png", bytes: 1, url: "data:image/png," }],
            from: "the agent",
            at: 0,
            index: 0,
          },
        }),
      ),
    );
    const picture = page.getByRole("dialog", { name: "Image viewer" });
    await expect(picture).toBeVisible();
    // With the focus nowhere, as after a press on the picture's ground.
    await page.evaluate(() => (document.activeElement as HTMLElement).blur());
    await page.keyboard.press("Escape");
    await expect(view(page)).toBeVisible();
    await picture.getByRole("button", { name: "Close viewer" }).press("Escape");
    await expect(picture).toHaveCount(0);
    await expect(view(page)).toBeVisible();
  });

  test("‹ says how many agents wait, and closes the file", async ({ page }) => {
    await open(page);
    const heading = await list(page)
      .getByRole("heading", { name: /^Needs you/ })
      .innerText();
    const waiting = /\d+/.exec(heading)![0];
    await file(page);
    await expect(back(page)).toHaveText(waiting);
    await expect(back(page)).toHaveAccessibleName(
      `Back to Agents, ${waiting} other agents need you`,
    );
    // The number stays clear of the button's edge, where the focus is drawn.
    const button = (await back(page).boundingBox())!,
      number = (await back(page).locator(".back-count").boundingBox())!;
    expect(
      button.x + button.width - number.x - number.width,
    ).toBeGreaterThanOrEqual(4);
    await back(page).click();
    await expect(view(page)).toHaveCount(0);
    await expect(page).toHaveURL(/a-2-idle/);
    await expect(list(page)).toBeVisible();
    await expect(back(page)).toBeHidden();
    await expect(link(page)).toBeFocused();
  });

  test("‹'s number leaves out the agent on screen, whose question is in sight", async ({
    page,
  }) => {
    await page.goto("/a/local/claude?mock=1");
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await give(page);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("local", "claude/fixture", [event]),
      linked,
    );
    await file(page);
    const before = await back(page).innerText();
    await page.evaluate(() =>
      window.__mockHub!.setStatus("local", "claude", "blocked"),
    );
    await expect(page.locator("hub-ask .ask")).toBeVisible();
    await expect(back(page)).toHaveText(before);
    await back(page).click();
    await expect(
      list(page).getByRole("heading", { name: /^Needs you/ }),
    ).toContainText(String(Number(before) + 1));
  });

  test("the app's keys work with a file beside the conversation", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await field(page).click();
    await page.keyboard.press("Alt+n");
    await expect(page).not.toHaveURL(/a-2-idle/);
    await expect(view(page)).toHaveCount(0);
  });

  test("in a window made narrow the file covers the conversation, and stands beside it again", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await expect(view(page)).toHaveAttribute("aria-modal", "false");
    await page.setViewportSize({ width: 800, height: 723 });
    await expect(conversation(page)).toHaveAttribute("inert", "");
    await expect(view(page)).toHaveAttribute("aria-modal", "true");
    expect((await view(page).boundingBox())!.width).toBe(800);
    await page.setViewportSize({ width: 1106, height: 723 });
    await expect(conversation(page)).not.toHaveAttribute("inert", "");
    expect((await view(page).boundingBox())!.x).toBe(400);
  });

  test("a comment still being written when it's sent is sent once, and its field goes", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await half(page, "Why here?");
    await expect(chip(page)).toContainText("1 comment");
    await send(page).click();
    await expect(said(page).locator(".comment-row")).toHaveText(
      "serve.go:3 Why here?",
    );
    await expect(writing(page)).toHaveCount(0);
    await expect(view(page).locator(".comment")).toHaveCount(0);
    // Closing the file kept it again.
    await view(page).getByRole("button", { name: "Close file" }).click();
    await expect(chip(page)).toHaveCount(0);
  });

  test("a comment deleted from the chip's list takes its open field with it", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await half(page, "Why here?");
    await chip(page).click();
    const sheet = page.getByRole("dialog", { name: "Comments" });
    await sheet
      .getByRole("button", { name: /^Delete/ })
      .first()
      .click();
    await expect(writing(page)).toHaveCount(0);
    await expect(sheet).toHaveCount(0);
    await view(page).getByRole("button", { name: "Close file" }).click();
    await expect(chip(page)).toHaveCount(0);
  });

  test("a subagent's × leaves its page, not only the file beside it", async ({
    page,
  }) => {
    await open(page);
    await page.evaluate(
      ({ events }) => {
        window.__mockHub!.setSubagent("claude/a-2-idle/a1", events, {
          type: "Explore",
          desc: "Check the links",
        });
        window.__mockHub!.boxScene("a-2-idle", {
          background: {
            agents: 1,
            tasks: [
              {
                id: "a1",
                kind: "agent",
                type: "Explore",
                description: "Check the links",
                startedAt: Date.now(),
              },
            ],
          },
        });
      },
      { events: [linked] },
    );
    await page
      .getByTestId("tasks")
      .getByRole("button", { name: /Check the links/ })
      .click();
    await expect(page).toHaveURL(/\/a1/);
    await file(page);
    await expect(conversation(page)).not.toHaveAttribute("inert", "");
    const before = Number(await back(page).innerText());
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-2-idle", { status: "blocked" }),
    );
    await expect(back(page)).toHaveText(String(before + 1));
    // Escape closes the file first.
    await page.keyboard.press("Escape");
    await expect(view(page)).toHaveCount(0);
    await expect(page).toHaveURL(/\/a1/);
    await file(page);
    await conversation(page).locator("header .page-close").click();
    await expect(page).toHaveURL(/\/a\/box:host\/a-2-idle/);
    await expect(view(page)).toHaveCount(0);
    // It's the entry it was opened over, not a new one.
    await page.goBack();
    await expect(page).not.toHaveURL(/\/a1/);
  });
});

test.describe("the connection's sheet beside a file", () => {
  test.use({ viewport: { width: 1400, height: 800 } });

  test("Escape with the focus on what opened it closes only the sheet", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await page.evaluate(() => window.__mockHub!.online(false));
    const health = page.locator(".desktop-agents button.health");
    await health.click();
    const sheet = page.getByRole("dialog", { name: "Connection details" });
    await expect(sheet).toBeVisible();
    await health.focus();
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
    await expect(view(page)).toBeVisible();
  });
});

test.describe("on a tablet as wide as a desk", () => {
  test.use({
    viewport: { width: 1106, height: 723 },
    hasTouch: true,
    isMobile: true,
  });

  test("Write message goes to the field beside the file, which stays", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    const bar = page.getByTestId("comment-bar");
    await row(page, 3).tap();
    await bar.getByRole("button", { name: "Comment" }).tap();
    await writing(page).fill("Why here?");
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    await bar.getByRole("button", { name: "Write message" }).tap();
    await expect(field(page)).toBeFocused();
    await expect(view(page)).toBeVisible();
    // What opened the file still gets the focus back.
    await view(page).getByRole("button", { name: "Close file" }).click();
    await expect(link(page)).toBeFocused();
  });
});

test.describe("at a wide desk", () => {
  for (const [width, conversationWidth] of [
    [1400, 420],
    [1600, 452],
  ] as const)
    test(`at ${width} px the list, the conversation and the file stand side by side`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 800 });
      await open(page);
      await file(page);
      await expect(list(page)).toBeVisible();
      await expect(back(page)).toBeHidden();
      const at = await places(page);
      expect([at.conversation.x, at.conversation.width]).toEqual([
        288,
        conversationWidth,
      ]);
      expect([at.file.x, at.file.width]).toEqual([
        288 + conversationWidth,
        width - 288 - conversationWidth,
      ]);
    });
});
