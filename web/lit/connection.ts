import { Signal } from "signal-polyfill";
import {
  attachPush,
  consumePushOpen,
  credentials,
  enablePush,
  mockAuth,
  pair,
  readMeta,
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
  private lossState = new Signal.State("");
  private graceState = new Signal.State(false);
  private grace: ReturnType<typeof setTimeout> | undefined;
  private session: Session | undefined;
  private raw: RealTransport | undefined;
  private cleanup: (() => void)[] = [];
  private vapidKey = "";
  /** The hub that what this page holds in memory belongs to. */
  private hub: string | undefined;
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
  /** What pairing with the hub here would delete. */
  get loss() {
    return this.lossState.get();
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
    const credential = await credentials.load();
    if (!credential) {
      this.phaseState.set("pair");
      return;
    }
    await this.store.storage.adopt("hub", credential.hubId);
    await this.store.storage.adopt("device", credential.deviceId);
    const lost = await this.own(credential.hubId);
    if (lost) this.store.error = lost;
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
            // Only a revocation ends the pairing. After another refusal, what is stored stays.
            if (h.state === "revoked") this.store.clearLocal();
            this.phaseState.set("pair");
          }
          if (h.state === "update") this.phaseState.set("update");
        }),
      );
    const session = (this.session = new Session(
      raw,
      this.mock ? mockAuth : this.auth(),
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
  private auth() {
    const sign = realAuth("lit");
    return async (hello: Parameters<typeof sign>[0]) => {
      const reply = await sign(hello);
      if (hello.hubId === this.hub) return reply;
      // Another tab paired this phone with another hub: what this page holds is the old one's.
      location.reload();
      return new Promise<never>(() => {});
    };
  }
  /** Gives the phone's data, and this page's, to one hub. Says what was deleted. */
  private async own(hub: string) {
    if (this.hub && this.hub !== hub) this.store.clearLocal();
    this.hub = hub;
    return this.store.storage.claim(hub);
  }
  /** Before pairing, says what it would delete, unless the hub here is the data's. */
  async foresee() {
    const owner =
      (await this.store.storage.get<string>("hub")) ??
      (await credentials.load())?.hubId ??
      "";
    // If the hub can't be asked, the sentence is still true.
    const meta = await readMeta().catch(() => undefined);
    const lost = meta?.hubId === owner ? "" : await this.store.storage.unsent();
    this.lossState.set(lost && `Pairing with a different hub deletes ${lost}.`);
  }
  async pair(code: string, name: string) {
    // Before the new credential is saved: it mustn't name the hub or device of older data.
    const before = await credentials.load();
    const { storage } = this.store;
    if (
      !(await storage.adopt("hub", before?.hubId ?? "")) ||
      (before && !(await storage.adopt("device", before.deviceId)))
    )
      throw Error(storage.warning);
    const result = await pair(code, name);
    this.vapidKey = result.vapidKey;
    this.reasonState.set(await this.own(result.hubId));
    // Before connecting: the resume asks for send states from the start again.
    if (this.session) this.store.asDevice(result.deviceId);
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
