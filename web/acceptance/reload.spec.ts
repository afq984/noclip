import { expect, test } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import { cp, readFile, writeFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
// @ts-expect-error The server is a script, without types.
import { serve } from "../scripts/server.mjs";

// Reload inside the app, for an installed app that has no browser menu.

const idle = "/a/box:host/a-2-idle?mock=1&scenario=box-host-mixed";
const field = (page: Page) => page.getByTestId("composer-input");
const chips = (page: Page) => page.getByTestId("file-chip");
const attach = (page: Page) =>
  page.locator('[data-testid="attach"] + input[type=file]');
const header = (page: Page) => page.locator("hub-agents button.reload");
const sheetRow = (page: Page) =>
  page.getByRole("dialog").getByRole("button", { name: "Reload noclip" });
const unreached = "Can't reach the hub, so noclip wasn't reloaded.";
const notes = (name = "notes.md", text = "# Notes\n") => ({
  name,
  mimeType: "text/markdown",
  buffer: Buffer.from(text),
});

async function open(page: Page, url = idle) {
  await page.goto(url);
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
/** Marks the document, so that a new one can be told from it. */
const mark = (page: Page) =>
  page.evaluate(() => ((window as { before?: true }).before = true));
const marked = (page: Page) =>
  page.evaluate(() => !!(window as { before?: true }).before);
/** Presses a Reload, and waits for the app in the new document. */
async function reloadBy(page: Page, press: () => Promise<void>) {
  await mark(page);
  const loaded = page.waitForEvent("load");
  await press();
  await loaded;
  await expect(page.getByTestId("app-ready")).toBeVisible();
  expect(await marked(page)).toBe(false);
}
async function fromSheet(page: Page) {
  await page.getByRole("button", { name: "More" }).click();
  await reloadBy(page, () => sheetRow(page).click());
}

for (const [device, viewport] of [
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1280, height: 800 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("the conversation's sheet reloads and leaves it open with its draft", async ({
      page,
    }) => {
      await open(page);
      await field(page).fill("Half a thought");
      const url = page.url();
      await fromSheet(page);
      expect(page.url()).toBe(url);
      await expect(field(page)).toHaveValue("Half a thought");
      await expect(page.getByRole("dialog")).toHaveCount(0);
    });

    test("the list's header reloads, and what was written for a new agent stays", async ({
      page,
    }) => {
      await open(page, "/?mock=1&scenario=box-host-mixed");
      const plus = page
        .locator("hub-agents")
        .getByRole("button", { name: "New agent" });
      await plus.click();
      const first = page.locator("hub-new-agent textarea");
      await first.fill("Look at the build");
      // A phone's page covers the list.
      if (viewport.width < 900)
        await page.locator("hub-new-agent").getByRole("button").first().click();
      await expect(header(page)).toHaveAccessibleName("Reload noclip");
      await reloadBy(page, () => header(page).click());
      if (viewport.width < 900) await plus.click();
      await expect(first).toHaveValue("Look at the build");
    });
  });

test("a file that isn't uploaded yet is kept, and uploads afterwards", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("attach")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await attach(page).setInputFiles(notes());
  await expect(chips(page)).toContainText("Uploads when you reconnect");
  await fromSheet(page);
  await expect(chips(page)).toContainText("notes.md8 B");
  await expect(page.getByTestId("composer-send")).toBeEnabled();
});

test("a file the device couldn't save is said to need attaching again", async ({
  page,
}) => {
  // No room for the file itself; the rest of the row still fits.
  await page.addInitScript(() => {
    const put = IDBObjectStore.prototype.put;
    IDBObjectStore.prototype.put = function (value: unknown, key) {
      const rows = key === "boxFiles" && Object.values(value as object).flat();
      if (rows && rows.some((row: { file?: unknown }) => row.file))
        throw new DOMException("full", "QuotaExceededError");
      return put.call(this, value, key);
    };
  });
  await open(page);
  await expect(page.getByTestId("attach")).toBeVisible();
  await page.evaluate(() => window.__mockHub!.online(false));
  await attach(page).setInputFiles(notes());
  await expect(chips(page)).toContainText("Uploads when you reconnect");
  await fromSheet(page);
  await expect(chips(page)).toContainText("Not uploaded · attach it again");
});

test("a message waiting to be sent is sent after the reload", async ({
  page,
}) => {
  await open(page);
  await page.evaluate(() => window.__mockHub!.online(false));
  await field(page).fill("Sent when there's a connection");
  await page.getByTestId("composer-send").click();
  await expect(page.getByTestId("pending-message")).toContainText(
    "Sent when there's a connection",
  );
  await fromSheet(page);
  await expect(
    page.locator('[data-testid="transcript"] hub-event .msg-user').last(),
  ).toContainText("Sent when there's a connection");
});

test("an answer typed on a question's card is still on it", async ({
  page,
}) => {
  await open(
    page,
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-question",
  );
  const card = page.getByTestId("ask-card");
  await card.locator("textarea").fill("Neither, use mine");
  await fromSheet(page);
  await expect(card.locator("textarea")).toHaveValue("Neither, use mine");
});

/** The first event wholly on screen, and how far down it stands. */
const place = (page: Page) =>
  page.getByTestId("transcript").evaluate((log) => {
    const top = log.getBoundingClientRect().top;
    const row = [...log.querySelectorAll<HTMLElement>("[data-event-id]")].find(
      (element) => element.getBoundingClientRect().top >= top,
    )!;
    return {
      id: row.dataset.eventId!,
      offset: Math.round(row.getBoundingClientRect().top - top),
    };
  });
async function scrolledUp(page: Page) {
  const log = page.getByTestId("transcript");
  await expect(log).toHaveAttribute("data-event-count", "2000");
  await log.hover();
  for (let i = 0; i < 8; i++) await page.mouse.wheel(0, -700);
  // Until what's there has been measured and has stopped moving.
  let last = "";
  await expect
    .poll(async () => {
      const now = JSON.stringify(await place(page));
      const still = now === last;
      last = now;
      return still;
    })
    .toBe(true);
  return place(page);
}
async function expectPlace(page: Page, at: { id: string; offset: number }) {
  await expect.poll(async () => (await place(page)).id).toBe(at.id);
  await expect
    .poll(async () => Math.abs((await place(page)).offset - at.offset))
    .toBeLessThanOrEqual(2);
}
const long = "/a/local/claude?mock=1&scenario=long";

test("the reader's place in a conversation is kept", async ({ page }) => {
  await open(page, long);
  const at = await scrolledUp(page);
  await fromSheet(page);
  await expectPlace(page, at);
});

test("the place is kept too for a reload from the list", async ({ page }) => {
  await open(page, long);
  const at = await scrolledUp(page);
  await page.getByTestId("back-agents").click();
  await reloadBy(page, () => header(page).click());
  await page.locator('[data-agent="local/claude"]').first().click();
  await expectPlace(page, at);
});

test("with no hub and no offline copy it stays, and says so", async ({
  page,
}) => {
  await open(page);
  await field(page).fill("Still here");
  await mark(page);
  await page.context().setOffline(true);
  await page.getByRole("button", { name: "More" }).click();
  await sheetRow(page).click();
  await expect(page.getByRole("dialog").getByRole("alert")).toHaveText(
    unreached,
  );
  await page.getByRole("button", { name: "Close dialog" }).click();
  await page.getByTestId("back-agents").click();
  await header(page).click();
  await expect(page.locator(".app-error")).toContainText(unreached);
  expect(await marked(page)).toBe(true);
  await page.context().setOffline(false);
});

test("a hub that doesn't answer is given up after ten seconds", async ({
  page,
}) => {
  await open(page, "/?mock=1");
  await mark(page);
  let asked = 0;
  await page.route(
    (url) => url.pathname === "/" && !url.search,
    () => void asked++,
  );
  await header(page).click();
  await expect(header(page)).toHaveAccessibleName("Reloading…");
  await expect(header(page)).toHaveAttribute("aria-busy", "true");
  // A second press while it waits does nothing.
  await header(page).click();
  await expect(page.locator(".app-error")).toContainText(unreached, {
    timeout: 15_000,
  });
  expect(asked).toBe(1);
  await expect(header(page)).toHaveAccessibleName("Reload noclip");
  expect(await marked(page)).toBe(true);
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

test("files attached in Chat are asked about first", async ({ page }) => {
  await open(page, "/a/local/builder?mock=1&scenario=chat");
  await page.route("**/v1/blob/**", (route) =>
    route.fulfill({ status: 201, contentType: "application/json", body: "{}" }),
  );
  await page.locator("input[type=file]").setInputFiles(notes("a.log", "a"));
  await mark(page);
  const asked: string[] = [];
  page.once("dialog", (dialog) => {
    asked.push(dialog.message());
    void dialog.dismiss();
  });
  await page.getByRole("button", { name: "More" }).click();
  await sheetRow(page).click();
  await expect
    .poll(() => asked)
    .toEqual([
      "Files attached in Chat aren't kept over a reload. Reload anyway?",
    ]);
  expect(await marked(page)).toBe(true);
  page.once("dialog", (dialog) => void dialog.accept());
  await reloadBy(page, () => sheetRow(page).click());
});

/** Where the list's Reload stands, and which icons the word on the connection lies over. */
const headerNow = (page: Page) =>
  page.locator("hub-agents .pane-header").evaluate((header) => {
    const word = header.querySelector(".health");
    const over: string[] = [];
    if (word) {
      const range = document.createRange();
      range.selectNodeContents(word);
      const text = range.getBoundingClientRect();
      // By what's drawn: an icon's box has room around its lines.
      for (const line of header.querySelectorAll(".icon-btn svg > *")) {
        const drawn = line.getBoundingClientRect();
        if (
          text.left < drawn.right &&
          drawn.left < text.right &&
          text.top < drawn.bottom &&
          drawn.top < text.bottom
        )
          over.push(line.closest("button")!.getAttribute("aria-label")!);
      }
    }
    const reload = header.querySelector(".reload")!.getBoundingClientRect();
    return { left: Math.round(reload.left), over };
  });
for (const [device, viewport] of [
  ["a narrow phone", { width: 320, height: 700 }],
  ["a phone", { width: 390, height: 844 }],
  ["a desk", { width: 1106, height: 723 }],
] as const)
  test.describe(`on ${device}`, () => {
    test.use({ viewport });

    test("Reload stays where it is whatever the connection does", async ({
      page,
    }) => {
      await open(page, "/?mock=1&scenario=box-host-mixed");
      const { left } = await headerNow(page);
      await page.evaluate(() => window.__mockHub!.online(false));
      await expect(page.locator("hub-agents .health")).toHaveText("Offline");
      expect(await headerNow(page)).toEqual({ left, over: [] });
      // The simulated hub has no such state: the longest word is put there.
      await page.locator("hub-agents").evaluate(async (list) => {
        const agents = list as HTMLElement & {
          health: string;
          updateComplete: Promise<unknown>;
        };
        agents.health = "Reconnecting";
        await agents.updateComplete;
      });
      await expect(page.locator("hub-agents .health")).toHaveText(
        "Reconnecting",
      );
      expect(await headerNow(page)).toEqual({ left, over: [] });
    });
  });

// With the app's service worker, on a server of its own whose build can change. `?mock=1` keeps
// the app from registering it, so the test does.
test.describe("with the offline copy", () => {
  async function served(page: Page, dir: string) {
    await cp(fileURLToPath(new URL("../lit/dist", import.meta.url)), dir, {
      recursive: true,
    });
    const server = await serve(dir);
    await page.goto(`${server.url}/?mock=1`);
    await page.evaluate(async () => {
      await navigator.serviceWorker.register("/sw.js");
      await navigator.serviceWorker.ready;
    });
    await page.waitForFunction(() => !!navigator.serviceWorker.controller);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    return server;
  }

  test("a reload gets the version the hub serves now", async ({
    page,
  }, testInfo) => {
    const dir = testInfo.outputPath("dist");
    const server = await served(page, dir);
    // A deploy: another page, and a worker for it.
    const change = async (file: string, from: string | RegExp, to: string) => {
      const path = `${dir}/${file}`;
      const old = await readFile(path, "utf8");
      const text = old.replace(from, to);
      expect(text).not.toBe(old);
      await writeFile(path, text);
    };
    await change(
      "index.html",
      "</head>",
      '<meta name="build" content="2" /></head>',
    );
    await change(
      "sw.js",
      /hub-shell-[0-9a-f]{16}/,
      "hub-shell-0000000000000002",
    );
    const build = page.locator('meta[name="build"]');
    await expect(build).toHaveCount(0);
    await reloadBy(page, () => header(page).click());
    await expect(build).toHaveCount(1);
    await server.close();
  });

  test("without the hub a reload opens the offline copy", async ({
    page,
  }, testInfo) => {
    const server = await served(page, testInfo.outputPath("dist"));
    await server.close();
    await mark(page);
    const loaded = page.waitForEvent("load");
    await header(page).click();
    await loaded;
    // The app is there, though not the simulated hub, which the copy doesn't keep.
    await expect(header(page)).toBeVisible();
    expect(await marked(page)).toBe(false);
  });
});

test("a hovered button's fill stays clear of the words beside it", async ({
  newPage,
}) => {
  const page = await newPage({ viewport: { width: 1106, height: 723 } });
  await open(page);
  const title = page.locator("hub-agents .pane-header h1");
  const words = (await title.boundingBox())!;
  const fill = (await header(page).boundingBox())!;
  expect(fill.x - words.x - words.width).toBeGreaterThanOrEqual(3);
  await page.getByRole("button", { name: "More" }).click();
  // In the sheet the words line up with the others, and the fill reaches further.
  const row = (await sheetRow(page).boundingBox())!;
  const text = await sheetRow(page).evaluate((el) => {
    const range = document.createRange();
    range.selectNodeContents(el);
    return range.getBoundingClientRect().x;
  });
  const heading = (await page
    .getByRole("dialog")
    .getByRole("heading")
    .first()
    .boundingBox())!;
  expect(text).toBeCloseTo(heading.x, 0);
  expect(text - row.x).toBeGreaterThanOrEqual(8);
});
