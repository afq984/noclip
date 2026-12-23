import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";

// Create, Start and Resume are saved before the app says they're under way: a reload loses
// nothing it has said it's doing. A store that fails or doesn't answer leaves none of the three
// buttons dead, and a message's text stays in its field until it's saved.

/** Holds back every write to the app's store: a write transaction opened before them, and kept
 * busy, has the app's wait behind it. A reload drops them, as it drops one not yet done. */
const holdWrites = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<void>((resolve, reject) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onerror = () => reject(open.error);
        open.onsuccess = () => {
          const store = open.result
            .transaction("data", "readwrite")
            .objectStore("data");
          const w = window as unknown as { holding: boolean };
          w.holding = true;
          const busy = () => {
            if (w.holding) store.get("").onsuccess = busy;
          };
          busy();
          resolve();
        };
      }),
  );
const letWrites = (page: Page) =>
  page.evaluate(() => {
    (window as unknown as { holding: boolean }).holding = false;
  });
/** Long enough for a press to show, were it shown before its write, and well short of the
 * second after which the app goes on without the write. */
const shows = 200;
const warning = "Couldn't save on this device; keep this tab open.";
const saved = (page: Page, key: string) =>
  page.evaluate(
    (key) =>
      new Promise<unknown>((resolve, reject) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onerror = () => reject(open.error);
        open.onsuccess = () => {
          const r = open.result
            .transaction("data")
            .objectStore("data")
            .get(key);
          r.onsuccess = () => resolve(r.result);
        };
      }),
    key,
  );
/** From now on the store takes no write. */
const breakWrites = (page: Page) =>
  page.evaluate(() => {
    IDBObjectStore.prototype.put = () => {
      throw new DOMException("No room.", "UnknownError");
    };
  });
/** The New box sheet, its name typed. */
async function newBox(page: Page) {
  await page.getByRole("button", { name: "+ New box" }).click();
  const dialog = page.getByRole("dialog", { name: "New box" });
  await dialog.getByLabel("Name").fill("api");
  // A sheet ignores taps while it arrives.
  await page.waitForTimeout(650);
  return dialog;
}
const hostStart = "/?mock=1&scenario=box-host";
/** The New agent screen with the host ticked and a message typed. */
async function newStart(page: Page) {
  await page.goto(hostStart);
  await page.getByRole("button", { name: "New agent" }).click();
  const screen = page.getByTestId("new-agent");
  await screen.getByRole("button", { name: /Home/ }).click();
  await screen.getByRole("textbox", { name: "Message" }).fill("Look around");
  return screen;
}
const ended = "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-ended";
const transcript = (page: Page) =>
  page.getByRole("log", { name: "Conversation transcript" });

test("a Create says Creating… once it's saved, and a reload keeps it", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const row = page.getByRole("button", { name: "+ New box" });
  const dialog = await newBox(page);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await holdWrites(page);
  const create = dialog.locator('button[type="submit"]');
  await create.click();
  await create.click();
  await page.waitForTimeout(shows);
  await expect(create).toHaveText("Create box");
  await expect(row).not.toContainText("Creating…");
  // What's typed now wouldn't be what's made.
  await expect(dialog.getByLabel("Name")).toBeDisabled();
  await letWrites(page);
  await expect(create).toContainText("Creating…");
  // The mock hub starts over with the page; the app's saved Create stays.
  await page.reload();
  await expect(page.getByTestId("box-group")).toHaveCount(1);
});

test("a Start says Starting… once it's saved, and its message is never lost", async ({
  page,
}) => {
  const url = "/?mock=1&scenario=box-host";
  await page.goto(url);
  const screen = page.getByTestId("new-agent");
  const field = screen.getByRole("textbox", { name: "Message" });
  const start = screen.getByRole("button", { name: /^Start(ing…)?$/ });
  const write = async () => {
    await page.getByRole("button", { name: "New agent" }).click();
    await screen.getByRole("button", { name: /Home/ }).click();
  };
  await write();
  await field.fill("Look around");
  await holdWrites(page);
  await start.click();
  await page.waitForTimeout(shows);
  await expect(start).toHaveText("Start");
  // Reloaded before the write: nothing was said, and the message is still the draft.
  await page.goto(url);
  await write();
  await expect(field).toHaveValue("Look around");
  await holdWrites(page);
  await start.click();
  await page.waitForTimeout(shows);
  await expect(start).toHaveText("Start");
  await expect(screen).toBeVisible();
  await expect(field).not.toBeEditable();
  await letWrites(page);
  await expect(screen).toHaveCount(0);
  await expect(
    page.getByRole("log", { name: "Conversation transcript" }),
  ).toContainText("Look around");
});

