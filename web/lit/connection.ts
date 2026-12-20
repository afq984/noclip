import { Signal } from "signal-polyfill";
import {
  attachPush,
  consumePushOpen,
  credentials,
  enablePush,
  mockAuth,
  pair,
  realAuth,
  RealTransport,
  Session,
} from "../client/index.ts";
import type { Health } from "../client/index.ts";
import { createMockTransport } from "../shared/mockhub.ts";
import { boxPreview } from "../shared/preview.ts";
import type { HubStore } from "./model.ts";

export class Connection {
  private phaseState = new Signal.State<
    "loading" | "pair" | "paired" | "app" | "update"
  >("loading");
  private healthState = new Signal.State<Health | undefined>(undefined);
  private pushState = new Signal.State(false);
  private reasonState = new Signal.State("");
  private graceState = new Signal.State(false);
  private grace: ReturnType<typeof setTimeout> | undefined;
  private session: Session | undefined;
  private raw: RealTransport | undefined;
  private cleanup: (() => void)[] = [];
  private vapidKey = "";
  private store: HubStore;
  readonly mock = new URLSearchParams(location.search).get("mock") === "1";
  constructor(store: HubStore) {
    this.store = store;
  }
  get phase() {
    return this.phaseState.get();
  }
  get health() {
    return this.healthState.get();
  }
  get notifications() {
    return this.pushState.get();
  }
  get reason() {
    return this.reasonState.get();
  }
  get label() {
    if (boxPreview) return "Simulated";
    const state = this.health?.state;
    return this.store.online
      ? this.store.slow
        ? "Slow"
        : "Live"
      : state === "reconnecting" || state === "connecting"
        ? this.graceState.get()
          ? "Reconnecting"
          : "Connecting"
        : "Offline";
  }
  get pushAvailable() {
    return (
      "serviceWorker" in navigator &&
      "PushManager" in window &&
      "Notification" in window &&
      (!/iPhone|iPad|iPod/.test(navigator.userAgent) ||
        window.matchMedia("(display-mode: standalone)").matches ||
        (navigator as Navigator & { standalone?: boolean }).standalone === true)
    );
  }
  async start() {
    // The preview never touches the app's push hand-off store.
    const entry = boxPreview ? undefined : await consumePushOpen();
    if (entry) this.store.push.open(entry);
    if (this.mock) {
      await this.connect();
      return;
    }
    if (!(await credentials.load())) {
      this.phaseState.set("pair");
      return;
    }
    void navigator.serviceWorker
      ?.register("/sw.js", { scope: "/" })
      .catch((error) => {
        this.store.error = `Offline cache unavailable: ${String(error)}`;
      });
    await this.connect();
  }
  async connect() {
    if (this.session) {
      this.phaseState.set("app");
      this.session.connect();
      return;
    }
    const raw = this.mock
      ? await createMockTransport()
      : (this.raw = new RealTransport({
          clear: async () => {
            this.store.clearLocal();
            await credentials.clear();
          },
        }));
    if (this.raw)
      this.cleanup.push(
        this.raw.onHealth((h) => {
          this.healthState.set(h);
          this.store.rtt = Math.round(h.rtt ?? 0);
          const slow = (h.median ?? 0) > 800;
          if (slow !== this.store.slow) {
            this.store.slow = slow;
            this.store.setScreenRate();
          }
          clearTimeout(this.grace);
          if (h.state === "connecting" || h.state === "reconnecting")
            this.grace = setTimeout(() => this.graceState.set(true), 1000);
          else this.graceState.set(false);
          if (h.state === "revoked" || h.state === "pairing") {
            this.reasonState.set(
              h.state === "revoked"
                ? "This device was unpaired. Pair again to continue."
                : "Pair again to continue.",
            );
            this.store.clearLocal();
            this.phaseState.set("pair");
          }
          if (h.state === "update") this.phaseState.set("update");
        }),
      );
    const session = (this.session = new Session(
      raw,
      this.mock ? mockAuth : realAuth("lit"),
      this.store.resume,
      (error) => {
        this.reasonState.set(String(error));
        this.phaseState.set("pair");
      },
    ));
    if (!this.mock) {
      this.cleanup.push(
        attachPush(session, (error) => {
          this.store.error = String(error);
        }),
      );
      this.cleanup.push(
        session.subscribe((m) => {
          if (m.t === "welcome") this.vapidKey = m.vapidKey;
        }),
      );
      const registration = await navigator.serviceWorker?.getRegistration();
      this.pushState.set(!!(await registration?.pushManager.getSubscription()));
    }
    this.phaseState.set("app");
    await this.store.start(session);
  }
  async pair(code: string, name: string) {
    const result = await pair(code, name);
    this.vapidKey = result.vapidKey;
    this.reasonState.set("");
    await this.connect();
    this.phaseState.set("paired");
  }
  async notificationsOn() {
    if (!this.session) await this.connect();
    await enablePush(this.session!, this.vapidKey);
    this.pushState.set(true);
  }
  async notificationsOff() {
    const registration = await navigator.serviceWorker?.getRegistration();
    const subscription = await registration?.pushManager.getSubscription();
    if (subscription) {
      this.store.send({
        t: "push.unsubscribe",
        id: this.store.id(),
        endpoint: subscription.endpoint,
      });
      await subscription.unsubscribe();
    }
    this.pushState.set(false);
  }
  async unpair() {
    await this.notificationsOff();
    this.session?.close();
    this.store.clearLocal();
    await credentials.clear();
    if ("caches" in window)
      for (const key of await caches.keys()) await caches.delete(key);
    this.store.clearLocal();
    this.reasonState.set("This device was unpaired. Pair again to continue.");
    this.phaseState.set("pair");
  }
  dispose() {
    clearTimeout(this.grace);
    for (const off of this.cleanup) off();
    this.session?.close();
  }
}
