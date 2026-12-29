import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";
import type { HubFileView } from "../lit/file-view.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

// Comments on lines of a host agent's file (api.md, "Comments on lines").
const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const path = "/home/wh/website/serve.go";
const code = Array.from({ length: 30 }, (_, i) =>
  i % 7 === 6 ? "}" : `line ${i + 1}`,
);

const transcript = (page: Page) => page.getByTestId("transcript");
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });
const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const hint = (page: Page) => page.locator("#composer-hint");
const chip = (page: Page) => page.getByTestId("comment-chip");
const pending = (page: Page) => page.getByTestId("pending-message");
const said = (page: Page) => transcript(page).locator("hub-event .msg-user");
const sheet = (page: Page) => page.getByRole("dialog", { name: "Comments" });
const row = (page: Page, line: number) => view(page).locator(`#L${line}`);
const number = (page: Page, line: number) =>
  row(page, line).locator(".file-line-number");
const writing = (page: Page) =>
  view(page).getByRole("textbox", { name: /^Comment on/ });
/** The words of the comments that wait, and what each says it's on. */
const added = (page: Page) => view(page).locator(".comment-added span");
const onWhat = (page: Page) => view(page).locator(".comment-added small");
const marked = (page: Page) => view(page).locator(".file-line[data-marked]");
const bar = (page: Page) => page.getByTestId("comment-bar");
const close = (page: Page) =>
  view(page).getByRole("button", { name: "Close file" }).click();

const give = (page: Page, lines = code, to = path) =>
  page.evaluate(
    ({ to, body }) =>
      window.__mockHub!.setFile(
        to,
        { kind: "text", size: body.length, modified: 1, data: btoa(body) },
        "/v1/file?t=one",
      ),
    { to, body: lines.join("\n") + "\n" },
  );
/** Reloads the page with the file open, which the new mock hub has before the app asks. */
async function reloadWithFile(page: Page, lines = code) {
  await page.addInitScript(
    ({ path, body }) => {
      let hub: Window["__mockHub"];
      Object.defineProperty(window, "__mockHub", {
        configurable: true,
        get: () => hub,
        set: (made: NonNullable<Window["__mockHub"]>) => {
          hub = made;
          const size = body.length;
          made.setFile(
            path,
            { kind: "text", size, modified: 1, data: btoa(body) },
            "/v1/file?t=one",
          );
        },
      });
    },
    { path, body: lines.join("\n") + "\n" },
  );
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const link: TranscriptEvent = {
  id: "900:0",
  kind: "text",
  text: "It's in [serve.go](serve.go).",
  links: [{ target: "serve.go", path }],
  ts: "2026-11-07T12:00:00Z",
};

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
  await give(page);
  await page.evaluate(
    (event) =>
      window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
    link,
  );
}
async function file(page: Page) {
  await transcript(page).getByRole("link", { name: "serve.go" }).click();
  await expect(row(page, 1)).toBeVisible();
}
/** Keeps the payload of each `box.send`. */
const record = (page: Page) =>
  page.evaluate(() => {
    const store = document.querySelector<HubFileView>("hub-file-view")!.model;
    const ask = store.askRequest.bind(store);
    const sent: unknown[] = [];
    Object.assign(window, { sent });
    store.askRequest = (message) => {
      if (message.t === "box.send") sent.push(message.payload);
      return ask(message);
    };
  });
const sent = (page: Page) =>
  page.evaluate(() => (window as unknown as { sent: unknown[] }).sent);
const offline = (page: Page, offline: boolean) =>
  page.evaluate((online) => window.__mockHub!.online(online), !offline);
const reconnect = async (page: Page) => {
  await offline(page, true);
  await offline(page, false);
};

