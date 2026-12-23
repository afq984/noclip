import { test, expect } from "../shared/browser-test.ts";
import type { Page, WebSocketRoute } from "@playwright/test";
import agents from "../shared/fixtures/agents.json" with { type: "json" };

/** A hub at the app's address, as far as pairing and sending go. */
function fakeHub() {
  const hub = {
    id: "hub-a",
    mode: "up" as "up" | "gone" | "refuses",
    sent: [] as string[],
    device: "test-phone",
    /** The send version each resume asked from. */
    resumed: [] as number[],
    answer: undefined as
      | ((m: {
          t: string;
          id: string;
          rid?: string;
          rids?: string[];
          device?: string;
        }) => object | undefined)
      | undefined,
    socket: undefined as WebSocketRoute | undefined,
    async serve(page: Page) {
      await page.route("**/v1/meta", (route) =>
        route.fulfill({
          json: { hubId: hub.id, version: 1, shell: "lit", vapidKey: "test" },
        }),
      );
      await page.route("**/v1/pair", (route) =>
        route.fulfill({
          json: { deviceId: hub.device, hubId: hub.id, vapidKey: "test" },
        }),
      );
      await page.routeWebSocket("**/v1/ws", (ws) => {
        if (hub.mode === "gone") return void ws.close({ code: 1001 });
        hub.socket = ws;
        const reply = (m: object) => ws.send(JSON.stringify(m));
        reply({
          t: "hello",
          proto: 3,
          hubId: hub.id,
          nonce: "n",
          now: Date.now(),
        });
        ws.onMessage((data) => {
          const m = JSON.parse(String(data));
          if (m.t === "auth") {
            if (hub.mode === "refuses") return void ws.close({ code: 4401 });
            reply({
              t: "welcome",
              device: { id: hub.device, name: "Test phone" },
              epoch: "test",
              now: Date.now(),
              vapidKey: "test",
              limits: { textBytes: 16384, queuePerAgent: 8 },
              settings: { delays: { needsYouS: 20 } },
            });
          }
          if (m.t === "resume") {
            hub.resumed.push(m.sends.since);
            reply({ ...agents, epoch: "test" });
          }
          const answer = hub.answer?.(m);
          if (answer) reply(answer);
          if (m.t === "send") hub.sent.push(`${hub.id}: ${m.payload.text}`);
        });
      });
    },
    /** Drops the connection and takes no new one. */
    async leave() {
      hub.mode = "gone";
      await hub.socket!.close({ code: 1001 });
    },
  };
  return hub;
}
async function pair(page: Page, notice?: string) {
  await page.getByLabel("Code", { exact: true }).fill("K7QF-3MZD");
  await page.getByLabel("Device name").fill("Test phone");
  await page.getByRole("button", { name: "Pair", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Paired." })).toBeVisible();
  if (notice) await expect(page.getByRole("alert")).toHaveText(notice);
  else await expect(page.getByRole("alert")).toHaveCount(0);
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await expect(page.getByTestId("app-ready")).toBeVisible();
}
const input = (page: Page) => page.getByTestId("composer-input");
/** The held messages and drafts on the phone. */
const kept = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<string>((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          const data = open.result.transaction("data").objectStore("data");
          const pending = data.get("pending"),
            drafts = data.get("drafts");
          drafts.onsuccess = () => {
            open.result.close();
            resolve(
              JSON.stringify([
                pending.result,
                drafts.result,
                localStorage.getItem("hub-lit-draft-recovery"),
              ]),
            );
          };
        };
      }),
  );
/** Leaves a held message and a draft on the phone, with the hub out of reach. */
async function unsent(page: Page, hub: ReturnType<typeof fakeHub>) {
  await page.goto("/a/devbox/question");
  await expect(input(page)).toBeVisible();
  await hub.leave();
  await expect(page.getByTestId("composer-send")).toHaveText("Hold");
  await input(page).fill("held");
  await page.getByTestId("composer-send").click();
  await expect(input(page)).toHaveValue("");
  await input(page).fill("draft");
}
const notice = "Deleted your drafts and 1 unsent message for the old hub.";
const warning = (page: Page) => page.getByTestId("pairing-loss");

