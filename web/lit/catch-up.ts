import { Signal } from "signal-polyfill";
import type { Agent } from "../shared/protocol.ts";
import { boxOf } from "./boxes.ts";
import type { HubStore } from "./model.ts";

// Another program has a host agent's session, or had it (api.md §2.9, "Another program in the
// session"). The hub holds the agent's messages meanwhile. What the app says and does of it, apart
// from the strip (elsewhere.ts).

/** It went on there and the program is gone: the agent doesn't know what was said, and the user
 * has to stop it and resume. A question of its own comes first. */
export const mustCatchUp = (a: Agent) =>
  a.elsewhere?.state === "written" && a.status !== "blocked";

/** A waiting message's line. None once both went on: messages aren't held then. */
export const heldFor = ({ elsewhere: e }: Agent) =>
  e?.state === "written"
    ? "◷ The agent has to catch up first"
    : e?.state === "open"
      ? e.terminal
        ? "◷ Waits until the terminal is closed"
        : "◷ Waits until the other one ends"
      : undefined;

/** The line at the field, with text in it that would go as a message. */
export const heldHint = ({ elsewhere }: Agent) =>
  elsewhere?.state === "written"
    ? "Stop and resume first"
    : elsewhere?.terminal
      ? "Goes in once the terminal is closed"
      : "Goes in once the other one ends";

/** A Stop that isn't through by then isn't followed by a Resume unasked. */
const patience = 60_000;

type CatchUp = { run: string; pressed: number; resumed?: true };
const idOf = (a: Agent) => `${a.box?.box}/${a.box?.agent}`;

/** "Stop and resume": the Stop, then the Resume once the agent has ended. Never saved: after a
 * reload the agent is stopped and shows its usual Resume. */
export class CatchUps {
  private list = new Signal.State(new Map<string, CatchUp>());

  /** What it's doing now, if it's under way. */
  of(model: HubStore, a: Agent): "stopping" | "starting" | undefined {
    const c = this.list.get().get(idOf(a));
    if (!c || c.run !== a.driver?.run) return;
    if (c.resumed)
      return model.boxResumes.of(a)?.waiting ? "starting" : undefined;
    return model.agentStops.of(a)?.waiting || a.driver.state !== "live"
      ? "stopping"
      : undefined;
  }
  press(model: HubStore, a: Agent) {
    if (!a.driver || !model.online) return;
    this.put(idOf(a), { run: a.driver.run, pressed: Date.now() });
    void model.agentStops.press(model, a);
  }
  /** Our Stop was refused, or another was pressed: nothing is to start it again. */
  cancel(at: { box: string; agent: string }) {
    this.put(`${at.box}/${at.agent}`, undefined);
  }
  /** A box or host was told to stop: none of its agents is to be started again. */
  cancelBox(box: string) {
    for (const id of this.list.get().keys())
      if (id.startsWith(`${box}/`)) this.put(id, undefined);
  }
  reset() {
    this.list.set(new Map());
  }
  /** The list of agents has changed. */
  listed(model: HubStore) {
    for (const [id, c] of this.list.get()) {
      const a = model.agents.find((a) => idOf(a) === id);
      if (
        !a?.driver ||
        a.driver.run !== c.run ||
        Date.now() - c.pressed > patience
      )
        this.put(id, undefined);
      else if (!c.resumed && a.driver.state === "stopped") {
        // Not where the whole box or host is stopping, from here or elsewhere: a Resume
        // would start it again.
        const resume = a.driver.resume && boxOf(model, a)?.phase === "running";
        this.put(id, resume ? { ...c, resumed: true } : undefined);
        if (resume) void model.boxResumes.press(model, a);
      }
    }
  }
  private put(id: string, c: CatchUp | undefined) {
    const next = new Map(this.list.get());
    if (c) next.set(id, c);
    else if (!next.delete(id)) return;
    this.list.set(next);
  }
}
