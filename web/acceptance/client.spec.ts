import { test, expect } from "../shared/browser-test.ts";
import type { Page } from "@playwright/test";
import agents from "../shared/fixtures/agents.json" with { type: "json" };

async function pairing(page: Page) {
  await page.route("**/v1/meta", (route) =>
    route.fulfill({
      json: { hubId: "test-hub", version: 1, shell: "lit", vapidKey: "test" },
    }),
  );
  await page.goto("/a/devbox/permission?s=kept&turn=42");
  await expect(
    page.getByRole("heading", { name: "Pair this device" }),
  ).toBeVisible();
  await page.getByLabel("Code", { exact: true }).fill("k7qf3mzd");
  await expect(page.getByLabel("Code", { exact: true })).toHaveValue(
    "K7QF-3MZD",
  );
  await page.getByLabel("Device name").fill("Test phone");
}
for (const [code, status, wording] of [
  ["bad_code", 400, "Enter the eight-character pairing code"],
  ["expired", 400, "Code expired"],
  ["wrong_code", 400, "Code does not match"],
  ["exhausted", 400, "No tries remain"],
  ["rate_limited", 429, "Too many pairing requests"],
  ["bad_request", 400, "Invalid device name"],
  ["forbidden", 403, "This origin cannot pair"],
  ["internal", 500, "The hub could not complete pairing"],
] as const)
  test(`pairing screen explains ${code}`, async ({ page }) => {
    await page.route("**/v1/pair", (route) =>
      route.fulfill({
        status,
        headers: { "Retry-After": "10" },
        json: { code, tries_left: 2 },
      }),
    );
    await pairing(page);
    await page.getByRole("button", { name: "Pair", exact: true }).click();
    await expect(page.getByRole("alert")).toContainText(wording);
    await expect(page.getByRole("alert")).toContainText("2 tries left");
    await expect(page.getByRole("alert")).toContainText("10 seconds");
  });