test("another hub at the same address gets nothing of the first", async ({
  page,
}) => {
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  await unsent(page, hub);
  hub.id = "hub-b";
  hub.mode = "up";
  await expect(page.getByTestId("pairing")).toContainText(
    "Pairing required for this hub",
    { timeout: 40_000 },
  );
  // It is said before the button, too.
  await expect(warning(page)).toHaveText(
    "Pairing with a different hub deletes your drafts and 1 unsent message.",
  );
  await pair(page, notice);
  await expect(input(page)).toHaveValue("");
  await page.reload();
  await expect(input(page)).toHaveValue("");
  await expect(page.getByTestId("composer-send")).not.toHaveText("Hold");
  expect(hub.sent).toEqual([]);
});

test("after a refusal, the same hub finds drafts and held messages", async ({
  page,
}) => {
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  // Data from before the hub was recorded is the paired hub's.
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          const tx = open.result.transaction("data", "readwrite");
          tx.objectStore("data").delete("hub");
          tx.oncomplete = () => {
            open.result.close();
            resolve();
          };
        };
      }),
  );
  await page.reload();
  await unsent(page, hub);
  hub.mode = "refuses";
  await expect(page.getByTestId("pairing")).toBeVisible({ timeout: 40_000 });
  hub.mode = "up";
  await expect(warning(page)).toHaveCount(0);
  await pair(page);
  await expect(input(page)).toHaveValue("draft");
  await expect.poll(() => hub.sent).toEqual(["hub-a: held"]);
});

test("stored data that no credential names is never sent", async ({ page }) => {
  const hub = fakeHub();
  await hub.serve(page);
  // What a deletion that failed could leave: a held message and no credential.
  await page.goto("/a/devbox/question");
  await expect(page.getByTestId("pairing")).toBeVisible();
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const open = indexedDB.open("hub-lit-v1", 1);
        open.onupgradeneeded = () => open.result.createObjectStore("data");
        open.onsuccess = () => {
          const tx = open.result.transaction("data", "readwrite");
          tx.objectStore("data").put(
            [
              {
                request: {
                  t: "send",
                  id: "1",
                  rid: "left-over-rid",
                  m: "devbox",
                  term: "question",
                  clientAt: Date.now(),
                  heldMs: 0,
                  kind: "text",
                  aim: {
                    conv: "claude/fixture",
                    lastPrompt: null,
                    dialog: null,
                  },
                  payload: { text: "left over" },
                },
                label: "left over",
                createdAt: Date.now(),
                state: "held",
                wasOffline: true,
              },
            ],
            "pending",
          );
          tx.oncomplete = () => {
            open.result.close();
            resolve();
          };
        };
      }),
  );
  await page.getByLabel("Code", { exact: true }).fill("K7QF-3MZD");
  await expect(warning(page)).toHaveText(
    "Pairing with a different hub deletes 1 unsent message.",
  );
  await pair(page, "Deleted 1 unsent message for the old hub.");
  await expect(input(page)).toBeVisible();
  await expect(page.getByTestId("composer-send")).not.toHaveText("Hold");
  expect(hub.sent).toEqual([]);
});

test("a tab holding the first hub's data reloads instead of sending it to the next", async ({
  context,
  page,
}) => {
  const first = fakeHub(),
    second = fakeHub();
  await first.serve(page);
  await page.goto("/");
  await pair(page);
  const other = await context.newPage();
  await second.serve(other);
  await other.goto("/");
  await expect(other.getByTestId("app-ready")).toBeVisible();
  await unsent(page, first);
  // The other tab finds the next hub and pairs with it, then the first tab reaches it.
  second.id = first.id = "hub-b";
  await second.socket!.close({ code: 1001 });
  await page.evaluate(() => Object.assign(window, { before: true }));
  await pair(other, notice);
  first.mode = "up";
  await page.waitForFunction(() => !("before" in window), undefined, {
    timeout: 40_000,
  });
  await expect(input(page)).toHaveValue("");
  expect([...first.sent, ...second.sent]).toEqual([]);
});

