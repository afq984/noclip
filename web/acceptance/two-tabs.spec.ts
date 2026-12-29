import type { Page } from "@playwright/test";
import { expect, test } from "../shared/browser-test.ts";

// noclip open in two tabs: neither loses what the other holds unsent (ux.md §5.3).
const agent = (name: string) =>
  `/a/box:host/${name}?mock=1&scenario=box-host-mixed`;
const idle = agent("a-2-idle");
const working = agent("a-6-working");
const path = "/home/jo/website/serve.go";
const code = "one\ntwo\nthree\nfour\nfive\nsix\n";

const field = (page: Page) => page.getByTestId("composer-input");
const send = (page: Page) => page.getByTestId("composer-send");
const chips = (page: Page) => page.getByTestId("file-chip");
const comments = (page: Page) => page.getByTestId("comment-chip");
const input = (page: Page) =>
  page.locator('[data-testid="attach"] + input[type=file]');
const view = (page: Page) => page.getByRole("dialog", { name: "File viewer" });

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(field(page)).toBeVisible();
  // Files are taken once the hub has said it takes them.
  await expect(page.getByTestId("attach")).toBeVisible();
}
/** A second tab of the same browser. */
async function tab(page: Page, url = idle) {
  const other = await page.context().newPage();
  await open(other, url);
  return other;
}
async function reload(page: Page) {
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByTestId("attach")).toBeVisible();
}
const notes = (name: string) => ({
  name,
  mimeType: "text/markdown",
  buffer: Buffer.from(`# ${name}\n`),
});
async function attach(page: Page, name: string) {
  await input(page).setInputFiles(notes(name));
  // Its size alone: the upload is over.
  await expect(chips(page).filter({ hasText: name })).toContainText(
    `${name}${name.length + 3} B`,
  );
}

test("what is typed for one agent in each of two tabs is all there after a reload", async ({
  page,
}) => {
  await open(page);
  const other = await tab(page, working);
  await field(page).fill("from the first tab");
  await field(other).fill("from the second tab");
  await reload(page);
  await reload(other);
  await expect(field(page)).toHaveValue("from the first tab");
  await expect(field(other)).toHaveValue("from the second tab");
});

test("a tab shows what another types in the same field, and goes on from it", async ({
  page,
}) => {
  await open(page);
  const other = await tab(page);
  await field(page).fill("begun here");
  await expect(field(other)).toHaveValue("begun here");
  await field(other).press("End");
  await field(other).pressSequentially(", ended there");
  await expect(field(page)).toHaveValue("begun here, ended there");
  await reload(page);
  await expect(field(page)).toHaveValue("begun here, ended there");
  // Sent from one, it's gone from the other's field.
  await send(other).click();
  await expect(field(page)).toHaveValue("");
});

test("comments written on one agent's files in two tabs all wait", async ({
  page,
}) => {
  const give = async (page: Page) => {
    await page.evaluate(
      ({ path, body }) => {
        window.__mockHub!.setFile(
          path,
          { kind: "text", size: body.length, modified: 1, data: btoa(body) },
          "/v1/file?t=one",
        );
        window.__mockHub!.appendEvents("box:host", "claude/a-2-idle", [
          {
            id: "900:0",
            kind: "text",
            text: "It's in [serve.go](serve.go).",
            links: [{ target: "serve.go", path }],
            ts: "2026-11-07T12:00:00Z",
          },
        ]);
      },
      { path, body: code },
    );
    await page
      .getByTestId("transcript")
      .getByRole("link", { name: "serve.go" })
      .click();
  };
  const comment = async (page: Page, line: number, text: string) => {
    await view(page).locator(`#L${line} .file-line-number`).click();
    const writing = view(page).getByRole("textbox", { name: /^Comment on/ });
    await writing.fill(text);
    await writing.press("Enter");
    await expect(writing).toHaveCount(0);
  };
  await open(page);
  const other = await tab(page);
  await give(page);
  await give(other);
  await comment(page, 2, "from the first tab");
  await comment(other, 5, "from the second tab");
  await reload(page);
  await expect(comments(page)).toContainText("2 comments");
  await expect(comments(other)).toContainText("2 comments");
});