test.describe("desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  /** Writes a comment on a line by its number. */
  async function comment(page: Page, line: number, text: string) {
    await number(page, line).click();
    await writing(page).fill(text);
    await writing(page).press("Enter");
    await expect(writing(page)).toHaveCount(0);
  }

  test("a comment waits below its line and as a chip, and goes with the next message", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    await file(page);
    await number(page, 3).click();
    await expect(writing(page)).toBeFocused();
    await expect(marked(page)).toHaveCount(1);
    await writing(page).fill("Why here?");
    await view(page).getByRole("button", { name: "Add comment" }).click();
    await expect(added(page)).toHaveText("Why here?");
    await expect(marked(page)).toHaveCount(0);
    await close(page);
    await expect(chip(page)).toContainText("1 comment");
    await expect(chip(page)).toContainText("serve.go");
    // Comments are enough to send.
    await expect(field(page)).toHaveValue("");
    await expect(send(page)).toBeEnabled();
    await send(page).click();
    await expect(said(page).getByText("Why here?")).toBeVisible();
    await expect(said(page).locator(".comment-row")).toHaveText(
      "serve.go:3 Why here?",
    );
    await expect(chip(page)).toHaveCount(0);
    expect(await sent(page)).toEqual([
      {
        text: "",
        comments: [
          {
            path,
            line: 3,
            lines: ["line 3"],
            seenAt: expect.any(Number),
            text: "Why here?",
          },
        ],
      },
    ]);
    // Sent, it's gone from the file.
    await file(page);
    await expect(added(page)).toHaveCount(0);
  });

  test("a command goes alone: comments and files wait, and the line says so", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    await page
      .locator('[data-testid="attach"] + input[type=file]')
      .setInputFiles({
        name: "notes.md",
        mimeType: "text/markdown",
        buffer: Buffer.from("# Notes\n"),
      });
    const files = page.getByTestId("file-chip");
    await expect(files).toContainText("8 B");
    await field(page).fill("/compact");
    await expect(hint(page)).toHaveText("1 file stays for your next message");
    await field(page).fill("");
    await file(page);
    await comment(page, 3, "Why here?");
    await close(page);
    await field(page).fill("/compact now");
    await expect(hint(page)).toHaveText(
      "Comments and files stay for your next message",
    );
    await page.getByRole("button", { name: "Remove notes.md" }).click();
    await expect(hint(page)).toHaveText(
      "1 comment stays for your next message",
    );
    // A file that can't be sent doesn't hold a command back.
    await page
      .locator('[data-testid="attach"] + input[type=file]')
      .setInputFiles({
        name: "a.zip",
        mimeType: "application/zip",
        buffer: Buffer.alloc(4),
      });
    await expect(files).toContainText("Can't send .zip files");
    await expect(hint(page)).toHaveText(
      "Comments and files stay for your next message",
    );
    await expect(send(page)).toBeEnabled();
    await page.getByRole("button", { name: "Remove a.zip" }).click();
    // A path, and a word that only begins like a command, are words to the agent.
    for (const words of ["/home/u/x.go is wrong here", "/clearly wrong"]) {
      await field(page).fill(words);
      await expect(hint(page).filter({ hasText: "next message" })).toHaveCount(
        0,
      );
    }
    await field(page).fill("/clear");
    await send(page).click();
    await expect(field(page)).toHaveValue("");
    await expect.poll(() => sent(page)).toEqual([{ text: "/clear" }]);
    await expect(chip(page)).toContainText("1 comment");
    await field(page).fill("/home/u/x.go is wrong here");
    await send(page).click();
    await expect(chip(page)).toHaveCount(0);
    // It goes once the hub has answered the command.
    await expect
      .poll(() => sent(page))
      .toMatchObject([
        { text: "/clear" },
        {
          text: "/home/u/x.go is wrong here",
          comments: [{ text: "Why here?" }],
        },
      ]);
  });

  test("what a /clear left waiting goes with the first message of the new conversation", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    await page
      .locator('[data-testid="attach"] + input[type=file]')
      .setInputFiles({
        name: "notes.md",
        mimeType: "text/markdown",
        buffer: Buffer.from("# Notes\n"),
      });
    const files = page.getByTestId("file-chip");
    await expect(files).toContainText("8 B");
    await file(page);
    await comment(page, 3, "Why here?");
    await close(page);
    await field(page).fill("/clear");
    await send(page).click();
    await expect(field(page)).toHaveValue("");
    await page.evaluate(() => window.__mockHub!.clear("a-2-idle"));
    await expect(transcript(page).getByTestId("cleared")).toBeVisible();
    await expect(chip(page)).toContainText("1 comment");
    await expect(files).toContainText("notes.md");
    expect(await sent(page)).toEqual([{ text: "/clear" }]);
    await field(page).fill("Look");
    await send(page).click();
    await expect(chip(page)).toHaveCount(0);
    await expect(files).toHaveCount(0);
    await expect.poll(() => sent(page)).toHaveLength(2);
    expect((await sent(page))[1]).toEqual({
      text: "Look",
      blocks: [expect.anything()],
      comments: [expect.objectContaining({ text: "Why here?" })],
    });
  });

  test("lines picked for a comment take over the mark of a linked line", async ({
    page,
  }) => {
    await open(page);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "901:0" as const,
        text: "See [line five](serve.go:5).",
        links: [{ target: "serve.go:5", path, line: 5 }],
      },
    );
    await transcript(page).getByRole("link", { name: "line five" }).click();
    // The bar at the number, and the line's own tint.
    const mark = () =>
      number(page, 5).evaluate((el) => getComputedStyle(el).boxShadow);
    const tint = (line: number) =>
      row(page, line).evaluate((el) => getComputedStyle(el).backgroundColor);
    await expect(row(page, 5)).toHaveClass(/selected/);
    expect(await mark()).not.toBe("none");
    const linked = await tint(5);
    expect(linked).not.toBe(await tint(4));
    await number(page, 8).click();
    await expect(writing(page)).toBeFocused();
    expect(await mark()).toBe("none");
    expect(await tint(8)).toBe(linked);
    expect(await tint(5)).not.toBe(linked);
    await page.keyboard.press("Escape");
    expect(await mark()).not.toBe("none");
  });

  test("a drag along the numbers takes several lines, and Shift+click moves the nearer end", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await number(page, 8).hover();
    await page.mouse.down();
    await number(page, 10).hover();
    await page.mouse.up();
    await expect(writing(page)).toBeFocused();
    await expect(writing(page)).toHaveAttribute(
      "aria-label",
      "Comment on lines 8–10",
    );
    await expect(marked(page)).toHaveCount(3);
    await writing(page).fill("These.");
    await number(page, 12).click({ modifiers: ["Shift"] });
    await expect(writing(page)).toHaveAttribute(
      "aria-label",
      "Comment on lines 8–12",
    );
    await number(page, 6).click({ modifiers: ["Shift"] });
    await expect(writing(page)).toHaveAttribute(
      "aria-label",
      "Comment on lines 6–12",
    );
    await expect(writing(page)).toHaveValue("These.");
    await writing(page).press("Enter");
    await expect(onWhat(page)).toHaveText("Lines 6–12");
  });

  test("Escape keeps what's written and closes the field, then the file; an empty one keeps nothing", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await number(page, 2).click();
    await page.keyboard.press("Escape");
    await expect(writing(page)).toHaveCount(0);
    await expect(added(page)).toHaveCount(0);
    await number(page, 2).click();
    await writing(page).fill("kept");
    await page.keyboard.press("Escape");
    await expect(added(page)).toHaveText("kept");
    await page.keyboard.press("Escape");
    await expect(view(page)).toHaveCount(0);
    await expect(chip(page)).toContainText("1 comment");
    // Closing the file with a field open keeps it too.
    await file(page);
    await number(page, 4).click();
    await writing(page).fill("also");
    await close(page);
    await expect(chip(page)).toContainText("2 comments");
    await file(page);
    await expect(added(page)).toHaveText(["kept", "also"]);
    await expect(writing(page)).toHaveCount(0);
    // A press edits one, and Delete lets it go.
    await added(page).filter({ hasText: "also" }).click();
    await expect(writing(page)).toHaveValue("also");
    await view(page).getByRole("button", { name: "Delete" }).click();
    await expect(added(page)).toHaveText("kept");
  });

  test("a new comment with nothing written is called off, not deleted", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await number(page, 4).click();
    const action = (name: string) =>
      view(page).getByRole("button", { name, exact: true });
    await expect(action("Cancel")).toBeVisible();
    await expect(action("Delete")).toHaveCount(0);
    await writing(page).fill("kept");
    await expect(action("Delete")).toBeVisible();
    // Still new while its field is up, whatever was in it meanwhile.
    await writing(page).fill(" ");
    await expect(action("Cancel")).toBeVisible();
    await writing(page).fill("kept");
    await view(page).getByRole("button", { name: "Add comment" }).click();
    // One that was added before is deleted, also when its words are gone.
    await added(page).click();
    await writing(page).fill("");
    await expect(action("Delete")).toBeVisible();
    await action("Delete").click();
    await expect(added(page)).toHaveCount(0);
  });

  test("a comment made from a subagent's page goes to its agent", async ({
    page,
  }) => {
    const sub = "/c/local/claude/a-6-working/a1?mock=1&scenario=box-host-mixed";
    await open(page, idle.replace("a-2-idle", "a-6-working"));
    await page.evaluate(
      (events) =>
        window.__mockHub!.setSubagent("claude/a-6-working/a1", events, {
          type: "Explore",
          desc: "Look",
        }),
      [
        {
          id: "1:0",
          kind: "text",
          text: "Read [it](serve.go).",
          links: [{ target: "serve.go", path }],
        } as TranscriptEvent,
      ],
    );
    await page.evaluate((url) => {
      history.pushState({}, "", url);
      dispatchEvent(new PopStateEvent("popstate"));
    }, sub);
    await transcript(page).getByRole("link", { name: "it" }).click();
    await comment(page, 3, "for its agent");
    await close(page);
    await page.locator(".page-close").click();
    await expect(chip(page)).toContainText("1 comment");
  });

  test("by keyboard the numbers are one stop: arrows move, Shift extends, Enter comments", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await expect(view(page).locator("[data-gutter][tabindex='0']")).toHaveCount(
      1,
    );
    await number(page, 1).focus();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Shift+ArrowDown");
    await expect(marked(page)).toHaveCount(2);
    await expect(number(page, 3)).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(writing(page)).toHaveAttribute(
      "aria-label",
      "Comment on lines 2–3",
    );
    await expect(writing(page)).toBeFocused();
  });

  test("after a comment, Shift+arrows mark from where they start", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await number(page, 1).focus();
    await page.keyboard.press("Shift+ArrowDown");
    await page.keyboard.press("Enter");
    await writing(page).fill("the first");
    await writing(page).press("Enter");
    await number(page, 5).focus();
    await page.keyboard.press("Shift+ArrowDown");
    await expect(marked(page)).toHaveCount(2);
  });

  test("a field that's open comes back after a reload, with what's in it", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await number(page, 5).click();
    await writing(page).fill("half a thou");
    await reloadWithFile(page);
    await expect(writing(page)).toHaveValue("half a thou");
    await expect(writing(page)).toBeFocused();
  });

  test("with a question open a comment waits, and isn't part of an answer", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await comment(page, 3, "not an answer");
    await close(page);
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-2-idle", {
        status: "blocked",
        questions: [
          {
            id: "q-new",
            kind: "ask",
            since: 0,
            parts: [{ question: "Which?", options: [{ label: "A" }] }],
          },
        ],
      }),
    );
    await expect(hint(page)).toHaveText(
      "With comments, it goes in once the question is answered",
    );
    await field(page).fill("and this");
    await send(page).click();
    await expect(pending(page)).toContainText("and this");
    await expect(pending(page)).toContainText("not an answer");
  });

  for (const [asked, kind] of [
    ["question", "ask"],
    ["plan", "plan"],
  ] as const)
    test(`a command doesn't answer an open ${asked}: it waits like a message`, async ({
      page,
    }) => {
      await open(page);
      await page.evaluate(
        (kind) =>
          window.__mockHub!.boxScene("a-2-idle", {
            status: "blocked",
            model: "opus",
            questions: [
              {
                id: "q-new",
                kind,
                since: 0,
                parts: [{ question: "Which?", options: [{ label: "A" }] }],
              },
            ],
          }),
        kind,
      );
      // Alone, /model opens the picker: nothing is said of how it would go.
      await field(page).fill("/model");
      await expect(
        hint(page).filter({ hasText: /Answers|Goes|Asks/ }),
      ).toHaveCount(0);
      await field(page).fill("/clear");
      await expect(hint(page)).toHaveText(
        `Goes in once the ${asked} is answered`,
      );
      await file(page);
      await comment(page, 3, "later");
      await close(page);
      await expect(hint(page)).toHaveText(
        "1 comment stays for your next message",
      );
      await send(page).click();
      await expect(pending(page)).toContainText("/clear");
      await expect(chip(page)).toContainText("1 comment");
      // It's posted once the device has saved it, which the row doesn't wait for.
      await expect
        .poll(() =>
          page.evaluate(() =>
            window.__mockHub!.inspect().sends.map((s) => ({
              kind: s.request.kind,
              ...s.request.payload,
            })),
          ),
        )
        .toEqual([{ kind: "text", text: "/clear" }]);
    });

  test("what can't be answered from here says so, also of a command", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await comment(page, 3, "later");
    await close(page);
    await page.evaluate(() =>
      window.__mockHub!.boxScene("a-2-idle", {
        status: "blocked",
        turn: "t-1",
        questions: [{ id: "q-new", since: 0, parts: [] }],
      }),
    );
    await field(page).fill("/clear");
    await expect(hint(page)).toHaveText("Waits until you press Stop");
  });

  test("without a connection a comment is written and held with the message", async ({
    page,
  }) => {
    await open(page);
    await record(page);
    await file(page);
    await offline(page, true);
    await comment(page, 3, "offline words");
    await close(page);
    await send(page).click();
    await expect(pending(page)).toContainText("serve.go:3 offline words");
    await expect(chip(page)).toHaveCount(0);
    await offline(page, false);
    await expect(said(page).locator(".comment-row")).toHaveText(
      "serve.go:3 offline words",
    );
  });

  test("a refused send keeps the comments, and Edit brings them back", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await comment(page, 3, "keep me");
    await close(page);
    // The hub stopped taking them, and the page hasn't heard.
    await page.evaluate(() => window.__mockHub!.offerComments(false));
    await field(page).fill("look");
    await send(page).click();
    await expect(pending(page)).toContainText("Not sent");
    await expect(pending(page)).toContainText("keep me");
    await pending(page).getByRole("button", { name: "Edit" }).click();
    await expect(field(page)).toHaveValue("look");
    await expect(chip(page)).toContainText("1 comment");
  });

  test("an app that ends before the message is saved keeps its comments", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await comment(page, 3, "not lost");
    await close(page);
    // The device never gets to the end of saving the message.
    await page.evaluate(() => {
      const { storage } =
        document.querySelector<HubFileView>("hub-file-view")!.model;
      const update = storage.update.bind(storage);
      storage.update = (key, change) =>
        key === "boxSends" ? new Promise(() => {}) : update(key, change);
    });
    await send(page).click();
    await expect(chip(page)).toHaveCount(0);
    await reloadWithFile(page);
    await expect(chip(page)).toContainText("1 comment");
  });

  test("more than a message takes can't be sent, and nothing is lost", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await comment(page, 3, "a long enough thought");
    await close(page);
    await page.evaluate(() =>
      window.__mockHub!.offerComments({ bytes: 20, count: 50 }),
    );
    await reconnect(page);
    await expect(hint(page)).toHaveText("Too many comments for one message");
    await expect(send(page)).toBeDisabled();
    await expect(chip(page)).toContainText("1 comment");
  });

  test("words across a mark that turns text are quoted with it named, and found once the file has changed", async ({
    page,
  }) => {
    await open(page);
    const written = (lines: string[]) =>
      page.evaluate(
        ({ to, text }) => {
          const bytes = new TextEncoder().encode(text);
          window.__mockHub!.setFile(to, {
            kind: "text",
            size: bytes.length,
            modified: 1,
            data: btoa(String.fromCharCode(...bytes)),
          });
        },
        { to: path, text: `${lines.join("\n")}\n` },
      );
    const words = "a\u202edcb";
    await written([`x = "${words}" # e`, "y = 1"]);
    await file(page);
    await code_(page, 1).evaluate((line) => {
      const walk = document.createTreeWalker(line, NodeFilter.SHOW_TEXT);
      const places: [Node, number][] = [];
      while (walk.nextNode())
        for (let i = 0; i < (walk.currentNode as Text).length; i++)
          places.push([walk.currentNode, i]);
      const range = document.createRange();
      range.setStart(...places[5]!);
      range.setEnd(places[9]![0], places[9]![1] + 1);
      getSelection()!.removeAllRanges();
      getSelection()!.addRange(range);
    });
    await page.mouse.up();
    await button(page).click();
    await writing(page).fill("backwards?");
    await writing(page).press("Enter");
    const named = "“a\\u202edcb”";
    await expect(onWhat(page)).toHaveText(`Line 1:6 ${named}`);
    await close(page);
    await chip(page).click();
    await expect(sheet(page).locator(".comment-row small")).toHaveText(
      `serve.go:1:6 · ${named}`,
    );
    await page.keyboard.press("Escape");

    await written(["something else", "y = 1"]);
    await file(page);
    await expect(view(page).locator(".comment-lost pre")).toContainText(words);
    await expect
      .poll(async () => [
        ...(await underlined(page)),
        ...(await underlined(page, "comment-words-stands")),
      ])
      .toEqual([words]);
  });

  test("words from a line of very many marks are sent as the file has them", async ({
    page,
  }) => {
    await open(page);
    const words = "a\u202edcb";
    await page.evaluate(
      ({ to, text }) => {
        const bytes = new TextEncoder().encode(text);
        window.__mockHub!.setFile(to, {
          kind: "text",
          size: bytes.length,
          modified: 1,
          data: btoa(String.fromCharCode(...bytes)),
        });
      },
      { to: path, text: `${words}${"\u200f".repeat(600)}\n` },
    );
    await file(page);
    await record(page);
    await code_(page, 1).evaluate((line) => {
      const walk = document.createTreeWalker(line, NodeFilter.SHOW_TEXT);
      const places: [Node, number][] = [];
      while (walk.nextNode() && places.length < 5)
        for (let i = 0; i < (walk.currentNode as Text).length; i++)
          places.push([walk.currentNode, i]);
      const range = document.createRange();
      range.setStart(...places[0]!);
      range.setEnd(places[4]![0], places[4]![1] + 1);
      getSelection()!.removeAllRanges();
      getSelection()!.addRange(range);
    });
    // The line shows signs, its marks being too many to name each.
    expect(await selectedNow(page)).toBe("a\ufffddcb");
    await page.mouse.up();
    await button(page).click();
    await writing(page).fill("backwards?");
    await writing(page).press("Enter");
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect(await sentComments(page)).toMatchObject([
      { selection: { text: words, from: 0, to: 5 } },
    ]);
  });

  test("a hub that takes no comments offers none", async ({ page }) => {
    await open(page);
    await page.evaluate(() => window.__mockHub!.offerComments(false));
    await reconnect(page);
    await file(page);
    await expect(view(page).locator("[data-gutter]")).toHaveCount(0);
    await number(page, 3).click();
    await expect(writing(page)).toHaveCount(0);
  });

  test("in a changed file a comment follows its lines, or says it couldn't", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await comment(page, 3, "moves");
    await comment(page, 9, "rewritten");
    // Line 7 is "}", which stands several times.
    await comment(page, 7, "twice");
    await close(page);
    const changed = ["new", "new", ...code];
    changed[10] = "other";
    await give(page, changed);
    await file(page);
    await expect(row(page, 5).locator("+ .comment span")).toHaveText("moves");
    const lost = view(page).locator(".comment-lost");
    await expect(lost).toHaveCount(2);
    await expect(lost.first()).toContainText(
      "The file has changed. Your comment was on these lines:",
    );
    await expect(lost.locator("pre")).toHaveText(["line 9", "}"]);
    await expect(lost.locator(".comment-added span")).toHaveText([
      "rewritten",
      "twice",
    ]);
    // A line goes to the one card that has its lines, none to a lost one.
    await expect(view(page).locator(".range-line")).toHaveCount(1);
    // The list and the message say where the card stands; a lost one keeps what it had.
    await close(page);
    await chip(page).click();
    await expect(sheet(page).locator(".comment-row")).toHaveText([
      "serve.go:5 moves",
      "serve.go:9 rewritten",
      "serve.go:7 twice",
    ]);
    await page.keyboard.press("Escape");
    await record(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect(await sent(page)).toMatchObject([
      { comments: [{ line: 5 }, { line: 9 }, { line: 7 }] },
    ]);
  });

  test("an open comment moves with its lines too", async ({ page }) => {
    await open(page);
    await file(page);
    await number(page, 3).click();
    await writing(page).fill("still writing");
    // Changed while the app was closed.
    await reloadWithFile(page, ["new", "new", ...code]);
    await expect(writing(page)).toHaveValue("still writing");
    await expect(writing(page)).toHaveAttribute(
      "aria-label",
      "Comment on line 5",
    );
    await close(page);
    await chip(page).click();
    await expect(sheet(page).locator(".comment-row")).toHaveText(
      "serve.go:5 still writing",
    );
  });

  test("the chip lists the comments, opens one at its lines, and deletes", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    for (const line of [25, 2, 3]) await comment(page, line, `on ${line}`);
    await close(page);
    await chip(page).click();
    await expect(sheet(page).locator(".comment-row")).toHaveText([
      "serve.go:25 on 25",
      "serve.go:2 on 2",
      "serve.go:3 on 3",
    ]);
    await sheet(page).getByText("on 25").click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(added(page).filter({ hasText: "on 25" })).toBeInViewport();
    await close(page);
    await chip(page).click();
    await sheet(page)
      .getByRole("button", {
        name: "Delete the comment on serve.go:2",
        exact: true,
      })
      .click();
    await expect(chip(page)).toContainText("2 comments");
    page.once("dialog", (dialog) => void dialog.dismiss());
    await sheet(page).getByRole("button", { name: "Delete all" }).click();
    await expect(chip(page)).toContainText("2 comments");
    page.once("dialog", (dialog) => void dialog.accept());
    await sheet(page).getByRole("button", { name: "Delete all" }).click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(chip(page)).toHaveCount(0);
  });
  test("a message's comments show three at first, and a press opens the file there", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    for (const line of [1, 2, 3, 4, 25])
      await comment(page, line, `on ${line}`);
    await close(page);
    await send(page).click();
    const rows = said(page).locator(".comment-row");
    await expect(rows).toHaveCount(3);
    await said(page).getByRole("button", { name: "2 more" }).click();
    await expect(rows).toHaveCount(5);
    await rows.last().click();
    await expect(row(page, 25)).toHaveClass(/selected/);
    await expect(row(page, 25)).toBeInViewport();
  });

  test("a comment starts where the code does, in the card's own frame, and the linked line's number goes quiet", async ({
    page,
  }) => {
    await open(page);
    // Four digits: the numbers' width is counted in the code's font.
    await give(
      page,
      Array.from({ length: 1200 }, (_, i) => `line ${i + 1}`),
    );
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "901:0" as const,
        text: "See [line five](serve.go:5).",
        links: [{ target: "serve.go:5", path, line: 5 }],
      },
    );
    await transcript(page).getByRole("link", { name: "line five" }).click();
    await number(page, 8).click();
    await expect(writing(page)).toBeFocused();
    const left = (of: ReturnType<Page["locator"]>) =>
      of.evaluate((el) => el.getBoundingClientRect().left);
    const code = await left(row(page, 8).locator(".file-line-text"));
    expect(
      Math.abs((await left(view(page).locator(".comment"))) - code),
    ).toBeLessThan(1);
    const colour = (line: number) =>
      number(page, line).evaluate((el) => getComputedStyle(el).color);
    expect(await colour(5)).toBe(await colour(4));
    // The card says that the cursor is in it, as the field has no frame of its own.
    const frame = () =>
      view(page)
        .locator(".comment--writing")
        .evaluate((el) => getComputedStyle(el).borderTopColor);
    const focused = await frame();
    await writing(page).evaluate((el) => (el as HTMLElement).blur());
    expect(await frame()).not.toBe(focused);
  });

  test("the rows of the comments' list are equally wide", async ({ page }) => {
    await open(page);
    await file(page);
    for (const line of [2, 3]) await comment(page, line, `on ${line}`);
    await close(page);
    await chip(page).click();
    const widths = await sheet(page)
      .locator(".comment-row")
      .evaluateAll((rows) => rows.map((row) => row.clientWidth));
    expect(widths).toHaveLength(2);
    expect(widths[0]).toBe(widths[1]);
  });
});