for (const restarted of [false, true])
  test(`after pairing the same hub again, what it was already given isn't sent twice${restarted ? ", also after a restart" : ""}`, async ({
    page,
  }) => {
    const hub = fakeHub();
    // The first device's message is queued at the hub; a new device's is unknown to it.
    hub.answer = (m) =>
      m.t === "send" && hub.sent.length === 0
        ? {
            t: "send.state",
            re: m.id,
            rid: m.rid,
            version: 500,
            at: 1,
            state: "queued",
          }
        : m.t === "send.query"
          ? {
              t: "send.state",
              re: m.id,
              rid: m.rids![0],
              version: 0,
              at: 1,
              state: "none",
            }
          : undefined;
    await hub.serve(page);
    await page.goto("/");
    await pair(page);
    await page.goto("/a/devbox/question");
    await input(page).fill("run it");
    await page.getByTestId("composer-send").click();
    await expect(page.getByTestId("pending-message")).toContainText("Queued");
    hub.mode = "refuses";
    await hub.socket!.close({ code: 1001 });
    await expect(page.getByTestId("pairing")).toBeVisible({ timeout: 40_000 });
    if (restarted) {
      // Data from before the device was recorded, and the app opened anew.
      await page.evaluate(
        () =>
          new Promise<void>((resolve) => {
            const open = indexedDB.open("hub-lit-v1");
            open.onsuccess = () => {
              const tx = open.result.transaction("data", "readwrite");
              tx.objectStore("data").delete("hub");
              tx.objectStore("data").delete("device");
              tx.oncomplete = () => {
                open.result.close();
                resolve();
              };
            };
          }),
      );
      await page.reload();
      await expect(page.getByTestId("pairing")).toBeVisible();
    }
    hub.mode = "up";
    hub.device = "test-phone-2";
    hub.resumed.length = 0;
    await pair(page);
    await expect(page.getByTestId("send-refusal")).toContainText(
      "May still be waiting at the hub: this device was paired again.",
    );
    expect(hub.sent).toEqual(["hub-a: run it"]);
    expect(hub.resumed).toEqual([0]);
    // The user can still send it.
    page.once("dialog", (dialog) => dialog.accept());
    await page.getByTestId("send-again").click();
    await expect
      .poll(() => hub.sent)
      .toEqual(["hub-a: run it", "hub-a: run it"]);
  });

test("data whose hub can't be written down is left alone", async ({ page }) => {
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  await unsent(page, hub);
  await expect.poll(() => kept(page)).toContain("held");
  // Data from before the hub was recorded, at the first start after the update.
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          const tx = open.result.transaction("data", "readwrite");
          tx.objectStore("data").delete("hub");
          tx.oncomplete = () => {
            open.result.close();
            resolve();
          };
        };
      }),
  );
  // The storage is full just then, for one write.
  await page.addInitScript(() => {
    const put = IDBObjectStore.prototype.put;
    let full = true;
    IDBObjectStore.prototype.put = function (value, key) {
      const request = put.call(this, value, key);
      if (key === "hub" && full) {
        full = false;
        this.transaction.abort();
      }
      return request;
    };
  });
  await page.reload();
  await expect(page.getByText("Couldn't save on this device.")).toBeVisible();
  expect(await kept(page)).toContain("held");
  expect(await kept(page)).toContain("draft");
  // Nor can this page pair with another hub, which the next start would give the data to.
  hub.id = "hub-b";
  hub.mode = "up";
  await expect(page.getByTestId("pairing")).toBeVisible({ timeout: 40_000 });
  await page.getByLabel("Code", { exact: true }).fill("K7QF-3MZD");
  await page.getByLabel("Device name").fill("Test phone");
  await page.getByRole("button", { name: "Pair", exact: true }).click();
  await expect(page.getByTestId("pairing")).toContainText(
    "Couldn't save on this device.",
  );
  await expect(page.getByRole("heading", { name: "Paired." })).toHaveCount(0);
  expect(hub.sent).toEqual([]);
});

test("after pairing again, what had no answer is unconfirmed and Stop works", async ({
  page,
}) => {
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  await page.goto("/a/devbox/worker-working");
  await input(page).fill("run it");
  await page.getByTestId("composer-send").click();
  await expect.poll(() => hub.sent.length).toBe(1);
  const stop = page.getByTitle("Stop: sends Esc to the agent");
  await expect(stop).toHaveText("Stop");
  await page.waitForTimeout(700);
  await stop.click();
  await expect(stop).toHaveText("Stopping…");
  await expect.poll(() => hub.sent.length).toBe(2);
  hub.mode = "refuses";
  await hub.socket!.close({ code: 1001 });
  await expect(page.getByTestId("pairing")).toBeVisible({ timeout: 40_000 });
  hub.mode = "up";
  hub.device = "test-phone-2";
  await pair(page);
  await expect(page.getByTestId("send-refusal")).toContainText(
    "May not have arrived: this device was paired again.",
  );
  await expect(stop).toHaveText("Stop");
  expect(hub.sent.length).toBe(2);
});