test("pairing screen explains an unreachable hub", async ({ page }) => {
  await pairing(page);
  await page.route("**/v1/pair", (route) => route.abort("failed"));
  await page.getByRole("button", { name: "Pair", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("Can't reach the hub");
});
for (const closeCode of [4403, 4426])
  test(`pairing and signed session preserve the deep link; close ${closeCode} reaches its screen`, async ({
    page,
  }) => {
    if (closeCode === 4403)
      await page.addInitScript(() => {
        // Exercise the real push helper and worker with an isolated provider boundary.
        let permission: NotificationPermission = "default";
        let active: PushSubscription | null = null;
        Object.defineProperty(Notification, "permission", {
          configurable: true,
          get: () => permission,
        });
        Notification.requestPermission = async () => {
          permission = "granted";
          return permission;
        };
        PushManager.prototype.getSubscription = async () => active;
        PushManager.prototype.subscribe = async () => {
          active = {
            endpoint: "https://push.example.test/app",
            toJSON: () => ({
              endpoint: "https://push.example.test/app",
              keys: { p256dh: "public-key", auth: "auth-key" },
            }),
            unsubscribe: async () => {
              active = null;
              return true;
            },
          } as unknown as PushSubscription;
          return active;
        };
      });
    await pairing(page);
    let close: ((code: number) => void) | undefined;
    const sent: { t: string; sig?: string }[] = [];
    await page.routeWebSocket("**/v1/ws", (ws) => {
      close = (code) => ws.close({ code });
      ws.send(
        JSON.stringify({
          t: "hello",
          proto: 2,
          hubId: "test-hub",
          nonce: "test-nonce",
          now: Date.now(),
        }),
      );
      ws.onMessage((data) => {
        const m = JSON.parse(String(data));
        sent.push(m);
        if (m.t === "auth")
          ws.send(
            JSON.stringify({
              t: "welcome",
              device: { id: "test-phone", name: "Test phone" },
              epoch: "test",
              now: Date.now(),
              vapidKey: "test",
              limits: { textBytes: 16384, queuePerAgent: 8 },
              settings: { delays: { needsYouS: 20 } },
            }),
          );
        if (m.t === "resume")
          ws.send(JSON.stringify({ ...agents, epoch: "test" }));
        if (m.t === "push.subscribe" || m.t === "push.unsubscribe")
          ws.send(JSON.stringify({ t: "ok", re: m.id }));
        if (m.t === "devices.list")
          ws.send(
            JSON.stringify({
              t: "devices",
              re: m.id,
              devices: [
                {
                  id: "test-phone",
                  name: "Test phone",
                  current: true,
                  createdAt: 0,
                  lastSeen: 0,
                },
                {
                  id: "laptop",
                  name: "Work laptop",
                  current: false,
                  createdAt: 0,
                  lastSeen: 0,
                },
              ],
            }),
          );
      });
    });
    await page.route("**/v1/pair", async (route) => {
      expect(route.request().postDataJSON()).toMatchObject({
        code: "K7QF-3MZD",
        name: "Test phone",
        publicKey: expect.any(String),
      });
      await route.fulfill({
        json: { deviceId: "test-phone", hubId: "test-hub", vapidKey: "test" },
      });
    });
    await page.getByRole("button", { name: "Pair", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Paired." })).toBeVisible();
    await page
      .getByRole("button", {
        name: closeCode === 4403 ? "Turn on notifications" : "Continue",
        exact: true,
      })
      .click();
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await expect(page).toHaveURL(/permission\?s=kept&turn=42$/);
    expect(sent.filter((m) => m.t === "auth")).toHaveLength(1);
    expect(sent.find((m) => m.t === "auth")?.sig).toBeTruthy();
    expect(sent.filter((m) => m.t === "resume")).toHaveLength(1);
    if (closeCode === 4426) {
      // A second update for this exact shell must stay visible instead of reloading forever.
      await page.evaluate(() =>
        sessionStorage.setItem(
          `hub.shell-reload:${[...document.scripts].map((s) => s.src).join("|")}`,
          "1",
        ),
      );
      close!(4426);
      await expect(
        page.getByRole("heading", { name: "Updating noclip…" }),
      ).toBeVisible();
      await expect(page.getByRole("status")).toContainText(
        "The app and hub are still incompatible after reloading.",
      );
      return;
    }
    close!(4403);
    await expect(page.getByTestId("pairing")).toContainText(
      "This device was unpaired",
    );
    await expect(page).toHaveURL(/permission\?s=kept&turn=42$/);
    await page.getByLabel("Code", { exact: true }).fill("K7QF-3MZD");
    await page.getByLabel("Device name").fill("Test phone");
    await page.getByRole("button", { name: "Pair", exact: true }).click();
    await expect(page.getByRole("heading", { name: "Paired." })).toBeVisible();
    await page.getByRole("button", { name: "Continue", exact: true }).click();
    await expect(page.getByTestId("app-ready")).toBeVisible();
    await page.getByTestId("back-agents").click();
    await page.getByRole("button", { name: "Settings", exact: false }).click();
    await expect(page.locator("hub-settings")).toContainText(
      "Test phone · this device",
    );
    await expect(page.locator("hub-settings")).toContainText("Work laptop");
    page.on("dialog", (dialog) => dialog.accept());
    await page
      .getByRole("button", { name: "Turn off notifications", exact: true })
      .click();
    await expect(
      page.getByRole("button", { name: "Turn on notifications", exact: true }),
    ).toBeVisible();
    expect(sent.some((m) => m.t === "push.subscribe")).toBe(true);
    expect(sent.some((m) => m.t === "push.unsubscribe")).toBe(true);
    await page.getByRole("button", { name: "Revoke", exact: true }).click();
    expect(sent.some((m) => m.t === "devices.revoke")).toBe(true);
    await page.getByRole("button", { name: "Unpair this device" }).click();
    await expect(page.getByTestId("pairing")).toContainText(
      "This device was unpaired",
    );
    expect(
      await page.evaluate(() => localStorage.getItem("hub-lit-draft-recovery")),
    ).toBeNull();
  });

async function storePushCopy(page: Page, url: string, ask: unknown) {
  await page.evaluate(
    async ({ ask, url }) => {
      await new Promise<void>((resolve, reject) => {
        const r = indexedDB.open("hub-client", 2);
        r.onsuccess = () => {
          const tx = r.result.transaction("push-open", "readwrite");
          tx.objectStore("push-open").put(
            {
              t: "push.open",
              url,
              ask,
            },
            url,
          );
          tx.oncomplete = () => {
            r.result.close();
            resolve();
          };
          tx.onerror = () => reject(tx.error);
        };
      });
    },
    { ask, url },
  );
}

test("exact question push shows its subject while reconciling", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const ask = agents.agents.find(
    (a) => a.m === "devbox" && a.term === "permission",
  )!.ask!;
  const url = new URL("/a/devbox/permission?mock=1&turn=43", page.url()).href;
  await storePushCopy(page, url, {
    ...ask,
    source: "hook",
    inputSha: "digest",
    kind: "question",
    tool: { name: "AskUserQuestion", kind: "question" },
    title: "Question preview",
    subject: "Which fixture color?",
    options: [],
  });
  let release!: () => void;
  const stalled = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/fixtures/agents.json", async (route) => {
    await stalled;
    await route.fulfill({ json: agents });
  });
  try {
    await page.goto(url);
    const card = page.getByTestId("ask-card");
    await expect(card.locator(".ask-subject")).toHaveText(
      "Which fixture color?",
    );
    await expect(card.locator(".xs, .count")).toHaveCount(0);
  } finally {
    release();
  }
});

test("push copy paints inert before the hub and reconciles with live state", async ({
  page,
}) => {
  await page.goto("/?mock=1");
  await expect(page.getByTestId("app-ready")).toBeVisible();
  const ask = agents.agents.find(
    (a) => a.m === "devbox" && a.term === "permission",
  )!.ask!;
  const url = new URL("/a/devbox/permission?mock=1&turn=42", page.url()).href;
  await storePushCopy(page, url, { ...ask, title: "Notification preview" });
  let release!: () => void;
  const stalled = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/fixtures/agents.json", async (route) => {
    await stalled;
    await route.fulfill({ json: agents });
  });
  await page.goto(url);
  await expect(page.getByTestId("ask-card")).toContainText(
    "Notification preview",
  );
  await expect(page.getByTestId("ask-card")).toContainText(
    "Checking it’s still waiting",
  );
  await expect(page.getByTestId("ask-option").first()).toBeDisabled();
  release();
  await expect(page.getByTestId("ask-card")).toContainText(ask.title);
  await expect(page.getByTestId("ask-option").first()).toBeEnabled();
  expect(
    await page.evaluate(async () => {
      return new Promise((resolve) => {
        const r = indexedDB.open("hub-client", 2);
        r.onsuccess = () => {
          const tx = r.result.transaction("push-open");
          const q = tx.objectStore("push-open").get(location.href);
          q.onsuccess = () => {
            resolve(q.result);
            r.result.close();
          };
        };
      });
    }),
  ).toBeUndefined();
});

