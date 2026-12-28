import { Signal } from "signal-polyfill";
import {
  attachPush,
  consumePushOpen,
  credentials,
  enablePush,
  mockAuth,
  newestShell,
  pair,
  readMeta,
  realAuth,
  RealTransport,
  Session,
} from "../client/index.ts";
import type { Health } from "../client/index.ts";
import { boxPreview } from "../shared/preview.ts";
import type { HubStore } from "./model.ts";
import { ENDED } from "./storage.ts";

const unpaired = "This device was unpaired. Pair again to continue.";
/** A browser call that never answers mustn't stop an unpair, or every later pairing. */
const within = (work: Promise<unknown>, ms = 3000) =>
  Promise.race([work, new Promise((resolve) => setTimeout(resolve, ms))]);
/** What the browser holds for a pairing outside its databases. */
const forget = () => within(release());
async function release() {
  const registration = await navigator.serviceWorker
    ?.getRegistration()
    .catch(() => undefined);
  await Promise.allSettled([
    registration
      ?.getNotifications?.()
      .then((all) => all.forEach((n) => n.close())),
    registration?.pushManager?.getSubscription().then((s) => s?.unsubscribe()),
    navigator.clearAppBadge?.(),
  ]);
}

/** How long a reload waits for the hub before it takes the copy kept here. */
const patience = 10_000;
/** Whether it succeeds, and within a reload's patience. */
const answers = (work: Promise<unknown>) =>
  Promise.race([
    work.then(
      () => true,
      () => false,
    ),
    new Promise<boolean>((resolve) =>
      setTimeout(() => resolve(false), patience),
    ),
  ]);
/** The page as the hub serves it now, where no service worker stands between. */
async function fetchPage() {
  if (!(await fetch("/", { cache: "no-store" })).ok) throw Error("no page");
}