test.describe("phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("a phone doesn't zoom in on the field", async ({ page }) => {
    await open(page);
    await file(page);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    expect(
      await writing(page).evaluate((el) =>
        parseFloat(getComputedStyle(el).fontSize),
      ),
    ).toBeGreaterThanOrEqual(16);
  });

  test("after a comment the next tap marks its own line only", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    await writing(page).fill("one");
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    await row(page, 6).tap();
    await expect(bar(page)).toContainText("Line 6");
    await expect(marked(page)).toHaveCount(1);
  });

  test("a comment whose lines are gone stays within the screen", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    await writing(page).fill("rewritten");
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    await close(page);
    await give(page, ["other"]);
    await file(page);
    const card = view(page).locator(".comment-lost .comment");
    await expect(card).toBeVisible();
    const right = (of: ReturnType<Page["locator"]>) =>
      of.evaluate((el) => el.getBoundingClientRect().right);
    expect(await right(card)).toBe(
      await right(view(page).locator(".comment-lost pre")),
    );
  });

  test("a tap marks, a second takes the lines between, and the bar leads on", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await expect(bar(page)).toHaveText("Tap a line or select text to comment");
    await row(page, 3).tap();
    await expect(bar(page)).toContainText("Line 3");
    await expect(writing(page)).toHaveCount(0);
    await row(page, 6).tap();
    await expect(bar(page)).toContainText("Lines 3–6");
    await expect(marked(page)).toHaveCount(4);
    await row(page, 4).tap();
    await expect(marked(page)).toHaveCount(0);
    await row(page, 2).tap();
    await bar(page).getByRole("button", { name: "Unmark" }).tap();
    await expect(marked(page)).toHaveCount(0);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    await expect(writing(page)).toBeFocused();
    await writing(page).fill("one");
    // Enter is the keyboard's new line.
    await writing(page).press("Enter");
    await writing(page).pressSequentially("two");
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    await expect(added(page)).toHaveText("one\ntwo");
    await expect(bar(page)).toContainText("1 comment");
    await bar(page).getByRole("button", { name: "Write message" }).tap();
    await expect(view(page)).toHaveCount(0);
    await expect(field(page)).toBeFocused();
    await expect(chip(page)).toContainText("1 comment");
  });

  test("after a comment, the next tap marks its own line alone", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    await writing(page).fill("one");
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    await row(page, 9).tap();
    await expect(bar(page)).toContainText("Line 9");
    await expect(marked(page)).toHaveCount(1);
  });

  test("an open field comes back after a reload without the keyboard", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    await writing(page).fill("later");
    await reloadWithFile(page);
    await expect(writing(page)).toHaveValue("later");
    await expect(writing(page)).not.toBeFocused();
  });

  test("a comment shows its words and no other space, and all of them once sent", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await row(page, 3).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    const words = `one\n${"a long thought ".repeat(30)}end`;
    await writing(page).fill(words);
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    expect(await added(page).innerText()).toBe(words);
    await close(page);
    await send(page).tap();
    const sentRow = said(page).locator(".comment-row");
    await expect(sentRow).toBeVisible();
    expect(
      await sentRow.evaluate((row) => [
        row.scrollWidth <= row.clientWidth,
        row.clientHeight > 100,
      ]),
    ).toEqual([true, true]);
  });

  test("long lines wrap, further in than they began", async ({ page }) => {
    await open(page);
    await give(page, [`    ${"word ".repeat(40)}`, "short"]);
    await file(page);
    const height = (line: number) =>
      row(page, line)
        .boundingBox()
        .then((box) => box!.height);
    expect(await height(1)).toBeGreaterThan(2 * (await height(2)));
    expect(
      await view(page)
        .locator(".viewer-stage")
        .evaluate((stage) => stage.scrollWidth <= stage.clientWidth),
    ).toBe(true);
  });
});

