import { Signal } from "signal-polyfill";
import { boxRid } from "../shared/box-address.ts";
import type { Agent, BoxSendState, HubMessage } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

/** A Stop with the turn still open after this is offered again. */
const late = 30_000;
const unanswered = "Stop isn’t confirmed. Try again.";
const refused = "Couldn’t stop it. Try again.";

/** The last Stop of an agent: the turn it named, and what went wrong with it, if anything. */
type Stop = { rid: string; turn: string; trouble?: string };

/**
 * Stop for a box's agent: an Interrupt of the open turn (api.md §2.9). Each press is posted once
 * and nothing is kept: only the user's next press makes another.
 */
export class BoxStops {
  private list = new Signal.State(new Map<string, Stop>());

  /** What became of Stop for the turn the agent has open. */
  of(a: Agent) {
    const stop = this.list.get().get(`${a.m}/${a.term}`);
    return stop && stop.turn === a.turn ? stop : undefined;
  }
  async press(model: HubStore, a: Agent) {
    const at = a.box,
      turn = a.turn,
      run = a.driver?.run,
      last = this.of(a);
    if (!at || !turn || !run || (last && !last.trouble)) return;
    const rid = boxRid();
    this.list.set(
      new Map(this.list.get()).set(`${a.m}/${a.term}`, { rid, turn }),
    );
    setTimeout(() => this.fail(rid, unanswered), late);
    const reply: HubMessage | undefined = await model.askRequest({
      t: "box.send",
      id: model.id(),
      rid,
      box: at.box,
      agent: at.agent,
      kind: "interrupt",
      aim: { run, turn },
      clientAt: model.now,
      heldMs: 0,
      payload: { key: "Escape" },
    });
    if (reply?.t === "box.send.state") return this.receive(reply);
    // These two errors don't say that the hub saved nothing.
    const maybe =
      !reply ||
      (reply.t === "err" &&
        (reply.code === "outcome_unknown" || reply.code === "internal"));
    this.fail(rid, maybe ? unanswered : refused);
  }
  /** `delivered` says only that the harness got it: the turn ends with its own result. */
  receive(state: BoxSendState) {
    // `turn_changed` is no error: what the user wanted to stop has ended, or is ending.
    // "Stopping…" stays until the agent's turn goes.
    if (
      state.state === "done" &&
      state.outcome !== "delivered" &&
      state.reason !== "turn_changed"
    )
      this.fail(
        state.rid,
        state.outcome === "unknown" || state.outcome === "unconfirmed"
          ? unanswered
          : refused,
      );
  }
  private fail(rid: string, trouble: string) {
    for (const [agent, stop] of this.list.get())
      if (stop.rid === rid && !stop.trouble)
        this.list.set(
          new Map(this.list.get()).set(agent, { ...stop, trouble }),
        );
  }
}
