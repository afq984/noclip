import { Signal } from "signal-polyfill";
import { boxReason } from "../shared/box-status.ts";
import { couldnt } from "./box-asks.ts";
import { reports } from "./harness.ts";
import type { HubMessage } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { pressLimit } from "./storage.ts";

/** A folder to mount into the new box. `keys` says what the hub found in it. */
export type NewMount = { path: string; write?: true; keys?: string[] };
/** A Create as it's saved before it's sent, until the hub answers it (api.md §2.9). */
export type Creating = {
  key: string;
  label: string;
  harnesses: string[];
  bindMounts?: NewMount[];
};
/** What's typed in the sheet. `picked` is unset until the user ticks or unticks. */
type Form = { label: string; picked?: string[]; mounts?: NewMount[] };

/** New box (app-boxes-buttons-ux.md §2). One Create at a time, and one key for it until the hub
 * answers: asked again with that key, the hub makes no second box. */
export class BoxCreate {
  private record = new Signal.State<Creating | undefined>(undefined);
  private form = new Signal.State<Form>({ label: "" });
  private said = new Signal.State("");
  private refused = new Signal.State<HubMessage | undefined>(undefined);
  private logins = new Signal.State(new Map<string, string[]>());
  private shown = new Signal.State(0);
  private sent = 0;
  /** While a press is being saved: nothing says it's under way, the fields take no typing,
   * and a second press does nothing. */
  private keeping = new Signal.State(false);
  /** The boxes listed when Create was pressed. Unset for a Create saved by an earlier run of the
   * app: its box is not started for the user. */
  private before: Set<string> | undefined;
  /** The box the hub named, until it's listed as more than preparing. */
  private made: { box: string; start: boolean; seen: boolean } | undefined;