const notes = "/home/wh/website/notes.md";
const prose = [
  "# Plan", // 1
  "",
  "The hub answers 400", // 3
  "when the path is empty.", // 4
  "",
  "- first point", // 6
  "- second point", // 7
  "  - nested point", // 8
  "",
  "| Name | Value |", // 10
  "| - | - |",
  "| a | 1 |", // 12
  "| b | 2 |", // 13
  "",
  "```go", // 15
  "func main() {}",
  "```", // 17
  "",
  "Read [the site](https://example.com) too.", // 19
];

test.describe("Markdown", () => {
  const part = (page: Page, line: number) =>
    view(page).locator(`[data-from="${line}"]`);
  const plus = (page: Page, line: number) =>
    part(page, line).locator("[data-gutter]");
  async function openNotes(page: Page) {
    await open(page);
    await give(page, prose, notes);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await transcript(page).getByRole("link", { name: "notes" }).click();
    await expect(view(page).locator(".prose")).toContainText("Plan");
  }
  /** What's drawn right after a part. */
  const under = (page: Page, line: number) =>
    part(page, line).locator("xpath=following-sibling::*[1]");

  test.describe("in a narrow window", () => {
    test.use({ viewport: { width: 900, height: 723 } });

    test("the plus stands clear of the words and on the screen, and a table's text in line with the rest", async ({
      page,
    }) => {
      await openNotes(page);
      const column = (await part(page, 3).locator("p").boundingBox())!.x;
      const words = await part(page, 12)
        .locator("td")
        .first()
        .evaluate(
          (cell) =>
            cell.getBoundingClientRect().left +
            parseFloat(getComputedStyle(cell).paddingLeft),
        );
      expect(Math.abs(words - column)).toBeLessThan(1);
      for (const line of [1, 3, 12, 15]) {
        await part(page, line).hover();
        const box = (await plus(page, line).boundingBox())!;
        expect(box.x + box.width).toBeLessThan(column);
        // What's at its left edge is the plus: nothing cuts it off.
        expect(
          await plus(page, line).evaluate((el) => {
            const at = el.getBoundingClientRect();
            return document.elementFromPoint(at.left + 1, at.top + 10) === el;
          }),
        ).toBe(true);
      }
    });
  });

  test.describe("desk", () => {
    test.use({ viewport: { width: 1106, height: 723 } });
    async function comment(page: Page, line: number, text: string) {
      await part(page, line).hover();
      await plus(page, line).click();
      await writing(page).fill(text);
      await writing(page).press("Enter");
      await expect(writing(page)).toHaveCount(0);
    }

    test("a paragraph is commented from its plus, and goes as its source lines", async ({
      page,
    }) => {
      await openNotes(page);
      await record(page);
      const shown = () =>
        plus(page, 3).evaluate((el) => getComputedStyle(el, "::after").content);
      // The pointer was left where the link was.
      await page.mouse.move(0, 0);
      expect(await shown()).toBe("none");
      await part(page, 3).hover();
      expect(await shown()).toBe('"+"');
      await plus(page, 3).click();
      await expect(writing(page)).toBeFocused();
      await expect(writing(page)).toHaveAttribute(
        "aria-label",
        "Comment on paragraph",
      );
      await expect(view(page).locator("[data-marked]")).toHaveCount(1);
      await writing(page).fill("say which");
      await writing(page).press("Enter");
      // Prose shows no line numbers, so nothing there names any.
      await expect(under(page, 3).locator("span")).toHaveText("say which");
      await expect(under(page, 3).locator("small")).toHaveText("Paragraph");
      await close(page);
      await chip(page).click();
      await expect(sheet(page)).toContainText("notes.md:3–4");
      await page.keyboard.press("Escape");
      await send(page).click();
      await expect.poll(() => sent(page)).toHaveLength(1);
      expect(await sent(page)).toMatchObject([
        {
          comments: [
            {
              path: notes,
              line: 3,
              endLine: 4,
              lines: ["The hub answers 400", "when the path is empty."],
              text: "say which",
            },
          ],
        },
      ]);
      // Pressed in the message, it opens the prose with those lines marked.
      await said(page)
        .getByRole("button", { name: /say which/ })
        .click();
      await expect(part(page, 3)).toHaveClass(/selected/);
      await expect(view(page).locator(".md-part--selected")).toHaveCount(1);
      await expect(view(page).locator(".file-line")).toHaveCount(0);
    });

    test("a drag over several parts is one comment, below the last", async ({
      page,
    }) => {
      await openNotes(page);
      await part(page, 3).hover();
      const from = (await plus(page, 3).boundingBox())!,
        to = (await part(page, 7).boundingBox())!;
      await page.mouse.move(from.x + 5, from.y + 5);
      await page.mouse.down();
      await page.mouse.move(to.x + 5, to.y + 5, { steps: 4 });
      await page.mouse.up();
      await expect(writing(page)).toHaveAttribute(
        "aria-label",
        "Comment on 3 parts",
      );
      await expect(view(page).locator("[data-marked]")).toHaveCount(3);
      await writing(page).fill("these");
      await writing(page).press("Enter");
      await expect(under(page, 7).locator("small")).toHaveText("3 parts");
      // Before what's nested under the last one.
      const top = async (at: ReturnType<typeof part>) =>
        (await at.boundingBox())!.y;
      expect(await top(added(page))).toBeLessThan(await top(part(page, 8)));
    });

    test("list items, table rows and code blocks take comments where they stand", async ({
      page,
    }) => {
      await openNotes(page);
      await comment(page, 8, "nested");
      await expect(under(page, 8).locator("span")).toHaveText("nested");
      await comment(page, 12, "row");
      await expect(under(page, 12).locator("span")).toHaveText("row");
      await comment(page, 15, "code");
      await expect(under(page, 15).locator("span")).toHaveText("code");
      await expect(added(page)).toHaveText(["nested", "row", "code"]);
      await close(page);
      await chip(page).click();
      for (const place of ["notes.md:8", "notes.md:12", "notes.md:15–17"])
        await expect(sheet(page)).toContainText(place);
      await sheet(page).getByRole("button", { name: /code/ }).first().click();
      await expect(added(page).filter({ hasText: "code" })).toBeInViewport();
    });

    test("in a changed file a comment follows its paragraph, or says it couldn't", async ({
      page,
    }) => {
      await openNotes(page);
      await comment(page, 3, "moves");
      await comment(page, 19, "gone");
      await close(page);
      await give(
        page,
        ["New.", "", ...prose.slice(0, -1), "Rewritten."],
        notes,
      );
      await transcript(page).getByRole("link", { name: "notes" }).click();
      await expect(under(page, 5).locator("span")).toHaveText("moves");
      await expect(view(page).locator(".comment-lost")).toContainText(
        "Read [the site](https://example.com) too.",
      );
      await expect(
        view(page).locator(".comment-lost .comment-added span"),
      ).toHaveText("gone");
      // The list says where the paragraph is now.
      await close(page);
      await chip(page).click();
      await expect(sheet(page)).toContainText("notes.md:5–6");
    });

    test("opened from the list in a changed file, a comment marks no part by its old numbers", async ({
      page,
    }) => {
      await openNotes(page);
      await comment(page, 7, "on the second");
      await close(page);
      const open = async (lines: string[]) => {
        await give(page, lines, notes);
        await chip(page).click();
        await sheet(page).getByText("on the second").click();
      };
      const selected = view(page).locator(".md-part--selected");
      await open(["New.", "", "More.", "", ...prose]);
      await expect(under(page, 11).locator("span")).toHaveText("on the second");
      await expect(selected).toHaveCount(0);
      await close(page);
      await open(prose.filter((line) => line !== "- second point"));
      await expect(view(page).locator(".comment-lost")).toContainText(
        "- second point",
      );
      await expect(selected).toHaveCount(0);
    });
  });

  test.describe("phone", () => {
    test.use({
      viewport: { width: 390, height: 844 },
      hasTouch: true,
      isMobile: true,
    });

    test("a comment on a row of a wide table stays in what shows of it", async ({
      page,
    }) => {
      await openNotes(page);
      await close(page);
      const cell = "several words for one cell";
      await give(
        page,
        [
          `| ${Array(5).fill("Name").join(" | ")} |`,
          `| ${Array(5).fill("-").join(" | ")} |`,
          `| ${Array(5).fill(cell).join(" | ")} |`,
        ],
        notes,
      );
      await transcript(page).getByRole("link", { name: "notes" }).click();
      await part(page, 3).tap({ position: { x: 40, y: 10 } });
      await bar(page).getByRole("button", { name: "Comment" }).tap();
      await writing(page).fill("a long thought ".repeat(8));
      await view(page).getByRole("button", { name: "Add comment" }).tap();
      const wrap = view(page).locator(".table-wrap");
      for (const scrolled of [0, 150]) {
        await wrap.evaluate((el, to) => (el.scrollLeft = to), scrolled);
        expect(await wrap.evaluate((el) => el.scrollLeft)).toBe(scrolled);
        await expect
          .poll(() =>
            wrap.evaluate((el) => {
              const seen = el.getBoundingClientRect(),
                card = el.querySelector(".comment")!.getBoundingClientRect();
              return card.left >= seen.left && card.right <= seen.right;
            }),
          )
          .toBe(true);
      }
    });

    test("a tap marks a part, the bar says which, and several are parts", async ({
      page,
    }) => {
      await openNotes(page);
      await expect(bar(page)).toHaveText(
        "Tap a paragraph or select text to comment",
      );
      for (const [line, what] of [
        [1, "Heading"],
        [3, "Paragraph"],
        [8, "List item"],
        [12, "Table row"],
        [15, "Code block"],
      ] as const) {
        await part(page, line).tap();
        await expect(bar(page)).toContainText(what);
        await bar(page).getByRole("button", { name: "Unmark" }).tap();
      }
      // A link in it still opens, and marks nothing.
      const site = view(page).getByRole("link", { name: "the site" });
      await site.evaluate((a) =>
        a.addEventListener("click", (event) => event.preventDefault()),
      );
      await site.tap();
      await expect(bar(page)).toHaveText(
        "Tap a paragraph or select text to comment",
      );
      await part(page, 3).tap();
      await part(page, 7).tap();
      await expect(bar(page)).toContainText("3 parts");
      await bar(page).getByRole("button", { name: "Comment" }).tap();
      await writing(page).fill("all of it");
      await view(page).getByRole("button", { name: "Add comment" }).tap();
      await expect(under(page, 7)).toContainText("3 parts");
      await expect(bar(page)).toContainText("1 comment");
    });
  });
});

