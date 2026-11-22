/// <reference lib="webworker" />
import { cachedNavigation, notificationClick, showPush, renewPush } from "./worker.ts";

declare const __SHELL_ASSETS__: string[];
declare const __SHELL_VERSION__: string;
const worker = globalThis as unknown as ServiceWorkerGlobalScope;
const cacheName = `hub-shell-${__SHELL_VERSION__}`;
worker.addEventListener("install", event => {
  event.waitUntil(caches.open(cacheName).then(cache => cache.addAll(__SHELL_ASSETS__)).then(() => worker.skipWaiting()));
});
worker.addEventListener("activate", event => {
  event.waitUntil((async () => {
    for (const key of await caches.keys()) if (key.startsWith("hub-shell-") && key !== cacheName) await caches.delete(key);
    await worker.clients.claim();
  })());
});
worker.addEventListener("fetch", event => {
  const url = new URL(event.request.url);
  if (event.request.method !== "GET" || url.origin !== worker.location.origin ||
      !url.href.startsWith(worker.registration.scope) || url.pathname === "/v1" || url.pathname.startsWith("/v1/")) return;
  if (event.request.mode === "navigate") {
    event.respondWith(cachedNavigation(cacheName, event.request));
  } else if (__SHELL_ASSETS__.includes(url.pathname)) {
    event.respondWith((async () => (await (await caches.open(cacheName)).match(url.pathname)) ?? fetch(event.request))());
  }
});
worker.addEventListener("push", event => {
  let payload: unknown;
  try { payload = event.data?.json(); } catch { /* Malformed pushes still show a visible fallback. */ }
  event.waitUntil(showPush(worker, payload));
});
worker.addEventListener("notificationclick", event => {
  event.notification.close();
  event.waitUntil(notificationClick(worker, event.notification.data ?? {}));
});
worker.addEventListener("pushsubscriptionchange", event => {
  const changed = event as ExtendableEvent & { oldSubscription?: PushSubscription; newSubscription?: PushSubscription };
  changed.waitUntil(renewPush(worker, changed));
});
