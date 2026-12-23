import { Signal } from "signal-polyfill";
import type { Agent, HubMessage } from "../shared/protocol.ts";
import { boxReason } from "../shared/box-status.ts";
import { boxOf } from "./boxes.ts";
import type { HubStore } from "./model.ts";

/** A Stop with no answer is asked again unasked for this long, as a Resume is. */
const persist = 120_000;
/** How long the list may take to show what an answer meant, and a refusal of a run that's over stays
 * said. */
const listed = 30_000;

/** A press of "Stop agent", and what has become of it. Never saved: after a reload nothing is
 * asked again, so no old press can end anything. The list says what became of it. */
export type AgentStop = {
  key: string;
  box: string;
  agent: string;
  /** The run it ends. The hub refuses it for any other. */
  run: string;
  pressed: number;
  waiting: boolean;
  trouble?: { code: string; text: string } | undefined;
};

/** Whether the agent's process takes a Stop (api.md §2.9): one that's ready, or on the way. */
const running = (a: Agent | undefined) =>
  a?.driver?.state === "live" || a?.driver?.state === "initializing";

/** Whether "Stop agent…" is offered: of a box or host agent whose process runs, in a box that takes
 * requests. One that's recovering does; a closed one refuses everything. */
export function stoppableAgent(model: HubStore, a: Agent | undefined) {
  const box = a && boxOf(model, a);
  return running(a) && box?.phase === "running" && boxReason(box) !== "closed";
}

/** The agent as it's shown: stopping from the press on, so that it isn't read as the Stop of a
 * turn. */
export const asStopping = (model: HubStore, a: Agent): Agent =>
  model.agentStops.underWay(a)
    ? { ...a, driver: { ...a.driver!, state: "stopping" } }
    : a;

const listedAgent = (model: HubStore, stop: AgentStop) =>
  model.agents.find(
    (a) => a.box?.box === stop.box && a.box.agent === stop.agent,
  );

/** What the user is told of a refusal, or nothing where the list will say what happened. */
function refusal(
  model: HubStore,
  { box }: AgentStop,
  reply: Extract<HubMessage, { t: "err" }>,
) {
  const where =
    model.boxes.find((b) => b.box === box)?.kind === "host" ? "host" : "box";
  if (reply.code === "agent_state") {
    const state = reply.detail?.reason;
    if (state === "run_changed")
      return "Nothing was stopped: the agent has been resumed since.";
    if (state === "starting")
      return `Couldn’t stop it: it’s still starting. Try again in a moment, or stop the ${where}.`;
    if (state === "unconfirmed")
      return `noclip can’t tell what became of this agent, so it can’t stop it alone. Stopping the ${where} ends it.`;
    // Stopping or ended already: the list is behind.
    return;
  }
  if (reply.code === "box_unavailable")
    return `Couldn’t stop it: the ${where} isn’t ready.`;
  if (reply.code === "not_found")
    return "Couldn’t stop it: the hub no longer has this agent.";
  return "Couldn’t stop it. The hub’s log says why.";
}

/** Stop of one box or host agent (api.md §2.9, agent.stop). The conversation stays. */
export class AgentStops {
  private list = new Signal.State(new Map<string, AgentStop>());

  /** What has become of the Stop pressed for the run the agent has now. That another run has
   * replaced it is said on the new one. */
  of(a: Agent) {
    const stop = this.list.get().get(`${a.box?.box}/${a.box?.agent}`);
    return stop &&
      (stop.run === a.driver?.run ||
        stop.trouble?.text.startsWith("Nothing was stopped"))
      ? stop
      : undefined;
  }
  /** A Stop is pressed and the list doesn't show yet that it took: nothing more goes to the agent. */
  underWay(a: Agent) {
    return !!this.of(a)?.waiting && running(a);
  }
  reset() {
    this.list.set(new Map());
  }
  private put(id: string, stop: AgentStop | undefined) {
    const next = new Map(this.list.get());
    if (stop) next.set(id, stop);
    else next.delete(id);
    this.list.set(next);
  }
  async press(model: HubStore, a: Agent) {
    const last = this.of(a);
    if (!a.box || !a.driver || last?.waiting || !model.online) return;
    const stop: AgentStop = {
      // The same key for the same run: a lost answer is asked again as the same request.
      key: last?.run === a.driver.run ? last.key : crypto.randomUUID(),
      box: a.box.box,
      agent: a.box.agent,
      run: a.driver.run,
      pressed: Date.now(),
      waiting: true,
    };
    this.put(`${stop.box}/${stop.agent}`, stop);
    await this.send(model, stop);
  }
  /** A new connection: what has no answer is asked again. */
  welcome(model: HubStore) {
    for (const stop of this.list.get().values())
      if (stop.waiting) void this.send(model, stop);
  }
  private async send(model: HubStore, stop: AgentStop) {
    const id = `${stop.box}/${stop.agent}`;
    const current = () => this.list.get().get(id) === stop;
    const end = (trouble?: AgentStop["trouble"]) => {
      if (!current()) return;
      const ended = { ...stop, waiting: false, trouble };
      this.put(id, trouble ? ended : undefined);
      // Said of a run that's over, it goes by itself.
      if (trouble?.code === "agent_state")
        setTimeout(() => {
          if (this.list.get().get(id) === ended) this.put(id, undefined);
        }, listed);
    };
    if (!current()) return;
    if (Date.now() - stop.pressed > persist)
      return end({ code: "", text: "Stop isn’t confirmed. Try again." });
    if (!model.online) return;
    const reply = await model.askRequest({
      t: "agent.stop",
      id: model.id(),
      key: stop.key,
      box: { box: stop.box, agent: stop.agent },
      run: stop.run,
    });
    if (!current()) return;
    if (!reply || (reply.t === "err" && reply.code === "outcome_unknown")) {
      setTimeout(() => {
        const a = listedAgent(model, stop);
        // The list shows that it took, or there's another run by now.
        if (a?.driver?.run === stop.run && running(a))
          void this.send(model, stop);
        else end();
      }, 2000);
      return;
    }
    const text = reply.t === "err" ? refusal(model, stop, reply) : undefined;
    // Saved, or overtaken: the list will show it.
    if (reply.t !== "err" || !text) {
      setTimeout(end, listed);
      return;
    }
    end({ code: reply.code, text });
  }
}