// What a comment is on: a line at the left joins its lines to its card (range-lines.ts).
const ranged = (page: Page) => view(page).locator(".range-line");
const rangeLine = (page: Page, on: string) =>
  view(page).locator(`.range-line[data-on="${on}"]`);
const boxOf = async (at: ReturnType<typeof row>) => (await at.boundingBox())!;
/** Where the line on lines `on` begins and ends, against its first line and its card. */
async function joins(page: Page, first: number, last: number, text: string) {
  const line = await boxOf(rangeLine(page, `${first}-${last}`));
  const top = await boxOf(row(page, first));
  const card = view(page).locator(".comment", { hasText: text });
  const box = await boxOf(card);
  const label = await boxOf(card.locator("small"));
  expect(Math.abs(line.y - (top.y + 3))).toBeLessThan(1.5);
  expect(
    Math.abs(line.y + line.height - (label.y + label.height / 2)),
  ).toBeLessThan(2.5);
  expect(Math.abs(line.x + line.width - box.x)).toBeLessThan(1.5);
}
const codeAt = async (page: Page, line = 1) =>
  (await boxOf(row(page, line).locator(".file-line-text"))).x;
/** How far left of the code each line runs. */
async function lefts(page: Page, on: string[]) {
  const code = await codeAt(page);
  return Promise.all(
    on.map(async (lines) =>
      Math.round(code - (await boxOf(rangeLine(page, lines))).x),
    ),
  );
}
const thickness = (page: Page, on: string) =>
  rangeLine(page, on).evaluate((el) => getComputedStyle(el).borderLeftWidth);
const stands = (page: Page) => view(page).locator("[data-stands]");

test.describe("ranges at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  /** A comment on lines `from` to `to`, by their numbers. */
  async function add(page: Page, from: number, to: number, text: string) {
    await number(page, from).click();
    if (to !== from) await number(page, to).click({ modifiers: ["Shift"] });
    await writing(page).fill(text);
    await writing(page).press("Enter");
    await expect(writing(page)).toHaveCount(0);
  }

  test("a line joins a comment's lines to its card for as long as there is the comment", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    const before = await codeAt(page);
    await add(page, 3, 3, "one line");
    await add(page, 5, 8, "four lines");
    // The room for the lines was there before the first comment.
    expect(await codeAt(page)).toBe(before);
    await expect(onWhat(page)).toHaveText(["Line 3", "Lines 5–8"]);
    await expect(ranged(page)).toHaveCount(2);
    await joins(page, 3, 3, "one line");
    await joins(page, 5, 8, "four lines");
    expect(await lefts(page, ["3-3", "5-8"])).toEqual([6, 6]);
    // The **+** of a line lies beside them.
    await number(page, 6).hover();
    const plusEnds = await number(page, 6).evaluate((el) => {
      const after = getComputedStyle(el, "::after");
      return (
        el.getBoundingClientRect().right -
        parseFloat(after.right) +
        parseFloat(getComputedStyle(el).borderRightWidth)
      );
    });
    expect(before - plusEnds).toBeGreaterThanOrEqual(16);
    // It says what it's on while it's written too.
    await added(page).filter({ hasText: "four" }).click();
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Lines 5–8",
    );
    await view(page).getByRole("button", { name: "Delete" }).click();
    await expect(ranged(page)).toHaveCount(1);
  });

  test("lines that overlap run side by side, the later card's further left", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await add(page, 4, 17, "all of it");
    await add(page, 9, 13, "the middle");
    await add(page, 10, 11, "inside");
    await add(page, 20, 22, "apart");
    // Of two that end at the same line, the shorter one's card comes first.
    await add(page, 25, 27, "longer");
    await add(page, 26, 27, "shorter");
    await expect(added(page)).toHaveText([
      "inside",
      "the middle",
      "all of it",
      "apart",
      "shorter",
      "longer",
    ]);
    expect(
      await lefts(page, ["10-11", "9-13", "4-17", "20-22", "26-27", "25-27"]),
    ).toEqual([6, 11, 16, 6, 6, 11]);
    for (const [first, last, text] of [
      [4, 17, "all of it"],
      [9, 13, "the middle"],
      [10, 11, "inside"],
    ] as const)
      await joins(page, first, last, text);
    // A fourth beside each other shares the outermost.
    await add(page, 3, 18, "a fourth");
    expect(await lefts(page, ["4-17", "3-18"])).toEqual([16, 16]);
  });

  test("one comment stands out: the one being written, else under the pointer or with the focus", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await add(page, 3, 4, "first");
    await number(page, 8).click();
    await number(page, 10).click({ modifiers: ["Shift"] });
    await writing(page).fill("second");
    expect(await thickness(page, "8-10")).toBe("3px");
    expect(await thickness(page, "3-4")).not.toBe("3px");
    await expect(stands(page)).toHaveCount(3);
    // The line takes the place of the bar beside marked lines.
    await expect(number(page, 8)).toHaveCSS("box-shadow", "none");
    await added(page).filter({ hasText: "first" }).hover();
    expect(await thickness(page, "8-10")).toBe("3px");
    await writing(page).press("Enter");
    await page.mouse.move(0, 0);
    await expect(stands(page)).toHaveCount(0);
    await added(page).filter({ hasText: "first" }).hover();
    await expect(stands(page)).toHaveCount(2);
    expect(await thickness(page, "3-4")).toBe("3px");
    expect(await thickness(page, "8-10")).not.toBe("3px");
    await expect(row(page, 3)).not.toHaveCSS(
      "background-color",
      "rgba(0, 0, 0, 0)",
    );
    await page.mouse.move(0, 0);
    await expect(stands(page)).toHaveCount(0);
    // By keyboard.
    await view(page).getByRole("button", { name: "Close file" }).focus();
    await page.keyboard.press("Tab");
    for (let i = 0; i < 6; i++) {
      if (await added(page).first().evaluate(isFocused)) break;
      await page.keyboard.press("Tab");
    }
    await expect(stands(page)).toHaveCount(2);
    expect(await thickness(page, "3-4")).toBe("3px");
  });

  test("a line stays beside its numbers when the code scrolls", async ({
    page,
  }) => {
    await open(page);
    await give(page, ["x".repeat(400), ...code, ...code]);
    await file(page);
    await add(page, 3, 5, "stays");
    const before = await boxOf(ranged(page));
    await view(page)
      .locator(".viewer-stage")
      .evaluate((el) => el.scrollTo(600, 20));
    const after = await boxOf(ranged(page));
    expect(after.x).toBeCloseTo(before.x, 0);
    expect(after.y).toBeCloseTo(before.y - 20, 0);
  });

  test("lines follow a row that grows without the view drawing it", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await add(page, 5, 7, "below");
    await page.mouse.move(0, 0);
    // As a font that comes late, or anything else that the view isn't told of. By the frame
    // after it, the line is where the rows are.
    await row(page, 20).evaluate(async (el) => {
      el.style.minHeight = "80px";
      for (let frame = 0; frame < 2; frame++)
        await new Promise((next) => requestAnimationFrame(next));
    });
    const line = await boxOf(ranged(page));
    expect(Math.abs(line.y - (await boxOf(row(page, 5))).y - 3)).toBeLessThan(
      1.5,
    );
  });

  test("lines follow a text that wraps anew", async ({ page }) => {
    // Both widths are narrow ones: nothing but the text changes between them.
    await page.setViewportSize({ width: 880, height: 723 });
    await open(page);
    await give(page, ["a long line of words ".repeat(12), ...code]);
    await file(page);
    await add(page, 5, 7, "below the long one");
    const before = (await boxOf(row(page, 5))).y;
    await page.setViewportSize({ width: 390, height: 723 });
    expect((await boxOf(row(page, 5))).y).toBeGreaterThan(before);
    await expect
      .poll(async () =>
        Math.abs(
          (await boxOf(ranged(page))).y - (await boxOf(row(page, 5))).y - 3,
        ),
      )
      .toBeLessThan(1.5);
    await joins(page, 5, 7, "below the long one");
  });

  test("lines follow when a field above them takes its height", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await number(page, 3).click();
    await writing(page).fill("one");
    for (const word of ["two", "three", "four", "five"]) {
      await writing(page).press("Shift+Enter");
      await writing(page).pressSequentially(word);
    }
    await writing(page).press("Enter");
    await add(page, 8, 10, "below");
    // The field opens with one row, and then takes its five.
    await added(page).filter({ hasText: "five" }).click();
    await joins(page, 8, 10, "below");
  });
});