test("a Resume says Resuming… once it's saved", async ({ page }) => {
  await page.goto(
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-ended",
  );
  const resume = page.getByTestId("resume");
  await expect(resume).toHaveText("Resume");
  await holdWrites(page);
  await resume.click();
  await page.waitForTimeout(shows);
  await expect(resume).toHaveText("Resume");
  await expect(resume).toHaveAttribute("aria-disabled", "false");
  await letWrites(page);
  await expect(resume).toHaveCount(0);
});

test("a connection the browser closed is opened again for a Create", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const dialog = await newBox(page);
  await page.evaluate(() => window.__mockHub!.holdBoxRequests(true));
  await page.evaluate(async () => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { storage: { db: Promise<IDBDatabase> } };
    };
    (await hub.storage.db).close();
  });
  await dialog.locator('button[type="submit"]').click();
  await expect(dialog.locator('button[type="submit"]')).toContainText(
    "Creating…",
  );
  await expect(page.getByText(warning)).toHaveCount(0);
  await page.reload();
  await expect(page.getByTestId("box-group")).toHaveCount(1);
});

test("a store that takes nothing still lets a Create go, and says so", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const dialog = await newBox(page);
  await breakWrites(page);
  await dialog.locator('button[type="submit"]').click();
  await expect(page.getByTestId("box-group")).toHaveCount(1);
  await expect(page.getByText(warning)).toBeVisible();
});

test("a store that takes nothing still lets a Start go", async ({ page }) => {
  const screen = await newStart(page);
  await breakWrites(page);
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(transcript(page)).toContainText("Look around");
  await expect(page.getByText(warning)).toBeVisible();
});

test("a store that takes nothing still lets a Resume go, then and not later", async ({
  page,
}) => {
  await page.goto(ended);
  await breakWrites(page);
  await page.getByTestId("resume").click();
  await expect(page.getByTestId("resume")).toHaveCount(0);
  await expect(page.getByText(warning)).toBeVisible();
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  // Nothing is left to be sent unasked.
  expect(await saved(page, "agentResume")).toBeUndefined();
});

test("a Create whose write has no answer goes on, and the late write brings nothing back", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  const dialog = await newBox(page);
  await holdWrites(page);
  await dialog.locator('button[type="submit"]').click();
  await expect(page.getByTestId("box-group")).toHaveCount(1);
  await expect(page.getByText(warning)).toBeVisible();
  await letWrites(page);
  // The box's Create was saved and, after it, struck out.
  await expect.poll(() => saved(page, "boxCreate")).toBeUndefined();
  await expect(page.getByText(warning)).toHaveCount(0);
  await page.reload();
  await expect(page.getByTestId("app-ready")).toBeVisible();
  await expect(page.getByRole("button", { name: "+ New box" })).toBeVisible();
  await expect(page.getByTestId("box-group")).toHaveCount(0);
});

test("a Start and a Resume whose writes have no answer go on too", async ({
  page,
}) => {
  const screen = await newStart(page);
  await holdWrites(page);
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(transcript(page)).toContainText("Look around");
  await letWrites(page);
  await expect.poll(() => saved(page, "agentStart")).toBeUndefined();
  await page.goto(ended);
  await expect(page.getByTestId("resume")).toHaveText("Resume");
  await holdWrites(page);
  await page.getByTestId("resume").click();
  await expect(page.getByTestId("resume")).toHaveCount(0);
});

