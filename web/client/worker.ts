/// <reference lib="webworker" />
import { clickURL, pushPayload } from "./notification.ts";
import { credentials, savePushOpen, stored, writePushState } from "./storage.ts";
import type { PushOpen } from "./storage.ts";
import { subscriptionJSON } from "./push.ts";
import type { PushState } from "./push.ts";
import { unbase64url } from "./auth.ts";

type Scope = Pick<ServiceWorkerGlobalScope, "registration" | "clients" | "location" | "navigator">;
export async function cachedNavigation(cacheName: string, request: Request, storage = caches, fetcher = fetch): Promise<Response> {
  return (await (await storage.open(cacheName)).match("/")) ?? fetcher(request);
}
export async function notificationClick(scope: Scope, data: { url?: string; ask?: unknown }, save = savePushOpen): Promise<void> {
  const url = clickURL(String(data.url ?? "/"), scope.location.origin);
  const entry: PushOpen = { t: "push.open", url, ask: data.ask };
  // Save before opening/navigating: the new document may consume this during startup.
  await save(entry);
  const windows = await scope.clients.matchAll({ type: "window", includeUncontrolled: true });
  const target = windows.find(c => c.url === url) ?? windows.find(c => new URL(c.url).origin === scope.location.origin);
  if (target) {
    try {
      await target.focus();
      const current = target.url === url ? target : await target.navigate(url);
      if (current) { current.postMessage(entry); return; }
    } catch { /* Uncontrolled windows may reject navigation; open a controlled window. */ }
  }
  const opened = await scope.clients.openWindow(url);
  opened?.postMessage(entry);
}
export async function showPush(scope: Scope, value: unknown): Promise<void> {
  const payload = pushPayload(value);
  if (!payload) {
    await scope.registration.showNotification("noclip", { body: "Open noclip to check your agents", data: { url: "/" } });
    return;
  }
  for (const notification of await scope.registration.getNotifications()) {
    if (payload.resolved?.includes(notification.tag)) notification.close();
  }
  const badge = scope.navigator as WorkerNavigator & { setAppBadge?: (n: number) => Promise<void> };
  if (typeof payload.badge === "number" && Number.isFinite(payload.badge)) {
    try { await badge.setAppBadge?.(Math.max(0, payload.badge)); } catch { /* Badge support must not suppress a visible notification. */ }
  }
  await scope.registration.showNotification(payload.title, { body: payload.body, tag: payload.tag,
    ...(payload.tag ? { renotify: true } : {}), data: { ...payload, url: clickURL(payload.url, scope.location.origin) } });
}
export async function renewPush(scope: Scope, changed: { oldSubscription?: PushSubscription; newSubscription?: PushSubscription }): Promise<void> {
  const cred = await credentials.load();
  if (!cred) return;
  const state = await stored<PushState>("push", "get", undefined, cred.deviceId);
  if (!state || state.deviceId !== cred.deviceId) return;
  const replaces = state.replaces ?? state.pending?.replaces ?? changed.oldSubscription?.endpoint ?? state.endpoint ?? state.pending?.endpoint;
  // Keep replacement identity even if obtaining the new subscription fails.
  const renewal: PushState = { ...state, renew: true, ...(replaces ? { replaces } : {}) };
  await writePushState(renewal);
  const subscription = changed.newSubscription ?? await scope.registration.pushManager.subscribe({
    userVisibleOnly: true, applicationServerKey: unbase64url(state.vapidKey),
  });
  const next: PushState = { deviceId: cred.deviceId, vapidKey: state.vapidKey, pending: {
    ...subscriptionJSON(subscription), ...(replaces && replaces !== subscription.endpoint ? { replaces } : {}),
  } };
  await writePushState(next);
  for (const client of await scope.clients.matchAll({ type: "window" })) client.postMessage({ t: "push.changed" });
}