const blocked =
  "Still deleting saved data. Close any other noclip tab or window.";
const failed = "Couldn't delete saved data. Close noclip and open it again.";
/** What the phone holds: the database's entries and the draft journal. */
const stored = (page: Page) =>
  page.evaluate(async () => {
    const names = (await indexedDB.databases()).map((db) => db.name);
    let entries: IDBValidKey[] = [];
    if (names.includes("hub-lit-v1"))
      entries = await new Promise((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        // Deleted since it was listed: opening it would make an empty one.
        open.onupgradeneeded = () => {
          open.transaction!.abort();
          resolve([]);
        };
        open.onsuccess = () => {
          const all = open.result
            .transaction("data")
            .objectStore("data")
            .getAllKeys();
          all.onsuccess = () => {
            open.result.close();
            resolve(all.result);
          };
        };
      });
    return {
      entries,
      journal: localStorage.getItem("hub-lit-draft-recovery"),
    };
  });
const nothing = { entries: [], journal: null };
async function unpair(page: Page, prepare?: () => Promise<void>) {
  await page.goto("/settings");
  await prepare?.();
  page.once("dialog", (dialog) => dialog.accept());
  await page.getByRole("button", { name: "Unpair this device" }).click();
}

test("unpairing closes notifications and stops the other pages", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["notifications"]);
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  await page.goto("/a/devbox/question");
  await input(page).fill("draft");
  const other = await context.newPage();
  await hub.serve(other);
  await other.goto("/a/devbox/question");
  await expect(input(other)).toHaveValue("draft");
  const shown = () =>
    page.evaluate(async () => {
      const registration = await navigator.serviceWorker.getRegistration();
      return (await registration?.getNotifications())?.length;
    });
  await page.evaluate(async () => {
    await navigator.serviceWorker.register("/sw.js");
    const registration = await navigator.serviceWorker.ready;
    await registration.showNotification("api needs you", { body: "go test" });
  });
  await expect.poll(shown).toBe(1);
  await unpair(page);
  await expect(page.getByRole("alert")).toContainText(
    "This device was unpaired",
  );
  await expect(other.getByTestId("pairing")).toBeVisible();
  await expect.poll(() => stored(page)).toEqual(nothing);
  expect((await shown()) ?? 0).toBe(0);
});

test("a deletion that failed is finished before anything is paired", async ({
  page,
}) => {
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  await unsent(page, hub);
  const breakDeleting = () => {
    const real = IDBFactory.prototype.deleteDatabase;
    IDBFactory.prototype.deleteDatabase = function (name: string) {
      if (name !== "hub-lit-v1") return real.call(this, name);
      const request = {} as IDBOpenDBRequest;
      setTimeout(() => request.onerror?.(new Event("error")));
      return request;
    };
  };
  await unpair(page, () => page.evaluate(breakDeleting));
  await expect(page.getByRole("alert")).toHaveText(failed);
  // It still fails when the app opens again, so there is one more thing to say.
  await page.addInitScript(
    `if (!sessionStorage.getItem("works")) (${breakDeleting})()`,
  );
  await page.goto("/");
  const stuck = `${failed} If that doesn't help, clear this site's data in your browser's settings.`;
  await expect(page.getByRole("alert")).toHaveText(stuck);
  await page.getByLabel("Code", { exact: true }).fill("K7QF-3MZD");
  await page.getByLabel("Device name").fill("Test phone");
  await page.getByRole("button", { name: "Pair", exact: true }).click();
  await expect(page.getByRole("button", { name: "Pair" })).toBeEnabled();
  await expect(page.getByRole("alert")).toHaveText(stuck);
  // The app opens again, where deleting works.
  await page.evaluate(() => sessionStorage.setItem("works", "1"));
  hub.id = "hub-b";
  hub.mode = "up";
  await page.goto("/a/devbox/question");
  await pair(page);
  await expect(input(page)).toHaveValue("");
  expect(hub.sent).toEqual([]);
});