for (const [whose, url] of [
  ["a box", "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working"],
  ["a terminal", "/a/local/live?mock=1"],
] as const)
  test(`a message to ${whose} agent stays in its field until it's saved`, async ({
    page,
  }) => {
    await page.goto(url);
    await expect(page.getByTestId("app-ready")).toBeVisible();
    const field = page.getByTestId("composer-input");
    await field.fill("Precious words");
    await holdWrites(page);
    await page.getByTestId("composer-send").click();
    // Well past the limit that Create, Start and Resume give their writes.
    await page.waitForTimeout(1500);
    await expect(field).toHaveValue("Precious words");
    await page.reload();
    await expect(field).toHaveValue("Precious words");
  });

test("a Start whose write is given up on keeps its message until the hub answers", async ({
  page,
}) => {
  const screen = await newStart(page);
  await page.evaluate(() => {
    const { hub } = document.querySelector("hub-app") as unknown as {
      hub: { askRequest(message: { t: string }): unknown };
    };
    const ask = hub.askRequest.bind(hub);
    hub.askRequest = (message) =>
      message.t === "agent.start" ? new Promise(() => {}) : ask(message);
  });
  await holdWrites(page);
  await screen.getByRole("button", { name: "Start", exact: true }).click();
  await expect(screen.getByRole("button", { name: "Starting…" })).toBeVisible();
  await page.goto(hostStart);
  await page.getByRole("button", { name: "New agent" }).click();
  await screen.getByRole("button", { name: /Home/ }).click();
  await expect(screen.getByRole("textbox", { name: "Message" })).toHaveValue(
    "Look around",
  );
});

/** From now on a write is aborted, as where there's no room. */
const fillStore = (page: Page) =>
  page.evaluate(() => {
    const put = IDBObjectStore.prototype.put;
    IDBObjectStore.prototype.put = function (...args: Parameters<typeof put>) {
      const request = put.apply(this, args);
      this.transaction.abort();
      return request;
    };
  });
async function goOffline(page: Page) {
  await page.evaluate(() => window.__mockHub!.online(false));
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (
            document.querySelector("hub-app") as unknown as {
              hub: { online: boolean };
            }
          ).hub.online,
      ),
    )
    .toBe(false);
}
const messageFields = [
  [
    "a box agent",
    "/a/box:b-scenario/a-scenario?mock=1&scenario=box-agent-working",
  ],
  ["a terminal agent", "/a/local/live?mock=1"],
  ["a chat", "/a/local/builder?mock=1&scenario=chat"],
] as const;
for (const [whose, url] of messageFields)
  for (const [how, spoil] of [
    ["refuses", breakWrites],
    ["has no room for", fillStore],
  ] as const)
    test(`offline, a message to ${whose} that the store ${how} stays in its field`, async ({
      page,
    }) => {
      await page.goto(url);
      await expect(page.getByTestId("app-ready")).toBeVisible();
      const field = page.getByTestId("composer-input");
      await field.fill("Precious words");
      await goOffline(page);
      await spoil(page);
      await page.getByTestId("composer-send").click();
      await expect(
        page.getByText(
          "Not sent: this device couldn't save it. Send it again when you reconnect.",
        ),
      ).toBeVisible();
      await expect(field).toHaveValue("Precious words");
      // The chat has messages of its own waiting: only one with these words would be this one.
      const queued = page
        .getByTestId("pending-message")
        .or(page.getByTestId("chat-pending"))
        .filter({ hasText: "Precious words" });
      await expect(queued).toHaveCount(0);
      await page.reload();
      await expect(page.getByTestId("app-ready")).toBeVisible();
      await expect(field).toHaveValue("Precious words");
      await expect(queued).toHaveCount(0);
    });

test("online, a message the store refuses is sent, and its field cleared", async ({
  page,
}) => {
  await page.goto("/a/local/live?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const field = page.getByTestId("composer-input");
  await field.fill("Precious words");
  await breakWrites(page);
  await page.getByTestId("composer-send").click();
  await expect(field).toHaveValue("");
  await expect
    .poll(() => page.evaluate(() => window.__mockHub!.inspect().sends.length))
    .toBe(1);
  await expect(page.getByText(warning)).toBeVisible();
});