const isFocused = (element: Element) =>
  element.parentElement!.contains(document.activeElement);

test.describe("ranges in prose", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("a line runs left of the column, also to a card under a nested item", async ({
    page,
  }) => {
    await open(page);
    await give(page, prose, notes);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await transcript(page).getByRole("link", { name: "notes" }).click();
    const part = (line: number) => view(page).locator(`[data-from="${line}"]`);
    const column = (await boxOf(part(3).locator("p"))).x;
    for (const [line, text] of [
      [3, "say which"],
      [8, "nested"],
    ] as const) {
      await part(line).hover();
      await part(line).locator("[data-gutter]").click();
      await writing(page).fill(text);
      await writing(page).press("Enter");
    }
    await page.mouse.move(0, 0);
    await expect(onWhat(page)).toHaveText(["Paragraph", "List item"]);
    for (const [on, line, text] of [
      ["3-4", 3, "say which"],
      ["8-8", 8, "nested"],
    ] as const) {
      const drawn = await boxOf(rangeLine(page, on));
      const card = await boxOf(
        view(page).locator(".comment", { hasText: text }),
      );
      expect(Math.abs(column - drawn.x - 5.25)).toBeLessThan(1);
      expect(Math.abs(drawn.x + drawn.width - card.x)).toBeLessThan(1.5);
      expect(Math.abs(drawn.y - (await boxOf(part(line))).y - 3)).toBeLessThan(
        1.5,
      );
    }
    await added(page).filter({ hasText: "nested" }).hover();
    await expect(stands(page)).toHaveCount(1);
  });

  test("a comment's ground is the same under the pointer as while it's written", async ({
    page,
  }) => {
    await open(page);
    await give(
      page,
      prose.map((line) => line.replace("| a |", "| `a` |")),
      notes,
    );
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await transcript(page).getByRole("link", { name: "notes" }).click();
    const tableRow = view(page).locator('tr[data-from="12"]');
    // Its own ground, what lies left of it under the line, and that of code in its words.
    const ground = () =>
      tableRow.evaluate((row) => {
        const left = getComputedStyle(row.firstElementChild!, "::before");
        return {
          row: getComputedStyle(row).backgroundColor,
          left: left.content === "none" ? "none" : left.backgroundColor,
          reach: left.left,
          code: getComputedStyle(row.querySelector("code")!).backgroundColor,
        };
      });
    const plain = await ground();
    await tableRow.hover();
    await tableRow.locator("[data-gutter]").click();
    await writing(page).fill("a row");
    const written = await ground();
    expect(written.left).toBe(written.row);
    expect(written.code).not.toBe(written.row);
    await writing(page).press("Enter");
    await page.mouse.move(0, 0);
    await expect.poll(ground).toEqual(plain);
    await added(page).hover();
    await expect.poll(ground).toEqual(written);
  });
});

test.describe("ranges on a phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  async function add(page: Page, line: number, text: string) {
    await row(page, line).tap();
    await bar(page).getByRole("button", { name: "Comment" }).tap();
    await writing(page).fill(text);
    await view(page).getByRole("button", { name: "Add comment" }).tap();
    await expect(writing(page)).toHaveCount(0);
  }

  test("a comment that's opened stands out, and lines are right after a reload", async ({
    page,
  }) => {
    await open(page);
    await file(page);
    await add(page, 3, "one\ntwo\nthree\nfour\nfive");
    await add(page, 8, "below");
    await added(page).filter({ hasText: "five" }).tap();
    expect(await thickness(page, "3-3")).toBe("3px");
    expect(await thickness(page, "8-8")).not.toBe("3px");
    await expect(stands(page)).toHaveCount(1);
    // The field comes back with one row and takes its five, with nothing tapped or focused.
    await writing(page).fill("one\ntwo\nthree\nfour\nfive!");
    await reloadWithFile(page);
    await expect(writing(page)).toHaveValue("one\ntwo\nthree\nfour\nfive!");
    await expect(writing(page)).not.toBeFocused();
    await joins(page, 8, 8, "below");
  });
});

// A comment on selected text.
const words = [
  "package serve",
  "",
  "path = c.path + c.path",
  'if path == "" {',
  "\treturn errEmpty",
  "}",
  ...Array.from({ length: 20 }, (_, i) => `after ${i}`),
];
/** The point just after the left edge of the `n`th character of a row's text. */
const charAt = (at: ReturnType<typeof row>, n: number) =>
  at.evaluate((el, n) => {
    const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    let left = n;
    for (let node = walk.nextNode(); node; node = walk.nextNode()) {
      const data = node as Text;
      // Not the markup's own spaces and line breaks: in a line of a file, all of them are its own.
      if (!data.data.trim() && !el.closest(".file-line-text")) continue;
      if (left < data.length) {
        const range = document.createRange();
        range.setStart(data, left);
        range.setEnd(data, left + 1);
        const box = range.getBoundingClientRect();
        return { x: box.left + 1, y: box.top + box.height / 2 };
      }
      left -= data.length;
    }
    const range = document.createRange();
    range.selectNodeContents(el);
    const box = [...range.getClientRects()].at(-1)!;
    return { x: box.right + 2, y: box.top + box.height / 2 };
  }, n);
const code_ = (page: Page, line: number) =>
  row(page, line).locator(".file-line-text");
async function drag(
  page: Page,
  from: readonly [ReturnType<typeof row>, number],
  to: readonly [ReturnType<typeof row>, number],
) {
  const a = await charAt(...from),
    b = await charAt(...to);
  await page.mouse.move(a.x, a.y);
  await page.mouse.down();
  await page.mouse.move(b.x, b.y, { steps: 5 });
  await page.mouse.up();
}
const underlined = (page: Page, name = "comment-words") =>
  page.evaluate(
    (name) => [...(CSS.highlights.get(name) ?? [])].map((r) => r.toString()),
    name,
  );
const selectedNow = (page: Page) =>
  page.evaluate(() => getSelection()!.toString());
const button = (page: Page) => view(page).locator(".select-comment");
/** Once what a press leaves has been looked at. */
const settled = (page: Page) =>
  page.evaluate(() => new Promise((next) => setTimeout(next, 50)));
const sentComments = async (page: Page) =>
  ((await sent(page)) as { comments: unknown[] }[])[0]!.comments;

