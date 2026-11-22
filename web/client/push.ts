import type { Transport } from "../shared/protocol.ts";
import { unbase64url } from "./auth.ts";
import { acknowledgePush, credentials, stored, writePushState } from "./storage.ts";

export interface Subscription { endpoint: string; keys: { p256dh: string; auth: string } }
export interface PushState {
  deviceId: string;
  vapidKey: string;
  endpoint?: string;
  replaces?: string;
  renew?: boolean;
  pending?: Subscription & { replaces?: string };
}
/** Injectable browser boundaries let tests exercise permission and renewal without a push provider. */
export interface PushEnvironment {
  workers: ServiceWorkerContainer | undefined;
  permission(): NotificationPermission;
  requestPermission(): Promise<NotificationPermission>;
  device(): Promise<{ deviceId: string } | undefined>;
  read(deviceId: string): Promise<PushState | undefined>;
  write(state: PushState): Promise<unknown>;
  acknowledge(expected: PushState, next: PushState): Promise<void>;
}
function browserEnvironment(): PushEnvironment {
  return {
    workers: navigator.serviceWorker,
    permission: () => typeof Notification === "undefined" ? "denied" : Notification.permission,
    requestPermission: () => Notification.requestPermission(),
    device: credentials.load,
    read: device => stored<PushState>("push", "get", undefined, device),
    write: writePushState,
    acknowledge: (expected, next) => acknowledgePush(expected, next, expected.deviceId),
  };
}
export function subscriptionJSON(subscription: PushSubscription): Subscription {
  const json = subscription.toJSON();
  if (!json.endpoint || !json.keys?.p256dh || !json.keys.auth) throw Error("Incomplete push subscription");
  return { endpoint: json.endpoint, keys: { p256dh: json.keys.p256dh, auth: json.keys.auth } };
}
let sequence = 0;
function sendSubscription(transport: Transport, subscription: NonNullable<PushState["pending"]>): Promise<void> {
  return new Promise((resolve, reject) => {
    const id = `~p${++sequence}`;
    let off = () => {};
    let offConnection = () => {};
    const cleanup = () => { clearTimeout(timer); off(); offConnection(); };
    const timer = setTimeout(() => { cleanup(); reject(Error("Push subscription acknowledgement timed out")); }, 10_000);
    off = transport.subscribe(m => {
      if (!("re" in m) || m.re !== id) return;
      cleanup();
      if (m.t === "ok") resolve(); else reject(Error(m.t === "err" ? m.msg : "Unexpected subscription reply"));
    });
    offConnection = transport.onConnection(online => {
      if (!online) { cleanup(); reject(Error("Disconnected before push subscription acknowledgement")); }
    });
    try { transport.send({ t: "push.subscribe", id, ...subscription }); }
    catch (e) { cleanup(); reject(e); }
  });
}
/** Call from a user gesture; returns only after the hub acknowledges the subscription. */
export async function enablePush(transport: Transport, vapidKey: string, env = browserEnvironment()): Promise<PushSubscription> {
  if (!env.workers) throw Error("Push notifications are unavailable in this browser");
  if (await env.requestPermission() !== "granted") throw Error("Notification permission was not granted");
  const device = await env.device();
  if (!device) throw Error("Pair before enabling notifications");
  await env.workers?.register("/sw.js", { scope: "/" });
  return subscribe(transport, vapidKey, await env.workers.ready, device.deviceId, env);
}
async function acknowledge(transport: Transport, state: PushState & { pending: NonNullable<PushState["pending"]> }, env: PushEnvironment) {
  await sendSubscription(transport, state.pending);
  await env.acknowledge(state, { deviceId: state.deviceId, vapidKey: state.vapidKey, endpoint: state.pending.endpoint });
}
async function subscribe(transport: Transport, vapidKey: string, registration: ServiceWorkerRegistration, deviceId: string, env: PushEnvironment): Promise<PushSubscription> {
  const old = await registration.pushManager.getSubscription();
  let state = await env.read(deviceId);
  const replace = old && (!state || state.renew || state.vapidKey !== vapidKey);
  const replaces = state?.replaces ?? state?.pending?.replaces ?? (replace ? old.endpoint : state?.endpoint);
  if (replace) {
    // Persist the old endpoint before unsubscribe; a failed subscribe must not lose it.
    state = { deviceId, vapidKey, renew: true, replaces: replaces! };
    await env.write(state);
    await old.unsubscribe();
  }
  const subscription = (!replace && old) || await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: unbase64url(vapidKey) });
  const pending = { ...subscriptionJSON(subscription), ...(replaces && replaces !== subscription.endpoint ? { replaces } : {}) };
  const next = { deviceId, vapidKey, pending };
  await env.write(next);
  await acknowledge(transport, next, env);
  return subscription;
}
/** Attach once to a session. Every wakeup during a flush is replayed with the newest VAPID key. */
export function attachPush(transport: Transport, onError: (error: unknown) => void = () => {}, env = browserEnvironment()) {
  let running = false, stopped = false, dirty = false;
  let newestKey: string | undefined;
  const flush = async (vapidKey?: string) => {
    if (stopped || !env.workers) return;
    if (vapidKey !== undefined) newestKey = vapidKey;
    dirty = true;
    if (running) return;
    running = true;
    try {
      while (dirty && !stopped) {
        dirty = false;
        try {
          const device = await env.device();
          if (!device || stopped) continue;
          const state = await env.read(device.deviceId);
          const key = newestKey ?? state?.vapidKey;
          if (!key || stopped) continue;
          if ((!state || state.renew || state.vapidKey !== key) && env.permission() === "granted") {
            await env.workers?.register("/sw.js", { scope: "/" });
            await subscribe(transport, key, await env.workers.ready, device.deviceId, env);
          } else if (state?.pending) await acknowledge(transport, { ...state, pending: state.pending }, env);
        } catch (e) { onError(e); }
      }
    } finally { running = false; }
  };
  const off = transport.subscribe(m => { if (m.t === "welcome") void flush(m.vapidKey); });
  const message = (e: MessageEvent) => { if (e.data?.t === "push.changed") void flush(); };
  env.workers?.addEventListener("message", message);
  return () => { stopped = true; off(); env.workers?.removeEventListener("message", message); };
}
