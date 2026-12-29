import { Signal } from "signal-polyfill";
import type { Agent, HubMessage } from "../shared/protocol.ts";
import { boxReason } from "../shared/box-status.ts";
import { boxOf } from "./boxes.ts";
import { leftCount } from "./left.ts";
import { started } from "./box-send.ts";
import type { HubStore } from "./model.ts";

/** A Stop with no answer is asked again unasked for this long, as a Resume is. */
const persist = 120_000;
/** How long the list may take to show what an answer meant, and a refusal stays said. */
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
  /** How the agent and its box stood when it was refused: once they stand otherwise, the refusal
   * is no news. Absent for one that says the run has changed. */
  stood?: string | undefined;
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

/** Whether "Remove from list" or "Put back in list" may be pressed: the first of an agent that
 * has ended and left no command running. */
export const removableAgent = (model: HubStore, a: Agent | undefined) =>
  !!model.boxSupport?.remove &&
  !!a?.box &&
  !!a.driver?.run &&
  (!!a.removed ||
    ((a.driver.state === "stopped" || a.driver.state === "failed") &&
      !leftCount(a)));

/** Whether a Stop now would end unfinished work. Only a ready agent counts. */
export const unfinishedWork = (a: Agent) =>
  a.driver?.state === "live" &&
  (!!a.turn ||
    a.status === "working" ||
    a.status === "blocked" ||
    !!a.background?.agents ||
    !!a.background?.commands);

/** Whether a message to the agent still waits, which a Stop drops. */
export const messagesWait = (model: HubStore, a: Agent) =>
  !!a.queued ||
  model.boxSends
    .of(a)
    .some((m) => !m.rejected && !m.elsewhere && m.state?.state !== "done");
/** What a Stop says of them. */
export const waitingNote =
  "Messages still waiting won’t be sent. Yours stay here to send again.";

/** An agent as the header and the list say it: one that's being stopped, or isn't started. */
export const asShown = (model: HubStore, a: Agent): Agent => {
  const state = model.agentStops.underWay(a)
    ? "stopping"
    : // Until a new agent's first message is in, it's still starting: in the run the message
      // was for, and while this pairing still asks after it.
      a.driver?.state === "live" &&
        a.status === "idle" &&
        !a.turn &&
        model.boxSends
          .of(a)
          .some(
            (m) =>
              m.first &&
              !m.elsewhere &&
              m.run === a.driver!.run &&
              !started(m.state) &&
              m.state?.state !== "done",
          )
      ? "starting"
      : undefined;
  return state ? { ...a, driver: { ...a.driver!, state } } : a;
};

const listedAgent = (model: HubStore, stop: AgentStop) =>
  model.agents.find(
    (a) => a.box?.box === stop.box && a.box.agent === stop.agent,
  );

const standing = (model: HubStore, stop: AgentStop) => {
  const driver = listedAgent(model, stop)?.driver;
  const box = model.boxes.find((b) => b.box === stop.box);
  return JSON.stringify([
    driver?.run,
    driver?.state,
    driver?.reason,
    box?.phase,
    box?.router,
    box?.reason,
  ]);
};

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
  /** What was refused has been said: the user goes on, to another draft or another screen. The
   * key stays, for another try on the same run. */
  quiet(only?: (stop: AgentStop) => boolean) {
    for (const [id, stop] of this.list.get())
      if (stop.trouble && (!only || only(stop)))
        this.put(id, { ...stop, trouble: undefined, stood: undefined });
  }
  /** The list of agents and boxes has changed. */
  listed(model: HubStore) {
    this.quiet((stop) => !!stop.stood && stop.stood !== standing(model, stop));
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
      if (trouble) model.catchUps.cancel(stop);
      const ended: AgentStop = {
        ...stop,
        waiting: false,
        trouble,
        // The list brings the run that replaced it, which is no reason to stop saying so.
        stood: trouble?.text.startsWith("Nothing was stopped")
          ? undefined
          : standing(model, stop),
      };
      this.put(id, trouble ? ended : undefined);
      if (trouble)
        setTimeout(() => {
          if (this.list.get().get(id) === ended) this.quiet((x) => x === ended);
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
    // Refused: whatever ends the agent after this isn't the Stop that was to be followed.
    if (reply.t === "err") model.catchUps.cancel(stop);
    const text = reply.t === "err" ? refusal(model, stop, reply) : undefined;
    // Saved, or overtaken: the list will show it.
    if (reply.t !== "err" || !text) {
      setTimeout(end, listed);
      return;
    }
    end({ code: reply.code, text });
  }
}