test("files added for one agent in each of two tabs are all there after a reload", async ({
  page,
}) => {
  await open(page);
  const other = await tab(page, working);
  await attach(page, "first.md");
  await attach(other, "second.md");
  await reload(page);
  await reload(other);
  await expect(chips(page)).toHaveText([/first\.md/]);
  await expect(chips(other)).toHaveText([/second\.md/]);
});

test("files added to one draft in two tabs both stay, and one taken out stays out", async ({
  page,
}) => {
  await open(page);
  const other = await tab(page);
  await attach(page, "first.md");
  await attach(other, "second.md");
  await reload(page);
  await expect(chips(page)).toHaveText([/first\.md|second\.md/, /\.md/]);
  // The first tab takes one out; the second, which still shows it, adds another.
  await reload(other);
  await expect(chips(other)).toHaveCount(2);
  await page.getByRole("button", { name: "Remove first.md" }).click();
  await attach(other, "third.md");
  await reload(page);
  await expect(chips(page)).toHaveCount(2);
  await expect(chips(page).filter({ hasText: "first.md" })).toHaveCount(0);
});

test("a file sent off or taken out in another tab doesn't come back", async ({
  page,
}) => {
  await open(page);
  await attach(page, "first.md");
  const other = await tab(page);
  await other.getByRole("button", { name: "Remove first.md" }).click();
  // The first tab, which still shows it and was never reloaded, adds another.
  await attach(page, "second.md");
  await reload(page);
  await expect(chips(page)).toHaveText([/second\.md/]);
});

test("a message held offline in one tab is still there after another tab sends", async ({
  page,
}) => {
  const pending = page.getByTestId("pending-message");
  await open(page);
  const other = await tab(page, working);
  await page.evaluate(() => window.__mockHub!.online(false));
  await field(page).fill("held in the first tab");
  await send(page).click();
  await expect(pending).toContainText("held in the first tab");
  await field(other).fill("from the second tab");
  await send(other).click();
  await expect(
    other.getByTestId("transcript").getByText("from the second tab"),
  ).toBeVisible();
  await reload(page);
  await expect(
    page.getByTestId("transcript").getByText("held in the first tab"),
  ).toBeVisible();
});

test("what is picked on a question's card outlasts another tab that shows the card", async ({
  page,
}) => {
  const url = "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question";
  const one = (page: Page) =>
    page.getByTestId("ask-card").getByRole("radio", { name: "One" });
  const show = async (page: Page) => {
    await page.goto(url);
    await expect(one(page)).toBeVisible();
  };
  await show(page);
  const other = await page.context().newPage();
  await show(other);
  await page
    .getByTestId("ask-card")
    .locator("label.opt")
    .filter({ hasText: "One" })
    .click();
  await expect(one(page)).toBeChecked();
  // The other tab draws its card again.
  const otherCard = other.getByTestId("ask-card");
  await other.evaluate(() => window.__mockHub!.online(false));
  await expect(otherCard).toContainText("Offline.");
  await other.evaluate(() => window.__mockHub!.online(true));
  await expect(otherCard).not.toContainText("Offline.");
  await page.reload();
  await expect(one(page)).toBeChecked();
});