  get waiting() {
    return this.record.get();
  }
  get failure() {
    return this.said.get();
  }
  /** The hub's refusal of a folder to mount. */
  get folderRefusal() {
    return this.refused.get();
  }
  get mounts(): NewMount[] {
    return this.form.get().mounts ?? this.waiting?.bindMounts ?? [];
  }
  /** Adds a folder, or changes what one that's there may do. */
  mount({ path, write, keys }: NewMount) {
    const mount = {
      path,
      ...(write ? { write } : {}),
      ...(keys ? { keys } : {}),
    };
    const mounts = this.mounts;
    this.keepMounts(
      mounts.some((m) => m.path === path)
        ? mounts.map((m) => (m.path === path ? mount : m))
        : [...mounts, mount],
    );
  }
  unmount(path: string) {
    this.keepMounts(this.mounts.filter((m) => m.path !== path));
  }
  private keepMounts(mounts: NewMount[]) {
    this.refused.set(undefined);
    this.said.set("");
    this.form.set({ ...this.form.get(), mounts });
  }
  /** Counts the boxes of this app's that have shown up in the list: its sheet closes on one. */
  get appeared() {
    return this.shown.get();
  }
  /** The harnesses whose logins weren't there to copy. */
  noLogin(box: string) {
    return this.logins.get().get(box) ?? [];
  }
  /** The box has the harness's login now. */
  copied(box: string, kind: string) {
    const left = this.noLogin(box).filter((it) => it !== kind);
    this.logins.set(new Map(this.logins.get()).set(box, left));
  }
  get label() {
    return this.waiting?.label ?? this.form.get().label;
  }
  offered(model: HubStore) {
    return reports(model).filter((h) => h.places?.includes("box"));
  }
  // A box made on another device mustn't tick another login while New box is open.
  private defaults: string[] | undefined;
  open(model: HubStore) {
    const newest = model.boxes.filter((b) => !b.kind).at(-1);
    this.defaults = [
      ...(newest?.harnesses ?? []),
      ...(newest?.addedHarnesses ?? []),
    ];
  }
  /** A saved request keeps its choices for a retry. A fresh press only takes
   * harnesses still offered, even after a change of hub. */
  picked(model: HubStore) {
    if (this.waiting) return this.waiting.harnesses;
    const offered = this.offered(model).map((h) => h.kind);
    if (offered.length === 1) return offered;
    const among = (kinds: string[]) => offered.filter((k) => kinds.includes(k));
    const picked = this.form.get().picked;
    if (picked) return among(picked);
    const last = among(this.defaults ?? []);
    return last.length ? last : offered.slice(0, 1);
  }
  type(label: string) {
    this.form.set({ ...this.form.get(), label });
  }
  pick(model: HubStore, kind: string, on: boolean) {
    const others = this.picked(model).filter((k) => k !== kind);
    this.form.set({
      ...this.form.get(),
      picked: on ? [...others, kind] : others,
    });
  }
  get saving() {
    return this.keeping.get();
  }
  async press(model: HubStore) {
    const label = this.label.trim();
    const harnesses = this.picked(model);
    if (this.saving || !model.online || this.waiting) return;
    if (!label || !harnesses.length) return;
    const mounts = model.boxSupport?.bindMounts ? this.mounts : [];
    const record: Creating = {
      key: crypto.randomUUID(),
      label,
      harnesses,
      ...(mounts.length ? { bindMounts: mounts } : {}),
    };
    this.before = new Set(model.boxes.map((b) => b.box));
    this.said.set("");
    this.refused.set(undefined);
    // Saved before it shows as under way or is sent: a reload then loses nothing the app has
    // said it's doing, and however the answer is lost, the same key is asked again.
    const mine = this.sent;
    this.keeping.set(true);
    await model.storage.set("boxCreate", record, pressLimit);
    this.keeping.set(false);
    // The pairing ended, or the app is going: nothing more is done here.
    if (mine !== this.sent) return;
    this.record.set(record);
    await this.send(model);
  }
  /** A Create an earlier run saved. It goes at the next welcome. */
  restore(saved: Creating | undefined) {
    this.record.set(saved);
  }
  /** Sends the Create that has no answer, if the hub can take it now. */
  async send(model: HubStore) {
    const record = this.waiting;
    const boxes = model.boxSupport;
    if (!record || !model.online || !boxes || boxes.off) return;
    // A hub that doesn't know of bind mounts would make the box without the folders.
    if (record.bindMounts && !boxes.bindMounts) {
      this.sent++;
      this.record.set(undefined);
      void model.storage.set("boxCreate", undefined);
      this.before = undefined;
      // The folders come off the form, and stay off on whatever hub comes next: what New box
      // then shows is what it sends.
      this.form.set({
        label: record.label,
        picked: record.harnesses,
        mounts: [],
      });
      this.said.set(
        "This hub can't bind-mount folders. If the box isn't in the list, Create box makes it without them.",
      );
      return;
    }
    const mine = ++this.sent;
    const { bindMounts, ...asked } = record;
    const reply = await model.askRequest({
      t: "box.create",
      id: model.id(),
      ...asked,
      ...(bindMounts
        ? {
            bindMounts: bindMounts.map(({ path, write }) => ({
              path,
              ...(write ? { write } : {}),
            })),
          }
        : {}),
    });
    if (mine !== this.sent) return;
    if (!reply || (reply.t === "err" && reply.code === "outcome_unknown")) {
      // Asked again while the connection holds; after a drop, the next welcome asks.
      setTimeout(() => {
        if (mine === this.sent) void this.send(model);
      }, 2000);
      return;
    }
    this.record.set(undefined);
    void model.storage.set("boxCreate", undefined);
    // A creation that failed with its box saved is said by the box. A refused folder made
    // none: a box it names is the one the folder belongs to.
    const folder =
      reply.t === "err" && reply.detail?.reason === "folder"
        ? reply.detail.folder
        : undefined;
    const box =
      reply.t === "ok"
        ? reply.box
        : reply.t === "err" && reply.detail?.reason !== "folder"
          ? reply.detail?.box
          : undefined;
    if (box === undefined) {
      this.before = undefined;
      // A later run's form is empty: what was asked for is back in the sheet.
      this.form.set({
        label: record.label,
        picked: record.harnesses,
        mounts: this.form.get().mounts ?? record.bindMounts ?? [],
      });
      // Why a folder isn't taken is said where the folders are.
      if (reply.t !== "err") return;
      if (reply.detail?.reason === "folder") this.refused.set(reply);
      else this.said.set(couldnt("start", reply));
      return;
    }
    this.form.set({ label: "" });
    if (reply.t === "ok" && reply.noLogin?.length)
      this.logins.set(new Map(this.logins.get()).set(box, reply.noLogin));
    this.made = { box, start: reply.t === "ok" && !!this.before, seen: false };
    this.before = undefined;
    this.listed(model);
  }
  /** The list changed. The hub's reply can come before it, and the list before the reply. */
  listed(model: HubStore) {
    const label = this.waiting?.label;
    const before = this.before;
    // A new box with the name, before any reply: the sheet can close on it.
    if (before && label !== undefined) {
      const ours = model.boxes.filter(
        (b) => !before.has(b.box) && b.label === label,
      );
      if (ours.length) {
        for (const b of ours) before.add(b.box);
        this.shown.set(this.shown.get() + 1);
      }
    }
    const made = this.made;
    const box = made && model.boxes.find((b) => b.box === made.box);
    if (!made || !box) return;
    if (!made.seen) {
      made.seen = true;
      this.shown.set(this.shown.get() + 1);
    }
    if (box.phase === "creating" && !boxReason(box)) return;
    this.made = undefined;
    // One box.start: nobody creates a box to leave it stopped. A lost one leaves its Start.
    if (made.start && box.phase === "stopped" && !boxReason(box))
      void model.boxAsks.send(model, box, "start");
  }
  /** The app is going: the saved Create is the next run's to send. */
  stop() {
    this.sent++;
  }
  /** The pairing ended: nothing of it is asked again. */
  reset() {
    this.stop();
    this.record.set(undefined);
    this.form.set({ label: "" });
    this.said.set("");
    this.refused.set(undefined);
    this.logins.set(new Map());
    this.before = this.made = undefined;
  }
}