for (const operation of ["conv.open", "conv.before", "conv.fetch", "watch"])
  test(`connected ${operation} errors explain the read failure and offer Dismiss`, async ({
    page,
  }) => {
    await pairing(page);
    let emitWatchError: (() => void) | undefined;
    await page.routeWebSocket("**/v1/ws", (ws) => {
      const fail = (re?: string) =>
        ws.send(
          JSON.stringify({
            t: "err",
            ...(re ? { re } : {}),
            code: "too_large",
            msg: "too_large",
          }),
        );
      emitWatchError = () => fail();
      ws.send(
        JSON.stringify({
          t: "hello",
          proto: 2,
          hubId: "test-hub",
          nonce: "nonce",
          now: Date.now(),
        }),
      );
      ws.onMessage((data) => {
        const m = JSON.parse(String(data));
        if (m.t === "auth")
          ws.send(
            JSON.stringify({
              t: "welcome",
              device: { id: "test-phone", name: "Test phone" },
              epoch: "test",
              now: Date.now(),
              vapidKey: "test",
              limits: { textBytes: 16384, queuePerAgent: 8 },
              settings: { delays: { needsYouS: 20 } },
            }),
          );
        if (m.t === "resume")
          ws.send(JSON.stringify({ ...agents, epoch: "test" }));
        if (m.t === operation) fail(m.id);
      });
    });
    await page.route("**/v1/pair", (route) =>
      route.fulfill({
        json: { deviceId: "test-phone", hubId: "test-hub", vapidKey: "test" },
      }),
    );
    await page.getByRole("button", { name: "Pair", exact: true }).click();
    await page.getByRole("button", { name: "Continue", exact: true }).click();
    await expect(page.getByTestId("app-ready")).toBeVisible();
    if (operation === "watch") emitWatchError!();
    else
      await page.evaluate((t) => {
        const app = document.querySelector(
          "hub-app",
        ) as unknown as HTMLElement & {
          hub: { send: (message: unknown) => void };
        };
        app.hub.send({
          t,
          id: "read-error",
          m: "devbox",
          key: "claude/session",
          before: "position",
          handle: "handle",
        });
      }, operation);
    const error = page.locator(".app-error");
    await expect(error).toContainText(
      "This part of the conversation is too large to load.",
    );
    await expect(error).not.toContainText("too_large");
    await expect(error.getByRole("link", { name: "Open demo" })).toHaveCount(0);
    await error.getByRole("button", { name: "Dismiss" }).click();
    await expect(error).toHaveCount(0);
  });
