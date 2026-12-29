import { Signal } from "signal-polyfill";
import { boxReason } from "../shared/box-status.ts";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

export type BoxPress = "start" | "stop";
/** What's said of a request the hub couldn't set up. Where it has no words for the error, it
 * sends its code. */
export const couldnt = (press: BoxPress, err: { code: string; msg: string }) =>
  `Couldn't ${press}${err.msg === err.code ? ". The hub's log says why." : `: ${err.msg}`}`;
/** What's said of going on with a conversation where nothing takes work: the hub's words on why,
 * where it has them (else it sends its code). */
export const notReady = (
  what: "resume" | "continue",
  where: "box" | "host",
  err: { code: string; msg: string },
) =>
  `Can’t ${what}: ${err.msg === err.code ? `the ${where} isn’t ready.` : err.msg}`;
type Asked = { was: Box; press: BoxPress | "delete" };

/** What this app has asked of boxes. A press is pending until its reply, or until the hub lists
 * the box differently: from then on the hub's state is what shows. Nothing is sent again or kept
 * over a reload (api.md §2.9). */
export class BoxAsks {
  private asked = new Signal.State(new Map<string, Asked>());
  /** Setup failures and unconfirmed deletions. */
  private failed = new Signal.State(
    new Map<string, { was?: Box; text: string }>(),
  );
  /** Closed boxes a Stop worked on. They stay `closed`, so no state of theirs says it. */
  private stops = new Signal.State(new Set<string>());

  reset() {
    this.asked.set(new Map());
    this.failed.set(new Map());
    this.stops.set(new Set());
  }
  /** Did this device request the deletion the hub now lists? An unrelated
   * delta can still contain the old failure while a retry waits. */
  takeDelete(id: string, listed?: Box) {
    const asked = this.asked.get().get(id);
    if (asked?.press !== "delete" || asked.was === listed) return false;
    this.put(this.asked, id, undefined);
    return true;
  }
  async remove(model: HubStore, box: Box, leave = false) {
    const id = box.box;
    if (!model.online || this.pending(box) === "delete") return;
    const mine: Asked = { was: box, press: "delete" };
    this.put(this.asked, id, mine);
    this.put(this.failed, id, undefined);
    model.catchUps.cancelBox(id);
    const reply = await model.askRequest({
      t: "box.delete",
      id: model.id(),
      box: id,
      ...(leave ? { leave } : {}),
    });
    if (this.asked.get().get(id) !== mine) return;
    const now = model.boxes.find((b) => b.box === id);
    if (reply?.t !== "ok" || !now || now.deletion)
      this.put(this.asked, id, undefined);
    if (reply?.t !== "ok" && now && now.phase !== "deleting") {
      this.put(this.failed, id, {
        text:
          reply?.t === "err"
            ? `Box ${now.label} wasn't deleted. Try again from ⋯.`
            : "No answer from the hub. If this box is still here once you're connected, delete it again from ⋯.",
      });
    }
  }
  pending(box: Box) {
    const asked = this.asked.get().get(box.box);
    // A queued Delete outlasts changes from the Start ahead of it.
    if (asked?.press === "delete") return asked.press;
    return asked?.was === box ? asked.press : undefined;
  }
  failure(box: Box) {
    const failed = this.failed.get().get(box.box);
    return failed &&
      (failed.was === box || (!failed.was && box.phase !== "deleting"))
      ? failed.text
      : "";
  }
  /** A closed box this app has stopped. */
  stopped(box: Box) {
    return boxReason(box) === "closed" && this.stops.get().has(box.box);
  }
  /** Forgets a Stop once the hub lists its box as anything but closed. */
  listed(boxes: Box[]) {
    const stops = this.stops.get();
    const kept = [...stops].filter((id) =>
      boxes.some((b) => b.box === id && boxReason(b) === "closed"),
    );
    if (kept.length < stops.size) this.stops.set(new Set(kept));
  }
  /** A Stop, and one Start once the hub has confirmed it. No Start follows a Stop that was
   * refused or whose answer is lost, nor if anything else was asked of the box meanwhile. */
  restart(model: HubStore, box: Box) {
    return this.send(model, box, "stop", true);
  }
  async send(
    model: HubStore,
    box: Box,
    press: BoxPress,
    restart = false,
  ): Promise<void> {
    // A Stop goes out while a Start waits: it cancels it (api.md §2.9).
    const waits = this.pending(box);
    if (
      !model.online ||
      waits === "delete" ||
      waits === "stop" ||
      waits === press
    )
      return;
    const mine = { was: box, press };
    this.put(this.asked, box.box, mine);
    this.put(this.failed, box.box, undefined);
    const reply = await model.askRequest({
      t: `box.${press}`,
      id: model.id(),
      box: box.box,
    });
    if (reply?.t === "ok") {
      // Only a Stop of a closed box: of any other, the box's own state says what came of it.
      const closed = (b: Box) => boxReason(b) === "closed";
      if (
        press === "stop" &&
        closed(box) &&
        model.boxes.some((b) => b.box === box.box && closed(b))
      )
        this.stops.set(new Set(this.stops.get()).add(box.box));
      // Any later press, this app's Delete too, has put its own record in place of this one.
      const listed = model.boxes.find((b) => b.box === box.box);
      if (
        restart &&
        this.asked.get().get(box.box) === mine &&
        listed &&
        listed.phase !== "deleting"
      ) {
        this.put(this.asked, box.box, undefined);
        return this.send(model, listed, "start");
      }
      // The hub's reply can overtake its list. The press shows until the box is listed
      // differently, which ends `pending` by itself, or this long if it never is.
      if (model.boxes.includes(box) && !this.stopped(box))
        await new Promise((done) => setTimeout(done, 5000));
    }
    if (this.asked.get().get(box.box) !== mine) return;
    this.put(this.asked, box.box, undefined);
    const now = model.boxes.find((b) => b.box === box.box);
    if (reply?.t === "err" && reply.detail?.reason === "setup" && now)
      this.put(this.failed, box.box, {
        was: now,
        text: couldnt(press, reply),
      });
  }
  private put<T>(
    state: Signal.State<Map<string, T>>,
    key: string,
    value: T | undefined,
  ) {
    const next = new Map(state.get());
    if (value === undefined) next.delete(key);
    else next.set(key, value);
    state.set(next);
  }
}