test("a deletion that waits for another page says so, and finishes", async ({
  context,
  page,
}) => {
  const hub = fakeHub();
  await hub.serve(page);
  // A page that isn't the app, loaded before the service worker would answer for it.
  const holder = await context.newPage();
  await holder.route("**/holder", (route) =>
    route.fulfill({ contentType: "text/html", body: "<!doctype html>" }),
  );
  await holder.goto("/holder");
  await page.goto("/");
  await pair(page);
  await unsent(page, hub);
  hub.mode = "up";
  // A connection that doesn't close when asked to.
  await holder.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          Object.assign(window, { held: open.result });
          resolve();
        };
      }),
  );
  await unpair(page);
  await expect(page.getByRole("alert")).toHaveText(blocked);
  await holder.close();
  await expect(page.getByRole("alert")).toContainText(
    "This device was unpaired",
  );
  await expect.poll(() => stored(page)).toEqual(nothing);
});
test("a page that missed the end sends nothing it held", async ({
  context,
  page,
}) => {
  await page.addInitScript(() =>
    addEventListener("storage", (e) => e.stopImmediatePropagation(), true),
  );
  const first = fakeHub(),
    second = fakeHub();
  await first.serve(page);
  await page.goto("/");
  await pair(page);
  const other = await context.newPage();
  await second.serve(other);
  await unsent(page, first);
  // The second page unpairs without a connection, so it sends nothing of the first's.
  second.mode = "gone";
  await unpair(other);
  await expect.poll(() => stored(other)).toEqual(nothing);
  // The same hub again, so only the end tells the first page apart.
  second.mode = "up";
  await pair(other);
  await page.evaluate(() => Object.assign(window, { before: true }));
  first.mode = "up";
  await page.waitForFunction(() => !("before" in window), undefined, {
    timeout: 40_000,
  });
  await expect(input(page)).toHaveValue("");
  expect([...first.sent, ...second.sent]).toEqual([]);
});

test("a browser call that never answers doesn't stop unpairing or pairing", async ({
  page,
}) => {
  await page.addInitScript(() => {
    const never = () => new Promise<never>(() => {});
    ServiceWorkerRegistration.prototype.getNotifications = never;
    PushManager.prototype.getSubscription = never;
  });
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  await unsent(page, hub);
  hub.id = "hub-b";
  hub.mode = "up";
  await expect(page.getByTestId("pairing")).toBeVisible({ timeout: 40_000 });
  await pair(page, notice);
  await unpair(page);
  // Three seconds for the browser and two for this hub, which says nothing.
  await expect(page.getByRole("alert")).toContainText(
    "This device was unpaired",
    { timeout: 10_000 },
  );
  await expect.poll(() => stored(page)).toEqual(nothing);
  await pair(page);
});

test("unpairing lets a page that couldn't save pair again", async ({
  page,
}) => {
  const hub = fakeHub();
  await hub.serve(page);
  await page.goto("/");
  await pair(page);
  // Data from before the hub was recorded, and storage that is full at the start.
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const open = indexedDB.open("hub-lit-v1");
        open.onsuccess = () => {
          const tx = open.result.transaction("data", "readwrite");
          tx.objectStore("data").delete("hub");
          tx.oncomplete = () => {
            open.result.close();
            resolve();
          };
        };
      }),
  );
  await page.addInitScript(() => {
    const put = IDBObjectStore.prototype.put;
    let full = true;
    IDBObjectStore.prototype.put = function (value, key) {
      const request = put.call(this, value, key);
      if (key === "hub" && full) {
        full = false;
        this.transaction.abort();
      }
      return request;
    };
  });
  const warning = page.getByText("Couldn't save on this device.");
  await unpair(page, () => expect(warning).toBeVisible());
  await expect(page.getByRole("alert")).toContainText(
    "This device was unpaired",
  );
  await expect.poll(() => stored(page)).toEqual(nothing);
  await pair(page);

  await expect(warning).toHaveCount(0);
});

