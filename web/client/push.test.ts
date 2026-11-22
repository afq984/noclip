import { test } from "node:test";
import assert from "node:assert/strict";
import { attachPush, enablePush } from "./push.ts";
import type { PushEnvironment, PushState } from "./push.ts";
import { cachedNavigation, notificationClick, showPush } from "./worker.ts";
import type { ClientMessage, HubMessage, Transport } from "../shared/protocol.ts";

const flush = () => new Promise<void>(resolve => setImmediate(resolve));
class Wire implements Transport {
  messages = new Set<(m: HubMessage) => void>();
  connections = new Set<(online: boolean) => void>();
  sent: ClientMessage[] = [];
  autoAck = true;
  connect() {}
  close() { for (const fn of this.connections) fn(false); }
  subscribe(fn: (m: HubMessage) => void) { this.messages.add(fn); return () => { this.messages.delete(fn); }; }
  onConnection(fn: (online: boolean) => void) { this.connections.add(fn); return () => { this.connections.delete(fn); }; }
  emit(m: HubMessage) { for (const fn of this.messages) fn(m); }
  send(m: ClientMessage) {
    this.sent.push(m);
    if (this.autoAck && "id" in m) queueMicrotask(() => this.emit({ t: "ok", re: m.id }));
  }
  welcome(vapidKey = "AQ") { this.emit({ t: "welcome", device: { id: "dev_a", name: "Phone" }, epoch: "e", now: 0, vapidKey,
    limits: { textBytes: 10, queuePerAgent: 1 }, settings: { delays: { needsYouS: 20 } } }); }
}
function setup() {
  const wire = new Wire(); const states = new Map<string, PushState>(); const operations: string[] = [];
  let deviceId = "dev_a", permission: NotificationPermission = "granted", serial = 0, failSubscribe = false;
  const subscription = (endpoint: string): PushSubscription => ({ endpoint,
    toJSON: () => ({ endpoint, keys: { p256dh: "pub", auth: "auth" } }),
    unsubscribe: async () => { operations.push("unsubscribe"); current = null; return true; },
  }) as unknown as PushSubscription;
  let current: PushSubscription | null = null;
  const registration = { pushManager: {
    getSubscription: async () => current,
    subscribe: async (options: PushSubscriptionOptionsInit) => {
      operations.push("subscribe"); assert.equal(options.userVisibleOnly, true);
      assert.ok(options.applicationServerKey instanceof Uint8Array);
      if (failSubscribe) throw Error("provider unavailable");
      current = subscription(`https://push.test/${++serial}`); return current;
    },
  } } as unknown as ServiceWorkerRegistration;
  const workers = Object.assign(new EventTarget(), { ready: Promise.resolve(registration), register: async (url: string) => {
    operations.push("register"); assert.equal(url, "/sw.js"); return registration;
  } });
  const env: PushEnvironment = {
    workers: workers as unknown as ServiceWorkerContainer,
    permission: () => permission,
    requestPermission: async () => { operations.push("permission"); return permission; },
    device: async () => ({ deviceId }),
    read: async id => structuredClone(states.get(id)),
    write: async state => { assert.equal(state.deviceId, deviceId); operations.push("write"); states.set(deviceId, structuredClone(state)); },
    acknowledge: async (expected, next) => {
      if (expected.deviceId === deviceId && JSON.stringify(states.get(deviceId)) === JSON.stringify(expected)) states.set(deviceId, structuredClone(next));
    },
  };
  return { env, wire, states, operations, workers,
    denied: () => { permission = "denied"; }, fail: (value: boolean) => { failSubscribe = value; },
    pair: (id: string) => { deviceId = id; states.clear(); states.set(id, { deviceId: id, vapidKey: "AQ", renew: true }); },
  };
}

test("enablePush asks permission, subscribes and waits for acknowledgement while retaining the endpoint", async () => {
  const s = setup(); s.wire.autoAck = false;
  let done = false; const enabling = enablePush(s.wire, "AQ", s.env).then(value => { done = true; return value; });
  await flush(); assert.equal(done, false); assert.equal(s.operations[0], "permission");
  const request = s.wire.sent[0]; assert.ok(request?.t === "push.subscribe");
  s.wire.emit({ t: "ok", re: request.id }); const sub = await enabling;
  assert.deepEqual(s.states.get("dev_a"), { deviceId: "dev_a", vapidKey: "AQ", endpoint: sub.endpoint });
  const denied = setup(); denied.denied(); await assert.rejects(enablePush(denied.wire, "AQ", denied.env), /permission/);
  assert.deepEqual(denied.operations, ["permission"]);
});

test("VAPID renewal records replaces before unsubscribe and survives a failed subscribe", async () => {
  const s = setup(); const original = await enablePush(s.wire, "AQ", s.env); s.operations.length = 0;
  s.fail(true); await assert.rejects(enablePush(s.wire, "Ag", s.env), /provider unavailable/);
  assert.ok(s.operations.indexOf("write") < s.operations.indexOf("unsubscribe"));
  assert.equal(s.states.get("dev_a")?.replaces, original.endpoint);
  s.fail(false); await enablePush(s.wire, "Ag", s.env);
  assert.equal((s.wire.sent.at(-1) as { replaces?: string }).replaces, original.endpoint);
  assert.equal(s.states.get("dev_a")?.vapidKey, "Ag");
});