test.describe("selected text at a desk", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("a file's lines are coloured, and their words are selected and marked as plain ones are", async ({
    page,
  }) => {
    await open(page);
    await give(page, [
      "package serve",
      "/* Serves the site.",
      "   Read only: if asked. */",
      'func get() string { return "a b" }',
    ]);
    await file(page);
    // A comment over two lines has its colour on both, and nothing in it is a keyword.
    await expect(view(page).locator(".code-comment")).toHaveText([
      "/* Serves the site.",
      "   Read only: if asked. */",
    ]);
    await expect(row(page, 3).locator(".code-keyword")).toHaveCount(0);
    await expect(row(page, 4).locator(".code-string")).toHaveText('"a b"');
    await expect(code_(page, 4)).toHaveText(
      'func get() string { return "a b" }',
    );
    // From a keyword into a string: parts of three elements.
    await drag(page, [code_(page, 4), 20], [code_(page, 4), 29]);
    await button(page).click();
    await writing(page).fill("which?");
    await writing(page).press("Enter");
    await expect(onWhat(page)).toHaveText('Line 4:21 “return "a”');
    await page.mouse.move(0, 0);
    expect(await underlined(page)).toEqual(['return "a']);
    // A comment on another line draws the lines' block again, and the marked words are still
    // in the text that's there.
    await number(page, 1).click();
    await expect(writing(page)).toBeFocused();
    expect(await underlined(page)).toEqual(['return "a']);
  });

  async function openWords(page: Page) {
    await open(page);
    await give(page, words);
    await file(page);
  }
  async function write(page: Page, text: string) {
    await writing(page).fill(text);
    await writing(page).press("Enter");
    await expect(writing(page)).toHaveCount(0);
  }
  /** A comment on the second "c.path" of line 3. */
  async function second(page: Page, text: string) {
    await drag(page, [code_(page, 3), 16], [code_(page, 3), 22]);
    await button(page).click();
    await write(page, text);
  }

  test("selected words take a comment, which keeps them, underlines them and sends them", async ({
    page,
  }) => {
    await openWords(page);
    await record(page);
    await drag(page, [code_(page, 3), 16], [code_(page, 3), 22]);
    // Selecting does what it did: nothing is cleared.
    expect(await selectedNow(page)).toBe("c.path");
    const at = (await button(page).boundingBox())!;
    const line = (await row(page, 3).boundingBox())!;
    expect(at.y).toBeGreaterThanOrEqual(line.y + line.height + 5);
    expect(at.height).toBeCloseTo(32, 0);
    // A button like the others, which shows that it's under the pointer.
    await expect(button(page)).toHaveCSS("font-size", "14px");
    await expect(button(page)).toHaveCSS("background-image", "none");
    await button(page).hover();
    await expect(button(page)).not.toHaveCSS("background-image", "none");
    await button(page).click();
    await expect(writing(page)).toBeFocused();
    await expect(button(page)).toHaveCount(0);
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Line 3:17 “c.path”",
    );
    // The words stay marked while one writes, and only they. No dashes under the solid line.
    expect(await underlined(page, "comment-words-stands")).toEqual(["c.path"]);
    expect(await underlined(page)).toEqual([]);
    await expect(marked(page)).toHaveCount(0);
    await expect(row(page, 3)).toHaveAttribute("data-stands", "words");
    await expect(row(page, 3)).toHaveCSS(
      "background-color",
      "rgba(0, 0, 0, 0)",
    );
    await write(page, "Trim it first.");
    await page.mouse.move(0, 0);
    expect(await underlined(page)).toEqual(["c.path"]);
    expect(await underlined(page, "comment-words-stands")).toEqual([]);
    await expect(onWhat(page)).toHaveText("Line 3:17 “c.path”");
    await close(page);
    await chip(page).click();
    await expect(sheet(page).locator(".comment-row small")).toHaveText(
      "serve.go:3:17 · “c.path”",
    );
    await page.keyboard.press("Escape");
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect(await sentComments(page)).toMatchObject([
      {
        line: 3,
        lines: ["path = c.path + c.path"],
        selection: { from: 16, to: 22, text: "c.path", nth: 2, of: 2 },
        text: "Trim it first.",
      },
    ]);
    await expect(said(page).locator(".comment-row small")).toHaveText(
      "serve.go:3:17 · “c.path”",
    );
  });

  test("a double-click selects a word; all of a line is a comment on the line", async ({
    page,
  }) => {
    await openWords(page);
    const word = await charAt(code_(page, 5), 3);
    await page.mouse.dblclick(word.x, word.y);
    await button(page).click();
    await write(page, "a word");
    await expect(onWhat(page)).toHaveText("Line 5:2 “return”");
    await page.mouse.click(word.x, word.y, { clickCount: 3 });
    await button(page).click();
    await write(page, "the line");
    await expect(onWhat(page)).toHaveText(["Line 5:2 “return”", "Line 5"]);
    // Several whole lines, too.
    await drag(page, [code_(page, 3), 0], [code_(page, 4), 15]);
    await button(page).click();
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Lines 3–4",
    );
  });

  test("a selection over several lines, past a comment, is the file's text alone", async ({
    page,
  }) => {
    await openWords(page);
    await record(page);
    await number(page, 3).click();
    await write(page, "in between");
    await drag(page, [code_(page, 3), 7], [code_(page, 4), 7]);
    await button(page).click();
    await write(page, "both");
    await expect(onWhat(page).last()).toHaveText(
      "Lines 3:8–4:7 “c.path + c.path if path”",
    );
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect((await sentComments(page))[1]).toMatchObject({
      line: 3,
      endLine: 4,
      selection: { from: 7, to: 7, text: "c.path + c.path\nif path" },
    });
    // A selection that reaches only a line's start ends on the line before.
    await file(page);
    await drag(page, [code_(page, 7), 0], [code_(page, 8), 0]);
    await button(page).click();
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Line 7",
    );
  });

  test("a click elsewhere or Escape lets a selection go, and the file stays", async ({
    page,
  }) => {
    await openWords(page);
    await drag(page, [code_(page, 3), 7], [code_(page, 3), 13]);
    await expect(button(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(button(page)).toHaveCount(0);
    expect(await selectedNow(page)).toBe("");
    await expect(view(page)).toBeVisible();
    await drag(page, [code_(page, 3), 7], [code_(page, 3), 13]);
    await expect(button(page)).toBeVisible();
    // It's gone as soon as the mouse is down again, so that it's never in a drag's way.
    const elsewhere = await charAt(code_(page, 7), 2);
    await page.mouse.move(elsewhere.x, elsewhere.y);
    await page.mouse.down();
    await expect(button(page)).toHaveCount(0);
    await page.mouse.up();
    await expect(button(page)).toHaveCount(0);
    // Spaces at its ends don't count.
    await drag(page, [code_(page, 3), 6], [code_(page, 3), 14]);
    await button(page).click();
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Line 3:8 “c.path”",
    );
  });

  test("the button goes by the selection as it is when the keyboard changes it", async ({
    page,
  }) => {
    await openWords(page);
    await drag(page, [code_(page, 3), 7], [code_(page, 3), 11]);
    await expect(button(page)).toBeVisible();
    await page.keyboard.press("Shift+ArrowRight");
    await page.keyboard.press("Shift+ArrowRight");
    expect(await selectedNow(page)).toBe("c.path");
    await button(page).click();
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Line 3:8 “c.path”",
    );
    await page.keyboard.press("Escape");
    await drag(page, [code_(page, 3), 7], [code_(page, 3), 13]);
    await expect(button(page)).toBeVisible();
    // Whatever takes the selection away takes the button with it.
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await expect(button(page)).toHaveCount(0);
  });

  test("selected upwards, the button stands above the start, never under the pointer", async ({
    page,
  }) => {
    await open(page);
    await give(page, [...words, ...code, ...code]);
    await file(page);
    await drag(page, [code_(page, 15), 5], [code_(page, 14), 3]);
    const at = (await button(page).boundingBox())!;
    const top = (await row(page, 14).boundingBox())!.y;
    expect(at.y + at.height).toBeLessThanOrEqual(top);
    // It goes with its words.
    await view(page)
      .locator(".viewer-stage")
      .evaluate((el) => el.scrollTo(0, 40));
    await expect
      .poll(async () => (await button(page).boundingBox())!.y)
      .toBeCloseTo(at.y - 40, 0);
  });

  test("Shift+click with it open makes it a comment on lines", async ({
    page,
  }) => {
    await openWords(page);
    await drag(page, [code_(page, 3), 7], [code_(page, 3), 13]);
    await button(page).click();
    await writing(page).fill("more");
    await number(page, 3).click({ modifiers: ["Shift"] });
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Line 3",
    );
    expect(await underlined(page, "comment-words-stands")).toEqual([]);
    await expect(marked(page)).toHaveCount(1);
  });

  test("in a changed file the words follow their line, or stand in the old one above", async ({
    page,
  }) => {
    await openWords(page);
    await second(page, "kept");
    await close(page);
    await give(page, ["new first line", ...words]);
    await file(page);
    await expect(onWhat(page)).toHaveText("Line 4:17 “c.path”");
    expect(await underlined(page)).toEqual(["c.path"]);
    await close(page);
    await give(
      page,
      words.map((w) => (w.startsWith("path =") ? "path = other" : w)),
    );
    await file(page);
    await expect(view(page).locator(".comment-lost")).toBeVisible();
    // The old line has the text twice: which one isn't known from it.
    expect(await underlined(page)).toEqual([]);
    await drag(page, [code_(page, 5), 1], [code_(page, 5), 7]);
    await button(page).click();
    await write(page, "once");
    await close(page);
    await give(page, ["gone"]);
    await file(page);
    expect(await underlined(page)).toEqual(["return"]);
  });

  test("a hub that takes no selected text is offered none, and gets the words in the comment", async ({
    page,
  }) => {
    await openWords(page);
    await second(page, "Trim it first.");
    await close(page);
    await page.evaluate(() =>
      window.__mockHub!.offerComments({ bytes: 16384, count: 30 }),
    );
    await reconnect(page);
    await record(page);
    await file(page);
    await drag(page, [code_(page, 3), 7], [code_(page, 3), 13]);
    expect(await selectedNow(page)).toBe("c.path");
    await settled(page);
    await expect(button(page)).toHaveCount(0);
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    const [comment] = await sentComments(page);
    expect(comment).toMatchObject({ text: 'On "c.path": Trim it first.' });
    expect(comment).not.toHaveProperty("selection");
  });

  test("of a long selection the start and the end are kept, and it's underlined whole", async ({
    page,
  }) => {
    const long = `${"a".repeat(350)}${"b".repeat(350)}`;
    await open(page);
    // Narrow lines around it, so that it's the one to drag along.
    await page.setViewportSize({ width: 880, height: 723 });
    await give(page, [long, ...code]);
    await file(page);
    await record(page);
    await drag(page, [code_(page, 1), 1], [code_(page, 1), 699]);
    await button(page).click();
    await write(page, "shorter");
    await page.mouse.move(0, 0);
    await expect
      .poll(async () => (await underlined(page)).join("").length)
      .toBe(698);
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    const [comment] = (await sentComments(page)) as {
      selection: { text: string; from: number; to: number };
    }[];
    expect(comment!.selection).toEqual({
      from: 1,
      to: 699,
      text: `${"a".repeat(300)}…${"b".repeat(199)}`,
    });
  });

  test("what's selected in a comment's own field offers no other comment", async ({
    page,
  }) => {
    await openWords(page);
    await number(page, 3).click();
    await writing(page).fill("some words here");
    const box = (await writing(page).boundingBox())!;
    await page.mouse.dblclick(box.x + 10, box.y + box.height / 2);
    expect(await selectedNow(page)).not.toBe("");
    await settled(page);
    await expect(button(page)).toHaveCount(0);
  });
});