for (const answers of [true, false])
  test(`unpairing tells the hub, ${answers ? "and its answer starts no second deletion" : "and goes on if it says nothing"}`, async ({
    page,
  }) => {
    await page.addInitScript(() => {
      const remove = IDBFactory.prototype.deleteDatabase;
      IDBFactory.prototype.deleteDatabase = function (name: string) {
        if (name === "hub-lit-v1")
          sessionStorage.setItem(
            "deletions",
            `${sessionStorage.getItem("deletions") ?? ""}x`,
          );
        return remove.call(this, name);
      };
      // Slow, so that a deletion begun by the hub's close would be over before Unpair's own.
      const keys = CacheStorage.prototype.keys;
      CacheStorage.prototype.keys = async function () {
        await new Promise((resolve) => setTimeout(resolve, 1000));
        return keys.call(this);
      };
    });
    const hub = fakeHub();
    const revoked: string[] = [];
    hub.answer = (m) => {
      if (m.t !== "devices.revoke") return;
      revoked.push(m.device!);
      if (!answers) return;
      // As the hub does: it answers, revokes and closes.
      setTimeout(() => void hub.socket!.close({ code: 4403 }), 50);
      return { t: "ok", re: m.id };
    };
    await hub.serve(page);
    await page.goto("/");
    await pair(page);
    await unpair(page);
    await expect(page.getByRole("alert")).toContainText(
      "This device was unpaired",
    );
    await expect.poll(() => stored(page)).toEqual(nothing);
    expect(revoked).toEqual(["test-phone"]);
    // Past Unpair's own deletion, which the slowed cache call holds back by a second.
    await page.waitForTimeout(2000);
    expect(await page.evaluate(() => sessionStorage.getItem("deletions"))).toBe(
      "x",
    );
    hub.answer = undefined;
    await pair(page);
  });

for (const hangs of [false, true])
  test(`unpairing goes on when the credential read ${hangs ? "never answers" : "fails"}`, async ({
    page,
  }) => {
    const hub = fakeHub();
    const revoked: string[] = [];
    hub.answer = (m) => {
      if (m.t === "devices.revoke") revoked.push(m.device!);
      return undefined;
    };
    await hub.serve(page);
    await page.goto("/");
    await pair(page);
    const connected = hub.resumed.length;
    await unpair(page, async () => {
      // The app reads the credential to connect: break it only after that.
      await expect.poll(() => hub.resumed.length).toBeGreaterThan(connected);
      await page.evaluate((hangs) => {
        const real = IDBFactory.prototype.open;
        IDBFactory.prototype.open = function (name: string, version?: number) {
          if (name !== "hub-client") return real.call(this, name, version);
          const request = {} as IDBOpenDBRequest;
          if (!hangs) setTimeout(() => request.onerror?.(new Event("error")));
          return request;
        };
      }, hangs);
    });
    await expect(page.getByRole("alert")).toContainText(
      "This device was unpaired",
      { timeout: 15_000 },
    );
    await expect.poll(() => stored(page)).toEqual(nothing);
    // Without its ID there is nothing to tell the hub.
    expect(revoked).toEqual([]);
  });

test("Unpair in a page that missed the end leaves the newer pairing alone", async ({
  context,
  page,
}) => {
  await page.addInitScript(() =>
    addEventListener("storage", (e) => e.stopImmediatePropagation(), true),
  );
  const first = fakeHub(),
    second = fakeHub();
  const told: string[] = [];
  first.answer = (m) => {
    if (m.t === "devices.revoke" || m.t === "push.unsubscribe") told.push(m.t);
    return undefined;
  };
  await first.serve(page);
  await page.goto("/");
  await pair(page);
  await page.goto("/settings");
  // Another page unpairs, pairs with a different hub and holds a message for it.
  const other = await context.newPage();
  await second.serve(other);
  await other.goto("/");
  await unpair(other);
  await expect.poll(() => stored(other)).toEqual(nothing);
  second.id = "hub-b";
  second.device = "test-phone-2";
  await pair(other);
  await unsent(other, second);
  await expect.poll(() => kept(other)).toContain("held");
  first.id = "hub-b";
  // All pages share one push subscription, which is now the newer pairing's.
  await page.evaluate(() => {
    Object.assign(window, { before: true });
    const subscription = {
      endpoint: "https://push.invalid/newer",
      unsubscribe: async () => {
        sessionStorage.setItem("unsubscribed", "yes");
        return true;
      },
    };
    ServiceWorkerContainer.prototype.getRegistration = async () =>
      ({
        pushManager: { getSubscription: async () => subscription },
      }) as unknown as ServiceWorkerRegistration;
  });
  page.once("dialog", (dialog) => dialog.accept());
  await page.getByRole("button", { name: "Unpair this device" }).click();
  await page.waitForFunction(() => !("before" in window));
  expect(await kept(other)).toContain("held");
  expect(await kept(other)).toContain("draft");
  expect(told).toEqual([]);
  expect(
    await page.evaluate(() => sessionStorage.getItem("unsubscribed")),
  ).toBeNull();
});
