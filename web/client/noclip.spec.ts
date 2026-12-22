import { test as baseTest, expect } from "../shared/browser-test.ts";
import type { LaunchOptions } from "@playwright/test";
import { spawn, execFileSync } from "node:child_process";
import type { ChildProcess } from "node:child_process";
import { copyFileSync, cpSync, mkdtempSync, mkdirSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import type { ClientMessage } from "../shared/protocol.ts";

const test = baseTest.extend<{}, { launchOptions: LaunchOptions }>({
  launchOptions: [async ({ launchOptions }, use) => {
    // Full Chromium needs a writable crashpad directory in restricted environments.
    // Keep Bazel's browser XDG files in its test tmpdir, separate from short sockets.
    const config = mkdtempSync(resolve(process.env.TEST_TMPDIR ?? tmpdir(), "hcb-"));
    try {
      await use({ ...launchOptions, env: { ...process.env, XDG_CONFIG_HOME: config, XDG_CACHE_HOME: config } });
    } finally { rmSync(config, { recursive: true, force: true }); }
  }, { scope: "worker" }],
});

let root: string, base: string, binary: string, socket: string, socketDir: string;
let hub: ChildProcess | undefined;
let env: NodeJS.ProcessEnv;
let logs = "";
const repo = resolve(import.meta.dirname, "../..");
function admin(command: string[]) {
  return JSON.parse(execFileSync(binary, ["--admin", socket, ...command], { env, encoding: "utf8", timeout: 5000 }));
}
async function cleanup() {
  if (hub && hub.exitCode === null) {
    const exited = new Promise<void>(r => hub!.once("exit", () => r()));
    const pid = hub.pid!;
    process.kill(pid, "SIGTERM");
    const timer = setTimeout(() => { try { process.kill(pid, "SIGKILL"); } catch {} }, 5000);
    await exited; clearTimeout(timer);
  }
  if (root) rmSync(root, { recursive: true, force: true });
  if (socketDir && socketDir !== root) rmSync(socketDir, { recursive: true, force: true });
}
test.beforeAll(async () => {
  test.setTimeout(120_000);
  const hubBinary = process.env.NOCLIP_BIN;
  if (!hubBinary) throw Error("Run this suite with bazel test //web/client:e2e_test");
  binary = hubBinary;
  // HOME/XDG stay in TEST_TMPDIR; only the Unix socket needs a short /tmp path.
  root = mkdtempSync(resolve(process.env.TEST_TMPDIR ?? tmpdir(), "hc-"));
  socketDir = process.env.NOCLIP_TEST_SOCKET_ROOT ? mkdtempSync(resolve(process.env.NOCLIP_TEST_SOCKET_ROOT, "hcs-")) : root;
  try {
    for (const dir of ["home", "config", "state", "runtime", "bin"]) mkdirSync(resolve(root, dir), { mode: 0o700 });
    env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("HERDR_") && !["HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "XDG_DATA_HOME"].includes(key)));
    Object.assign(env, { HOME: resolve(root, "home"), XDG_CONFIG_HOME: resolve(root, "config"), XDG_STATE_HOME: resolve(root, "state"), XDG_RUNTIME_DIR: resolve(root, "runtime"), XDG_CACHE_HOME: resolve(root, "cache"), XDG_DATA_HOME: resolve(root, "data"),
      PATH: `${root}/bin:${process.env.PATH}` });
    // Disable discovery outside this fixture. The coordinator fixture drives only local agents.
    writeFileSync(resolve(root, "bin/herdr"), "#!/bin/sh\nexit 1\n", { mode: 0o700 });
    const coordinator = resolve(root, "bin/coordinator");
    const change = resolve(root, "change-status");
    writeFileSync(
      coordinator,
      `#!${process.execPath}
const { createHash } = require("node:crypto");
const { existsSync, readFileSync } = require("node:fs");
const { createInterface } = require("node:readline");
const buildId = createHash("sha256").update(readFileSync(__filename)).digest("hex");
const arch = process.arch === "x64" ? "linux/amd64" : "linux/arm64";
const replies = createInterface({ input: process.stdin });
const send = frame => console.log(JSON.stringify(frame));
let timer;
replies.on("line", line => {
  const { id, method } = JSON.parse(line);
  if (method === "hello") {
    send({ id, result: { build_id: buildId, arch, protocol: 3, herdr: { running: true, protocol: 22 } } });
  } else if (method === "agents.watch") {
    const agent = { terminal: "t1", agent: "claude", label: "Regression agent", status: "idle", stateSeq: 1 };
    send({ stream: id, seq: 1, data: { type: "snapshot", agents: [agent] } });
    timer = setInterval(() => {
      if (!existsSync(${JSON.stringify(change)})) return;
      clearInterval(timer);
      send({ stream: id, seq: 2, data: { type: "agent", agent: { ...agent, status: "working", stateSeq: 2 } } });
    }, 25);
  } else if (method === "cancel") {
    clearInterval(timer);
  } else {
    send({ id, error: { code: "method", message: "unexpected fixture request" } });
  }
});
replies.on("close", () => clearInterval(timer));
`,
      { mode: 0o700 },
    );
    socket = resolve(socketDir, "a.sock");
    const config = resolve(root, "noclip.toml");
    const port = Number(process.env.NOCLIP_CLIENT_PORT ?? 0);
    writeFileSync(
      config,
      `dev = true\nlisten = "127.0.0.1:${port}"\npublic_url = "http://127.0.0.1:${port}"\n`,
    );
    const assets = resolve(root, "assets");
    const lit = resolve(repo, "web/lit/dist");
    cpSync(resolve(repo, "web/client/dist"), assets, { recursive: true });
    cpSync(resolve(lit, "assets"), resolve(assets, "assets"), {
      recursive: true,
    });
    for (const file of ["index.html", "icon.svg", "manifest.webmanifest"]) {
      const name = file === "index.html" ? "lit.html" : file;
      for (const suffix of ["", ".gz", ".br"])
        copyFileSync(resolve(lit, file + suffix), resolve(assets, name + suffix));
    }
    hub = spawn(
      binary,
      [
        "serve",
        "--config",
        config,
        "--admin",
        socket,
        "--state",
        resolve(root, "noclip-state"),
        "--coord",
        coordinator,
        "--assets",
        assets,
      ],
      {
        env,
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    hub.stdout!.on("data", b => { logs += String(b); }); hub.stderr!.on("data", b => { logs += String(b); });
    let ready = false;
    for (let i = 0; i < 100; i++) {
      if (hub.exitCode !== null) throw Error(logs);
      try { base = `http://${admin(["doctor"]).listen}`; if ((await fetch(`${base}/v1/meta`)).ok) { ready = true; break; } } catch {}
      await delay(50);
    }
    if (!ready) throw Error(`noclip failed to start: ${logs}`);
  } catch (e) { await cleanup(); throw e; }
});
test.afterAll(cleanup);

test("real hub upsert-only delta updates the agent list without page errors", async ({
  page,
}) => {
  const errors: Error[] = [];
  const deltas: unknown[] = [];
  const welcomes: unknown[] = [];
  const auths: unknown[] = [];
  page.on("pageerror", (error) => errors.push(error));
  page.on("websocket", (ws) => {
    ws.on("framereceived", (frame) => {
      const message = JSON.parse(String(frame.payload));
      if (message.t === "agents.delta") deltas.push(message);
      if (message.t === "welcome") welcomes.push(message);
    });
    ws.on("framesent", (frame) => {
      const message = JSON.parse(String(frame.payload));
      if (message.t === "auth") auths.push(message);
    });
  });
  try {
    const [script] = await Promise.all([
      page.waitForResponse(response => response.request().resourceType() === "script"),
      page.goto(`${base}/lit.html`),
    ]);
    expect(script.headers()["content-encoding"]).toBe("br");
    await page.getByLabel("Code", { exact: true }).fill(admin(["pair"]).code);
    await page.getByRole("button", { name: "Pair", exact: true }).click();
    await page.getByRole("button", { name: "Continue", exact: true }).click();
    const row = page
      .getByTestId("agent-row")
      .filter({ hasText: "Regression agent" });
    await expect(row).toContainText("Idle");
    // This hub listens on TCP, so it runs no boxes and says why (api.md §2.9).
    expect(auths.at(-1)).toMatchObject({ proto: 3 });
    expect(welcomes.at(-1)).toMatchObject({
      boxes: { sendVersion: 0, off: expect.stringContaining("unix: socket") },
    });
    // Existing installs must reopen the databases used by the previous shell.
    expect(await page.evaluate(async () => (await indexedDB.databases()).map(({ name }) => name).sort())).toEqual([
      "hub-client",
      "hub-lit-v1",
    ]);
    writeFileSync(resolve(root, "change-status"), "");
    await expect
      .poll(() => deltas)
      .toContainEqual(
        expect.objectContaining({
          upsert: [expect.objectContaining({ term: "t1", status: "working" })],
        }),
      );
    await expect(row).toContainText("Working");
    expect(deltas).toContainEqual(expect.objectContaining({ remove: [] }));
  } finally {
    expect(errors).toEqual([]);
  }
});

test("real hub pairs, authenticates, resumes after drop, rejects bad signatures and clears revoked IndexedDB", async ({ page }) => {
  const outbound: ClientMessage[] = [];
  page.on("websocket", ws => ws.on("framesent", frame => { outbound.push(JSON.parse(String(frame.payload))); }));
  await page.goto(base);
  const code: string = admin(["pair"]).code;
  await page.evaluate(code => window.clientHarness.pair(code, "Chromium test phone"), code);
  await page.reload(); // CryptoKeys must survive an IndexedDB structured clone and reload.
  expect(await page.evaluate(async () => {
    const cred = await window.clientHarness.credentials.load();
    const db = await new Promise<IDBDatabase>((resolve, reject) => {
      const request = indexedDB.open("hub-client", 2);
      request.onsuccess = () => resolve(request.result);
      request.onerror = () => reject(request.error);
    });
    const storedDevice = await new Promise<string>((resolve, reject) => {
      const request = db.transaction("cred").objectStore("cred").get("singleton");
      request.onsuccess = () => resolve(request.result?.deviceId);
      request.onerror = () => reject(request.error);
    });
    db.close();
    if (!storedDevice || storedDevice !== cred?.deviceId) return false;
    try { await crypto.subtle.exportKey("pkcs8", cred!.keyPair.privateKey); return false; } catch { return cred!.keyPair.privateKey.extractable === false; }
  })).toBe(true);
  await page.evaluate(() => window.clientHarness.connect());
  await expect.poll(() => page.evaluate(() => window.clientHarness.messages.map(m => m.t))).toContain("agents.snapshot");
  expect(await page.evaluate(() => window.clientHarness.messages[0]?.t)).toBe("welcome");
  await page.evaluate(() => window.clientHarness.drop());
  await expect.poll(() => page.evaluate(() => window.clientHarness.messages.filter(m => m.t === "welcome").length)).toBe(2);
  await expect.poll(() => outbound.filter(m => m.t === "resume").length).toBe(2);
  expect(outbound.filter(m => m.t === "resume")[1]).toMatchObject({ agents: { v: expect.any(Number), epoch: expect.any(String) } });
  expect(await page.evaluate(() => window.clientHarness.messages.filter(m => m.t === "agents.snapshot").length)).toBe(1);
  await page.evaluate(() => window.clientHarness.connect(true));
  await expect.poll(() => page.evaluate(() => window.clientHarness.health.at(-1))).toMatchObject({ state: "pairing", closeCode: 4401 });
  expect(await page.evaluate(async () => !!(await window.clientHarness.credentials.load()))).toBe(true);
  await page.evaluate(() => window.clientHarness.connect());
  await expect.poll(() => page.evaluate(() => window.clientHarness.messages.filter(m => m.t === "welcome").length)).toBe(3);
  await page.evaluate(async () => {
    for (const name of ["hub-lit-v1", "hub-extra"]) {
      const db = await new Promise<IDBDatabase>(resolve => { const r = indexedDB.open(name, 1); r.onsuccess = () => resolve(r.result); });
      db.close();
    }
    const cred = await window.clientHarness.credentials.load();
    window.clientHarness.send({ t: "devices.revoke", id: "revoke", device: cred!.deviceId });
  });
  await expect.poll(() => page.evaluate(() => window.clientHarness.health.at(-1))).toMatchObject({ state: "revoked", closeCode: 4403 });
  expect(await page.evaluate(() => indexedDB.databases())).toEqual([]);
  expect(await page.evaluate(() => window.clientHarness.credentials.load())).toBeUndefined();
});

test("CDP delivers push, worker shows/resolves notifications and navigates to the exact deep link under CSP", async ({ page, context }) => {
  await page.addInitScript(() => {
    const target = window as unknown as { pushEntries: unknown[] };
    target.pushEntries = [];
    navigator.serviceWorker?.addEventListener("message", event => { if (event.data?.t === "push.open") target.pushEntries.push(event.data); });
  });
  await context.grantPermissions(["notifications"], { origin: base });
  const cdp = await context.newCDPSession(page);
  let registrationId: string | undefined;
  cdp.on("ServiceWorker.workerVersionUpdated", ({ versions }) => {
    for (const v of versions) if (v.scriptURL === `${base}/sw.js` && v.status === "activated") registrationId = v.registrationId;
  });
  await cdp.send("ServiceWorker.enable");
  await page.goto(base);
  expect((await page.request.get(`${base}/sw.js`)).headers()["content-security-policy"]).toContain("script-src 'self'");
  await page.evaluate(() => window.clientHarness.registerWorker());
  await expect.poll(() => registrationId).toBeTruthy();
  const url = "/a/local/t7?s=claude%2Fsession&d=dlg_test&turn=42";
  const payload = { v: 1, type: "needs_you", tag: "agent:local:t7", title: "Approval needed", body: "Review command", url, badge: 1, resolved: [], ask: { id: "dlg_test", hash: "abc", options: [{ n: "1", label: "Yes" }] } };
  const worker = context.serviceWorkers().find(w => w.url() === `${base}/sw.js`)!;
  const deliver = async (data: unknown) => {
    // CDP acknowledges enqueueing, not completion of the push event. Wait for
    // the real handler's waitUntil promise before querying notifications: an
    // overlapping getNotifications can prune a just-written notification using
    // an earlier snapshot of the browser's displayed notifications.
    await worker.evaluate(() => {
      const scope = globalThis as unknown as { pushFinished: Promise<unknown> };
      scope.pushFinished = new Promise((resolve, reject) => {
        const prototype = ExtendableEvent.prototype;
        const waitUntil = prototype.waitUntil;
        prototype.waitUntil = function(promise) {
          waitUntil.call(this, promise);
          if (this.type === "push") {
            prototype.waitUntil = waitUntil;
            Promise.resolve(promise).then(resolve, reject);
          }
        };
      });
    });
    await cdp.send("ServiceWorker.deliverPushMessage", { origin: base, registrationId: registrationId!, data: JSON.stringify(data) });
    await worker.evaluate(() => (globalThis as unknown as { pushFinished: Promise<unknown> }).pushFinished);
  };
  const notifications = () => page.evaluate(async () => (await (await navigator.serviceWorker.ready).getNotifications()).map(n => ({ title: n.title, tag: n.tag, data: n.data })));
  await deliver({ ...payload, tag: "agent:local:old" });
  await expect.poll(notifications).toHaveLength(1);
  await deliver({ ...payload, resolved: ["agent:local:old"] });
  await expect.poll(notifications).toEqual([{ title: payload.title, tag: payload.tag, data: { ...payload, resolved: ["agent:local:old"], url: base + url } }]);
  // Script-built events lack user activation. Unit tests prove real focus/open behavior;
  // here only the gesture-requiring focus call is replaced, while navigation/storage run.
  await worker.evaluate(async () => {
    const scope = globalThis as unknown as ServiceWorkerGlobalScope;
    const notification = (await scope.registration.getNotifications())[0]!;
    const matchAll = scope.clients.matchAll.bind(scope.clients);
    scope.clients.matchAll = (async () => (await matchAll({ type: "window", includeUncontrolled: true })).map(client => ({
      url: client.url, focus: async () => client, navigate: (url: string) => client.navigate(url), postMessage: (data: unknown) => client.postMessage(data),
    }))) as unknown as typeof scope.clients.matchAll;
    const tasks: Promise<unknown>[] = [];
    const event = new NotificationEvent("notificationclick", { notification });
    Object.defineProperty(event, "waitUntil", { value: (promise: Promise<unknown>) => tasks.push(promise) });
    try { scope.dispatchEvent(event); await Promise.all(tasks); }
    finally { scope.clients.matchAll = matchAll; }
  });
  await expect(page).toHaveURL(base + url);
  await expect.poll(() => page.evaluate(() => !!window.clientHarness)).toBe(true);
  await expect.poll(() => page.evaluate(() => (window as unknown as { pushEntries: unknown[] }).pushEntries)).toContainEqual({ t: "push.open", url: base + url, ask: payload.ask });
  expect(await page.evaluate(() => window.clientHarness.consumePushOpen())).toEqual({ t: "push.open", url: base + url, ask: payload.ask });
  expect(await page.evaluate(() => window.clientHarness.consumePushOpen())).toBeUndefined();
  await context.setOffline(true);
  await page.reload();
  expect(await page.evaluate(() => !!window.clientHarness)).toBe(true);
  await context.setOffline(false);
});

test("fresh deep links load without a worker, then cached navigation paints with the hub stalled", async ({ page }) => {
  const response = await page.goto(base + "/a/local/t7?d=dlg_first");
  expect(response?.status()).toBe(200); expect(response?.headers()["cache-control"]).toBe("no-store");
  expect(response?.headers()["content-encoding"]).toBe("br");
  expect(await page.evaluate(() => !!window.clientHarness)).toBe(true);
  await page.evaluate(() => window.clientHarness.registerWorker()); await page.reload();
  expect(await page.evaluate(async () => (await caches.match("/"))?.headers.get("content-encoding"))).toBe("br");
  process.kill(hub!.pid!, "SIGSTOP");
  try {
    await page.goto(base + "/a/local/t8?d=dlg_cached", { timeout: 3000 });
    expect(await page.evaluate(() => !!window.clientHarness)).toBe(true);
  } finally { process.kill(hub!.pid!, "SIGCONT"); }
  expect(await page.evaluate(async () => (await fetch("/v1/meta")).headers.get("content-type"))).toContain("application/json");
  expect(await page.evaluate(async () => !!(await caches.match("/v1/meta")))).toBe(false);
});

test("worker renewal persists replaces offline and sends push.subscribe after the next welcome", async ({ page, context }) => {
  await page.goto(base);
  const reply = await page.evaluate(code => window.clientHarness.pair(code, "Renewal phone"), admin(["pair"]).code as string);
  await page.evaluate(reply => window.clientHarness.pushState.save({ deviceId: reply.deviceId, vapidKey: reply.vapidKey }), reply);
  await page.evaluate(() => window.clientHarness.registerWorker());
  const worker = context.serviceWorkers().find(w => w.url() === `${base}/sw.js`)!;
  // A real push provider is unavailable here. Dispatch renewal with valid WebCrypto keys.
  const pending = await worker.evaluate(async () => {
    const scope = globalThis as unknown as ServiceWorkerGlobalScope;
    const key = await crypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
    const encode = (buffer: ArrayBuffer) => btoa(String.fromCharCode(...new Uint8Array(buffer))).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
    const subscription = { endpoint: "https://push.example.test/new", keys: { p256dh: encode(await crypto.subtle.exportKey("raw", key.publicKey)), auth: encode(crypto.getRandomValues(new Uint8Array(16)).buffer) } };
    const event = new ExtendableEvent("pushsubscriptionchange");
    const tasks: Promise<unknown>[] = [];
    Object.defineProperties(event, {
      oldSubscription: { value: { endpoint: "https://push.example.test/old" } },
      newSubscription: { value: { toJSON: () => subscription } },
      waitUntil: { value: (p: Promise<unknown>) => tasks.push(p) },
    });
    scope.dispatchEvent(event); await Promise.all(tasks);
    return { ...subscription, replaces: "https://push.example.test/old" };
  });
  expect(await page.evaluate(() => window.clientHarness.pushState.load())).toEqual({ deviceId: reply.deviceId, vapidKey: reply.vapidKey, pending });
  const outbound: ClientMessage[] = [];
  page.on("websocket", ws => ws.on("framesent", frame => outbound.push(JSON.parse(String(frame.payload)))));
  await page.evaluate(() => window.clientHarness.connect());
  await expect.poll(() => outbound.find(m => m.t === "push.subscribe")).toMatchObject(pending);
  await expect.poll(() => page.evaluate(() => window.clientHarness.pushState.load())).toEqual({ deviceId: reply.deviceId, vapidKey: reply.vapidKey, endpoint: pending.endpoint });
  // Providers may omit oldSubscription; keep using the acknowledged endpoint.
  await worker.evaluate(async pending => {
    const scope = globalThis as unknown as ServiceWorkerGlobalScope;
    const event = new ExtendableEvent("pushsubscriptionchange");
    const tasks: Promise<unknown>[] = [];
    Object.defineProperties(event, {
      newSubscription: { value: { endpoint: "https://push.example.test/newer", toJSON: () => ({ ...pending, endpoint: "https://push.example.test/newer" }) } },
      waitUntil: { value: (promise: Promise<unknown>) => tasks.push(promise) },
    });
    scope.dispatchEvent(event); await Promise.all(tasks);
  }, pending);
  await expect.poll(() => outbound.filter(m => m.t === "push.subscribe").at(-1)).toMatchObject({ endpoint: "https://push.example.test/newer", replaces: pending.endpoint });
  await expect.poll(() => page.evaluate(() => window.clientHarness.pushState.load())).toEqual({ deviceId: reply.deviceId, vapidKey: reply.vapidKey, endpoint: "https://push.example.test/newer" });
  const repaired = await page.evaluate(code => window.clientHarness.pair(code, "Re-paired phone"), admin(["pair"]).code as string);
  expect(repaired.deviceId).not.toBe(reply.deviceId);
  expect(await page.evaluate(() => window.clientHarness.pushState.load())).toEqual({ deviceId: repaired.deviceId, vapidKey: repaired.vapidKey, renew: true });
});