test("a message held in two tabs and cancelled in one isn't sent by the other", async ({
  page,
}) => {
  const held = (page: Page) =>
    page.getByTestId("pending-message").filter({ hasText: "held one" });
  await open(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await field(page).fill("held one");
  await send(page).click();
  await expect(held(page)).toBeVisible();
  // A second tab loads with the message, and its hub takes none for now.
  const other = await page.context().newPage();
  await other.addInitScript(() => {
    let hub: Window["__mockHub"];
    Object.defineProperty(window, "__mockHub", {
      configurable: true,
      get: () => hub,
      set: (made: NonNullable<Window["__mockHub"]>) => {
        hub = made;
        made.boxesOff("starting");
      },
    });
  });
  await other.goto(idle);
  await expect(held(other)).toBeVisible();
  await held(page).getByRole("button", { name: "Cancel" }).click();
  await expect(field(page)).toHaveValue("held one");
  await expect(held(other)).toHaveCount(0);
  // Its hub takes messages again. What the second tab sends goes first of all, as nothing
  // waits ahead of it.
  await other.evaluate(() => {
    window.__mockHub!.boxesOff("");
    window.__mockHub!.online(true);
    window.__mockHub!.recoverBoxes();
  });
  await field(other).fill("after");
  await send(other).click();
  await expect
    .poll(() =>
      other.evaluate(() =>
        window
          .__mockHub!.inspect()
          .sends.map((s) => (s.request.payload as { text: string }).text),
      ),
    )
    .toEqual(["after"]);
});

test("files sent or removed in one tab leave the other's field too", async ({
  page,
}) => {
  await open(page);
  await attach(page, "first.md");
  await attach(page, "second.md");
  const other = await tab(page);
  await expect(chips(other)).toHaveCount(2);
  await page.getByRole("button", { name: "Remove first.md" }).click();
  await expect(chips(other)).toHaveText([/second\.md/]);
  await field(page).fill("with a file");
  await send(page).click();
  await expect(chips(page)).toHaveCount(0);
  await expect(chips(other)).toHaveCount(0);
});

// An agent's /clear moves what is written and attached to its new conversation. Each tab has its
// own mock hub, so a tab hears of it when its own is told.
const clear = (page: Page) =>
  page.evaluate(() => window.__mockHub!.clear("a-2-idle"));
const cleared = (page: Page) =>
  page.getByTestId("transcript").getByTestId("cleared");

test("what is typed or attached in a tab that hasn't heard of a /clear yet follows it", async ({
  page,
}) => {
  await open(page);
  await attach(page, "first.md");
  await field(page).fill("then the");
  const other = await tab(page);
  await expect(chips(other)).toHaveCount(1);
  await clear(page);
  await expect(cleared(page)).toBeVisible();
  // What was written has left the old conversation's field.
  await expect(field(other)).toHaveValue("");
  await field(other).fill("and this");
  await attach(other, "second.md");
  await clear(other);
  for (const at of [other, page])
    await expect(field(at)).toHaveValue("then the\nand this");
  await expect(chips(other)).toHaveText([/first\.md/, /second\.md/]);
});

test("a tab that hears of a /clear late overwrites nothing newer, and brings nothing sent back", async ({
  page,
}) => {
  await open(page);
  await field(page).fill("then the");
  await attach(page, "first.md");
  // Two more tabs, which are told nothing of what the first writes from here on.
  const deaf = async () => {
    const other = await page.context().newPage();
    await other.addInitScript(() =>
      window.addEventListener(
        "storage",
        (event) => event.stopImmediatePropagation(),
        true,
      ),
    );
    await open(other);
    await expect(field(other)).toHaveValue("then the");
    return other;
  };
  const late = await deaf(),
    later = await deaf();
  await clear(page);
  await expect(cleared(page)).toBeVisible();
  await field(page).fill("then the settings");
  await clear(late);
  await expect(field(late)).toHaveValue("then the settings");
  await expect(field(page)).toHaveValue("then the settings");

  // Sent meanwhile.
  await send(page).click();
  await expect(field(page)).toHaveValue("");
  await clear(later);
  await expect(cleared(later)).toBeVisible();
  await expect(field(later)).toHaveValue("");
  // Nor is the file that went with it stored as waiting again.
  const waiting = await later.evaluate(
    () =>
      new Promise((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          const read = open.result
            .transaction("data")
            .objectStore("data")
            .get("boxFiles");
          read.onsuccess = () => resolve(read.result);
        };
      }),
  );
  expect(waiting).toEqual({});
});