export class Connection {
  private reloadingState = new Signal.State(false);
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
  private wiping: Promise<void> | undefined;
  /** This page is unpairing: the hub's answer mustn't start a deletion of its own. */
  private unpairing = false;
  /** A deletion was already unfinished when the app started. */
  private stuck = false;
  private store: HubStore;
  readonly mock = new URLSearchParams(location.search).get("mock") === "1";
  constructor(store: HubStore) {
    this.store = store;
    // Another page ended the pairing, or gave the phone to another hub.
    const ended = (e: StorageEvent) => {
      if (e.key === ENDED) location.reload();
    };
    addEventListener("storage", ended);
    this.cleanup.push(() => removeEventListener("storage", ended));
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
  /** A reload has been asked for and is on its way. */
  get reloading() {
    return this.reloadingState.get();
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
    this.stuck = this.store.storage.unfinished;
    if (this.stuck) await this.end().catch(() => {});
    if (this.store.storage.unfinished) return;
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
      ? // Its own file in the build, so that the app doesn't ship the simulated hub.
        await (await import("../shared/mockhub.ts")).createMockTransport()
      : (this.raw = new RealTransport({
          clear: () => (this.unpairing ? Promise.resolve() : this.end()),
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
          // A revocation has ended the pairing by now. After another refusal, what is stored
          // stays.
          if (h.state === "pairing") {
            this.reasonState.set("Pair again to continue.");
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
      await within(
        (async () => {
          const worker = await navigator.serviceWorker?.getRegistration();
          this.pushState.set(!!(await worker?.pushManager.getSubscription()));
        })(),
      );
    }
    this.phaseState.set("app");
    await this.store.start(session);
  }
  private auth() {
    // The app's name to the hub, which makes a page that still says "lit" update first.
    const sign = realAuth("lit-2");
    return async (hello: Parameters<typeof sign>[0]) => {
      const reply = await sign(hello);
      const { stale, unfinished } = this.store.storage;
      if (hello.hubId === this.hub && !stale && !unfinished) return reply;
      // Another tab paired this phone with another hub, or ended the pairing, and the event was
      // missed: what this page holds mustn't be sent.
      location.reload();
      return new Promise<never>(() => {});
    };
  }
  /** Gives the phone's data, and this page's, to one hub. Says what was deleted. */
  private async own(hub: string) {
    if (this.hub && this.hub !== hub) {
      this.store.clearLocal();
      await forget();
    }
    this.hub = hub;
    return this.store.storage.claim(hub);
  }
  /** A pairing's real end, by Unpair or revocation: deletes all that is stored for it. A page
   * closed before that is done finishes it at the next start or pairing. */
  private end() {
    // A late revocation in an old page mustn't delete what a newer pairing stored.
    if (this.store.storage.stale) {
      location.reload();
      return new Promise<never>(() => {});
    }
    return (this.wiping ??= this.wipe().finally(
      () => (this.wiping = undefined),
    ));
  }
  private async wipe() {
    this.store.storage.end();
    this.store.clearLocal();
    this.reasonState.set(unpaired);
    this.phaseState.set("pair");
    try {
      await Promise.all([
        forget(),
        credentials.clear(() =>
          this.reasonState.set(
            "Still deleting saved data. Close any other noclip tab or window.",
          ),
        ),
      ]);
    } catch (error) {
      console.error(error);
      this.reasonState.set(
        "Couldn't delete saved data. Close noclip and open it again." +
          (this.stuck
            ? " If that doesn't help, clear this site's data in your browser's settings."
            : ""),
      );
      throw error;
    }
    this.store.storage.ended();
    this.reasonState.set(unpaired);
  }
  /** Before pairing, says what it would delete, unless the hub here is the data's. */
  async foresee() {
    // If the hub can't be asked, or what names the data's hub can't be read, the sentence is
    // still true. Pairing reads them again, and says what's wrong.
    const owner =
      (await this.store.storage.get<string>("hub").catch(() => undefined)) ??
      (await credentials.load().catch(() => undefined))?.hubId ??
      "";
    const meta = await readMeta().catch(() => undefined);
    const lost =
      meta?.hubId === owner
        ? ""
        : await this.store.storage.unsent().catch(() => "");
    this.lossState.set(lost && `Pairing with a different hub deletes ${lost}.`);
  }
  async pair(code: string, name: string) {
    if (this.wiping || this.store.storage.unfinished) {
      // The screen already says why, if it fails.
      await this.end().catch(() => {});
      if (this.store.storage.unfinished) return;
    }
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
  /** Tells the hub, which forgets this device and its push subscription and then closes the
   * connection. Without a connection it isn't told. */
  private async revoke(device: string) {
    let off: (() => void) | undefined;
    await within(
      new Promise<void>((closed) => {
        off = this.session?.onConnection((online) => online || closed());
        this.store.send({ t: "devices.revoke", id: this.store.id(), device });
      }),
      2000,
    ).catch(() => {});
    off?.();
  }
  async unpair() {
    // All pages share the push subscription, so a stale one mustn't get as far as it.
    if (this.store.storage.stale) return location.reload();
    // Not reaching the hub must not keep the data: end() drops the subscription too.
    await within(this.notificationsOff()).catch(() => {});
    // Read before the pages that reload below delete it.
    let device: string | undefined;
    if (!this.mock)
      await within(
        credentials.load().then((c) => (device = c?.deviceId)),
      ).catch(() => {});
    // Another page ended the pairing this one shows: a newer one isn't this page's to end.
    if (this.store.storage.stale) return location.reload();
    // The pairing is over from here: other pages reload, and after a close the next start
    // finishes the deletion.
    this.store.storage.end();
    this.unpairing = true;
    if (device && this.store.online) await this.revoke(device);
    this.session?.close();
    this.unpairing = false;
    if ("caches" in window)
      for (const key of await caches.keys()) await caches.delete(key);
    await this.end();
  }
  /** Reloads into the newest app the hub serves, or into the copy kept here if the hub doesn't
   * answer. With neither it stays, as a reload would end on the browser's error page, and
   * answers that with words to say. */
  async reload(): Promise<string | undefined> {
    if (this.reloadingState.get()) return;
    this.reloadingState.set(true);
    const registration = await navigator.serviceWorker
      ?.getRegistration()
      .catch(() => undefined);
    const reached = await answers(
      registration ? newestShell(registration) : fetchPage(),
    );
    const copy =
      !!registration?.active && !!(await globalThis.caches?.match("/"));
    if (!reached && !copy) {
      this.reloadingState.set(false);
      return "Can't reach the hub, so noclip wasn't reloaded.";
    }
    await within(this.store.keep());
    location.reload();
  }
  dispose() {
    clearTimeout(this.grace);
    for (const off of this.cleanup) off();
    this.session?.close();
  }
}