test("push.changed during a pending flush is replayed and the newest welcome key wins", async t => {
  const s = setup(); s.wire.autoAck = false;
  const first = { endpoint: "https://push.test/first", keys: { p256dh: "pub", auth: "auth" } };
  s.states.set("dev_a", { deviceId: "dev_a", vapidKey: "AQ", pending: first });
  const errors: unknown[] = []; const detach = attachPush(s.wire, e => errors.push(e), s.env); t.after(() => { detach(); s.wire.close(); });
  s.wire.welcome(); await flush();
  const second = { ...first, endpoint: "https://push.test/second", replaces: first.endpoint };
  s.states.set("dev_a", { deviceId: "dev_a", vapidKey: "AQ", pending: second });
  s.workers.dispatchEvent(new MessageEvent("message", { data: { t: "push.changed" } }));
  const request = s.wire.sent[0]; assert.ok(request?.t === "push.subscribe"); s.wire.emit({ t: "ok", re: request.id });
  await flush(); assert.equal((s.wire.sent[1] as { endpoint: string }).endpoint, second.endpoint);
  s.wire.welcome("Ag"); s.wire.welcome("Aw");
  const next = s.wire.sent[1]; assert.ok(next?.t === "push.subscribe");
  s.wire.autoAck = true; s.wire.emit({ t: "ok", re: next.id }); await flush(); await flush();
  assert.equal(s.states.get("dev_a")?.vapidKey, "Aw"); assert.deepEqual(errors, []);
});

test("re-pairing registers a fresh browser subscription for the new device", async t => {
  const s = setup(); const old = await enablePush(s.wire, "AQ", s.env);
  s.pair("dev_b"); const detach = attachPush(s.wire, e => assert.fail(String(e)), s.env); t.after(detach);
  s.wire.welcome(); await flush(); await flush();
  const state = s.states.get("dev_b"); assert.equal(state?.deviceId, "dev_b");
  assert.ok(state?.endpoint); assert.notEqual(state.endpoint, old.endpoint);
  assert.ok(s.operations.includes("unsubscribe"));
});

test("push attachment tolerates browsers without serviceWorker", async () => {
  const s = setup(); s.env.workers = undefined;
  const detach = attachPush(s.wire, e => assert.fail(String(e)), s.env); s.wire.welcome(); await flush(); detach();
  assert.equal(s.wire.sent.length, 0);
  await assert.rejects(enablePush(s.wire, "AQ", s.env), /unavailable/);
});

function clickScope(kind: "cold" | "matching" | "navigate" | "uncontrolled") {
  const actions: string[] = []; const messages: unknown[] = []; const saved: unknown[] = [];
  const url = "https://hub.test/a/local/t7?d=dlg_1";
  const client = {
    url: kind === "matching" ? url : "https://hub.test/",
    focus: async () => { actions.push("focus"); return client; },
    navigate: async (destination: string) => { actions.push(`navigate:${destination}`); if (kind === "uncontrolled") throw new TypeError("uncontrolled"); return client; },
    postMessage: (value: unknown) => messages.push(value),
  };
  const scope = { location: { origin: "https://hub.test" }, clients: {
    matchAll: async () => kind === "cold" ? [] : [client],
    openWindow: async (destination: string) => { actions.push(`open:${destination}`); return client; },
  } } as unknown as Parameters<typeof notificationClick>[0];
  return { scope, actions, messages, saved, url, save: async (value: unknown) => { actions.push("save"); saved.push(value); } };
}
for (const kind of ["cold", "matching", "navigate", "uncontrolled"] as const) test(`notification click ${kind}: delivers Ask and focuses before navigation`, async () => {
  const s = clickScope(kind); const ask = { id: "dlg_1", options: [{ n: "1", label: "Yes" }] };
  await notificationClick(s.scope, { url: s.url, ask }, s.save);
  assert.deepEqual(s.saved, [{ t: "push.open", url: s.url, ask }]);
  assert.deepEqual(s.messages, s.saved);
  assert.deepEqual(s.actions, kind === "cold" ? ["save", `open:${s.url}`] : kind === "matching" ? ["save", "focus"] :
    kind === "navigate" ? ["save", "focus", `navigate:${s.url}`] : ["save", "focus", `navigate:${s.url}`, `open:${s.url}`]);
});

test("push applies badges, resolves tags and renotifies; badge failures still show the notification", async () => {
  const badges: number[] = [], shown: NotificationOptions[] = []; let closed = false, fail = false;
  const scope = { location: { origin: "https://hub.test" }, navigator: { setAppBadge: async (n: number) => { badges.push(n); if (fail) throw Error("unsupported"); } },
    registration: { getNotifications: async () => [{ tag: "old", close: () => { closed = true; } }], showNotification: async (_: string, options: NotificationOptions) => shown.push(options) },
  } as unknown as Parameters<typeof showPush>[0];
  const payload = { v: 1, type: "reminder", title: "Reminder", body: "Waiting", tag: "agent:local:t1", url: "/a/local/t1", resolved: ["old"], badge: 2 };
  await showPush(scope, payload); assert.equal(closed, true); assert.deepEqual(badges, [2]);
  assert.equal((shown[0] as NotificationOptions & { renotify: boolean }).renotify, true);
  fail = true; await showPush(scope, { ...payload, badge: 0 }); assert.equal(shown.length, 2); assert.deepEqual(badges, [2, 0]);
});

test("cached navigation returns the shell without consulting a stalled network", { timeout: 1000 }, async () => {
  let fetches = 0; const response = new Response("cached shell");
  const cache = { open: async () => ({ match: async () => response }) } as unknown as CacheStorage;
  const result = await cachedNavigation("shell", new Request("https://hub.test/a/local/t7"), cache, async () => { fetches++; return new Promise(() => {}); });
  assert.equal(await result.text(), "cached shell"); assert.equal(fetches, 0);
});
