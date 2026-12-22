import { Signal } from "signal-polyfill";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

export type BoxPress = "start" | "stop";
type Asked = { was: Box; press: BoxPress };

/** What this app has asked of boxes. A press is pending until its reply, or until the hub lists
 * the box differently: from then on the hub's state is what shows. Nothing is sent again or kept
 * over a reload (api.md §2.9). */
export class BoxAsks {
  private asked = new Signal.State(new Map<string, Asked>());
  /** `setup` failures: the one refusal that no state of the box says. */
  private failed = new Signal.State(
    new Map<string, { was: Box; text: string }>(),
  );

  pending(box: Box) {
    const asked = this.asked.get().get(box.box);
    return asked?.was === box ? asked.press : undefined;
  }
  failure(box: Box) {
    const failed = this.failed.get().get(box.box);
    return failed?.was === box ? failed.text : "";
  }
  async send(model: HubStore, box: Box, press: BoxPress) {
    // A Stop goes out while a Start waits: it cancels it (api.md §2.9).
    const waits = this.pending(box);
    if (!model.online || waits === "stop" || waits === press) return;
    const mine = { was: box, press };
    this.put(this.asked, box.box, mine);
    this.put(this.failed, box.box, undefined);
    const reply = await model.askRequest({
      t: `box.${press}`,
      id: model.id(),
      box: box.box,
    });
    if (this.asked.get().get(box.box) === mine)
      this.put(this.asked, box.box, undefined);
    const now = model.boxes.find((b) => b.box === box.box);
    if (reply?.t === "err" && reply.detail?.reason === "setup" && now) {
      // Where the hub has no words for the error, it sends its code.
      const why =
        reply.msg === reply.code
          ? ". The hub's log says why."
          : `: ${reply.msg}`;
      this.put(this.failed, box.box, {
        was: now,
        text: `Couldn't ${press}${why}`,
      });
    }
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