test.describe("selected text in prose", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  test("words across parts are kept as they're read, without markup, numbers or Copy", async ({
    page,
  }) => {
    await open(page);
    await give(
      page,
      [
        "A message **can** be [sent](https://example.com) here.",
        "",
        "- then a point",
        "",
        "```go",
        "func main() {}",
        "```",
      ],
      notes,
    );
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await record(page);
    await transcript(page).getByRole("link", { name: "notes" }).click();
    const part = (line: number) => view(page).locator(`[data-from="${line}"]`);
    await drag(page, [part(1).locator("p"), 10], [part(3), 4]);
    await button(page).click();
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "“can be sent here. then”",
    );
    expect(await underlined(page, "comment-words-stands")).toEqual([
      "can be sent here.",
      "then",
    ]);
    await writing(page).fill("reword");
    await writing(page).press("Enter");
    await drag(page, [part(3), 7], [part(5).locator("pre"), 4]);
    await button(page).click();
    await writing(page).fill("to code");
    await writing(page).press("Enter");
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect(await sentComments(page)).toMatchObject([
      {
        line: 1,
        endLine: 3,
        selection: {
          from: 10,
          to: 4,
          text: "can be sent here.\nthen",
          shown: true,
        },
      },
      {
        line: 3,
        endLine: 7,
        selection: { text: "point\nfunc", from: 7, to: 4, shown: true },
      },
    ]);
  });

  test("which of the same words it is counts in what's read", async ({
    page,
  }) => {
    await open(page);
    await give(page, ["**so** and *so* and [so](https://example.com)."], notes);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await record(page);
    await transcript(page).getByRole("link", { name: "notes" }).click();
    const part = view(page).locator('[data-from="1"] p');
    await drag(page, [part, 7], [part, 9]);
    await button(page).click();
    await writing(page).fill("the second");
    await writing(page).press("Enter");
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    expect(await sentComments(page)).toMatchObject([
      { selection: { from: 7, to: 9, text: "so", nth: 2, of: 3 } },
    ]);
  });

  test("words that read otherwise on the same lines get no underline", async ({
    page,
  }) => {
    const open_ = () =>
      transcript(page).getByRole("link", { name: "notes" }).click();
    await open(page);
    const text = "see [the docs][d] now and then";
    await give(page, [text, "", "[d]: https://example.com"], notes);
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await open_();
    const part = view(page).locator('[data-from="1"] p');
    await drag(page, [part, 13], [part, 16]);
    await button(page).click();
    await writing(page).fill("when");
    await writing(page).press("Enter");
    await page.mouse.move(0, 0);
    await expect.poll(() => underlined(page)).toEqual(["now"]);
    await close(page);
    // Without the link's address the same line reads as it's written.
    await give(page, [text], notes);
    await open_();
    await expect(added(page)).toHaveText("when");
    expect(await underlined(page)).toEqual([]);
    await expect(view(page).locator(".range-line")).toHaveCount(1);
  });
});

test.describe("the column in Markdown", () => {
  test.use({ viewport: { width: 1106, height: 723 } });

  const doc = [
    "see [api.md](api.md) here", // 1
    "",
    "all **so** *on* and `code` now", // 3
    "",
    "soft wrapped words go", // 5
    "on to the next line",
    "",
    "> quoted words here", // 8
    "",
    "- first",
    "  - nested item word", // 11
    "",
    "| name | what |",
    "| ---- | ---- |",
    "|one|thing|", // 15
    "",
    "- in a list:",
    "",
    "  ```go",
    "  x := value",
    "  ```",
    "",
    "🎉 then 𝒙 marks it", // 23
  ];
  /** Where `words` begin in line `n` of the file, or end, in code points. */
  const at = (n: number, words: string, end = false) => {
    const line = doc[n - 1]!;
    return [...line.slice(0, line.indexOf(words) + (end ? words.length : 0))]
      .length;
  };
  /** Selects from the first `from` in the part of line `n` to the end of the next `to`, as
   * a drag does. */
  const pick = async (page: Page, n: number, from: string, to = from) => {
    await view(page)
      .locator(`[data-from="${n}"]`)
      .last()
      .evaluate(
        (part, [from, to]) => {
          const texts: Text[] = [];
          const walk = document.createTreeWalker(
            part.closest(".prose")!,
            NodeFilter.SHOW_TEXT,
          );
          while (walk.nextNode()) texts.push(walk.currentNode as Text);
          const first = texts.findIndex(
            (t) => part.contains(t) && t.data.includes(from!),
          );
          const last = texts.findIndex(
            (t, i) => i >= first && t.data.includes(to!),
          );
          const range = document.createRange();
          range.setStart(texts[first]!, texts[first]!.data.indexOf(from!));
          range.setEnd(
            texts[last]!,
            texts[last]!.data.indexOf(to!) + to!.length,
          );
          part.scrollIntoView({ block: "center" });
          getSelection()!.removeAllRanges();
          getSelection()!.addRange(range);
          part.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        },
        [from, to],
      );
    await button(page).click();
  };

  test("a place in the source goes with words where it's certain, and names them", async ({
    page,
  }) => {
    await open(page);
    // With a byte order mark, which is no character of the first line.
    const body = Buffer.from("\uFEFF" + doc.join("\n") + "\n");
    await page.evaluate(
      ({ path, size, data }) =>
        window.__mockHub!.setFile(
          path,
          { kind: "text", size, modified: 1, data },
          "/v1/file?t=one",
        ),
      { path: notes, size: body.length, data: body.toString("base64") },
    );
    await page.evaluate(
      (event) =>
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [event]),
      {
        ...link,
        id: "902:0" as const,
        text: "The [notes](notes.md).",
        links: [{ target: "notes.md", path: notes }],
      },
    );
    await record(page);
    await transcript(page).getByRole("link", { name: "notes" }).click();

    /** The line, the words picked, and what's known of their place in the source. */
    const cases: [number, [string, string?], string, object | undefined][] = [
      // The link's address has its word too, so it could be either; so only where the words
      // begin is said where they end at it.
      [1, ["api.md"], "“api.md”", undefined],
      [1, ["see", "api.md"], "“see api.md”", { from: [0, at(1, "see")] }],
      [
        1,
        ["here"],
        "“here”",
        { from: [0, at(1, "here")], to: [0, at(1, "here", true)] },
      ],
      [
        3,
        ["so", "code"],
        "“so on and code”",
        { from: [0, at(3, "so")], to: [0, at(3, "code", true)] },
      ],
      [
        5,
        ["words", "on to"],
        "“words go on to”",
        { from: [0, at(5, "words")], to: [1, at(6, "on to", true)] },
      ],
      [
        8,
        ["words here"],
        "“words here”",
        { from: [0, at(8, "words")], to: [0, at(8, "here", true)] },
      ],
      // Over two parts, with the lines counted from the first one's.
      [
        8,
        ["quoted", "fir"],
        "“quoted words here fir”",
        { from: [0, at(8, "quoted")], to: [2, at(10, "fir", true)] },
      ],
      [
        11,
        ["item word"],
        "“item word”",
        { from: [0, at(11, "item")], to: [0, at(11, "word", true)] },
      ],
      [
        15,
        ["thing"],
        "“thing”",
        { from: [0, at(15, "thing")], to: [0, at(15, "thing", true)] },
      ],
      [
        19,
        ["value"],
        "“value”",
        { from: [1, at(20, "value")], to: [1, at(20, "value", true)] },
      ],
      [
        23,
        ["marks it"],
        "“marks it”",
        { from: [0, at(23, "marks")], to: [0, at(23, "it", true)] },
      ],
    ];
    for (const [n, [from, to], words] of cases) {
      await pick(page, n, from, to);
      // No line numbers are on screen here, so none in the box.
      await expect(view(page).locator(".comment--writing small")).toHaveText(
        words,
      );
      await writing(page).fill(`on ${n}`);
      await writing(page).press("Enter");
      await expect(writing(page)).toHaveCount(0);
    }
    await close(page);
    await send(page).click();
    await expect.poll(() => sent(page)).toHaveLength(1);
    const comments = (await sentComments(page)) as {
      line: number;
      selection: { source?: object; shown?: boolean };
    }[];
    expect(comments.map((c) => [c.line, c.selection.source])).toEqual(
      cases.map(([n, , , source]) => [n, source]),
    );
    expect(comments.every((c) => c.selection.shown)).toBe(true);
    await said(page).getByRole("button", { name: /more/ }).click();
    await expect(said(page).locator(".comment-row small")).toHaveText([
      "notes.md:1 · “api.md”",
      "notes.md:1:1 · “see api.md”",
      "notes.md:1:22 · “here”",
      "notes.md:3:7 · “so on and code”",
      "notes.md:5:14–6:5 · “words go on to”",
      "notes.md:8:10 · “words here”",
      "notes.md:8:3–10:5 · “quoted words here fir”",
      "notes.md:11:12 · “item word”",
      "notes.md:15:6 · “thing”",
      "notes.md:20:8 · “value”",
      "notes.md:23:10 · “marks it”",
    ]);
  });
});

test.describe("selected text on a phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  /** As the system's handles do, which a test can't drag. */
  const select = (page: Page, line: number, from: number, to: number) =>
    code_(page, line).evaluate(
      (el, [from, to]) => {
        const text = document
          .createTreeWalker(el, NodeFilter.SHOW_TEXT)
          .nextNode()!;
        const range = document.createRange();
        range.setStart(text, from!);
        range.setEnd(text, to!);
        getSelection()!.removeAllRanges();
        getSelection()!.addRange(range);
      },
      [from, to],
    );

  test("the bar shows the selected words, and its Comment takes them", async ({
    page,
  }) => {
    await open(page);
    await give(page, words);
    await file(page);
    await expect(bar(page)).toHaveText("Tap a line or select text to comment");
    await row(page, 4).tap();
    await expect(marked(page)).toHaveCount(1);
    await select(page, 3, 7, 13);
    // A selection takes the marks off.
    await expect(marked(page)).toHaveCount(0);
    await expect(bar(page)).toContainText("“c.path”");
    await expect(button(page)).toHaveCount(0);
    // The tap that ends a selection marks nothing.
    await row(page, 7).tap();
    await expect(bar(page)).not.toContainText("“c.path”");
    await expect(marked(page)).toHaveCount(0);
    await select(page, 3, 7, 13);
    // The tap on Comment may clear the selection before its click.
    const comment = bar(page).getByRole("button", { name: "Comment" });
    await comment.dispatchEvent("pointerdown");
    await page.evaluate(() => getSelection()!.removeAllRanges());
    await page.waitForTimeout(50);
    await comment.dispatchEvent("click");
    await expect(view(page).locator(".comment--writing small")).toHaveText(
      "Line 3:8 “c.path”",
    );
  });
});
