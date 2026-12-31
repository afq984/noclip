import { Signal } from "signal-polyfill";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
import type { HistoryRow, HubMessage } from "../shared/protocol.ts";
import { notReady } from "./box-asks.ts";
import { folderTrouble } from "./box-resume.ts";
import { conversationID, type HubStore } from "./model.ts";

/** A tap with no answer is asked again unasked for this long, as a Resume is. */
const persist = 120_000;
/** How long the list may take to show the agent an answer named. */
const listed = 30_000;

/** A tap on "Continue here", and what has become of it. */
export type Continuing = {
  m: string;
  /** The conversation's History key. */
  key: string;
  box: string;
  /** agent.start's key: the same until the hub has answered, so a lost answer can't start a
   * second agent. */
  attempt: string;
  accept?: true | undefined;
  pressed: number;
  waiting: boolean;
  /** The agent the hub named, until it's listed. */
  made?: { box: string; agent: string };
  trouble?: { code: string; text: string } | undefined;
};

/** What the user is told of a refusal. */
function refusal(
  model: HubStore,
  c: Continuing,
  reply: Extract<HubMessage, { t: "err" }>,
) {
  if (reply.code === "session_held")
    return "Still open in another program, perhaps in a terminal. End it there first. Commands still running there end too.";
  if (reply.code === "scan_incomplete")
    return "noclip couldn’t check every program. If it’s still open somewhere, messages can get lost.";
  if (reply.code === "scan_failed")
    return "Can’t continue: noclip couldn’t check whether it’s open somewhere else.";
  if (reply.code === "box_unavailable")
    return notReady("continue", "host", reply);
  if (reply.code === "agent_state") {
    const other = model.agents.find(
      (a) => a.box?.box === c.box && a.driver?.reason === "session_moved",
    );
    return `Can’t continue: ${other?.label || other?.name || "another agent"} may have moved to another session. Stop it first.`;
  }
  const { why, folder } = reply.detail ?? {};
  return why && folder
    ? folderTrouble("continue", why, folder)
    : "Couldn’t continue. The hub’s log says why.";
}

/** Going on with an old conversation as a host agent (api.md §2.9, agent.start with `session`).
 * It never sends a message. */
export class Continues {
  /** The History rows of the old conversations opened, by conversation. */
  private rows = new Signal.State(new Map<string, HistoryRow>());
  private list = new Signal.State(new Map<string, Continuing>());

  row(model: HubStore, m = model.machine, key = model.key) {
    if (!m || !key) return;
    return (
      this.rows.get().get(conversationID(m, key)) ??
      model.history.find((r) => r.m === m && r.key === key)
    );
  }
  of(m: string, key: string) {
    return this.list.get().get(conversationID(m, key));
  }
  /** Asks the hub what it says of an old conversation that was opened: its name, and whether it
   * can go on. History may not be loaded, as after a reload. */
  async look(model: HubStore, m: string, key: string) {
    const reply = await model.askRequest({
      t: "history.query",
      id: model.id(),
      // The hub refuses a box's address here; the rows are matched below.
      ...(isBoxTarget(m) ? {} : { m }),
      q: key.slice(key.indexOf("/") + 1),
    });
    if (reply?.t !== "history.page") return;
    const row = reply.rows.find((r) => r.m === m && r.key === key);
    const rows = new Map(this.rows.get());
    if (row) rows.set(conversationID(m, key), row);
    else rows.delete(conversationID(m, key));
    this.rows.set(rows);
  }
  private put(c: Continuing) {
    this.list.set(new Map(this.list.get()).set(conversationID(c.m, c.key), c));
    return c;
  }
  private drop(id: string) {
    const list = new Map(this.list.get());
    list.delete(id);
    this.list.set(list);
  }
  async press(model: HubStore, m: string, key: string) {
    const offer = this.row(model, m, key)?.continue;
    const last = this.of(m, key);
    if (!offer || !("box" in offer) || last?.waiting) return;
    await this.send(
      model,
      this.put({
        m,
        key,
        box: offer.box,
        // One that was never answered keeps its key.
        attempt:
          last && !last.trouble?.code ? last.attempt : crypto.randomUUID(),
        accept:
          last?.trouble?.code === "scan_incomplete" ||
          last?.accept ||
          undefined,
        pressed: Date.now(),
        waiting: true,
      }),
    );
  }
  /** A new connection: what has no answer is asked again. */
  welcome(model: HubStore) {
    for (const c of this.list.get().values())
      if (c.waiting && !c.made) void this.send(model, c);
  }
  reset() {
    this.rows.set(new Map());
    this.list.set(new Map());
  }
  private async send(model: HubStore, c: Continuing) {
    const current = () => this.of(c.m, c.key) === c;
    const end = (trouble: Continuing["trouble"]) =>
      this.put({ ...c, waiting: false, trouble });
    if (!current()) return;
    if (Date.now() - c.pressed > persist)
      return void end({ code: "", text: "Not confirmed. Try again." });
    if (!model.online) return;
    const reply = await model.askRequest({
      t: "agent.start",
      id: model.id(),
      key: c.attempt,
      box: c.box,
      harness: c.key.split("/")[0]!,
      session: c.key,
      ...(c.accept ? { acceptIncompleteScan: true } : {}),
    });
    if (!current()) return;
    if (!reply || (reply.t === "err" && reply.code === "outcome_unknown")) {
      setTimeout(() => void this.send(model, c), 2000);
      return;
    }
    // Another tap or device was first: that agent is the one to open.
    const { box, agent } =
      reply.t === "ok"
        ? { box: reply.box ?? c.box, agent: reply.agent }
        : reply.t === "err" && reply.code === "session_taken"
          ? { box: reply.detail?.box, agent: reply.detail?.agent }
          : {};
    if (box && agent) {
      const made = this.put({ ...c, made: { box, agent } });
      this.listed(model);
      // One removed before this device saw it: the button is for tapping again.
      setTimeout(() => {
        if (this.of(c.m, c.key) === made) this.drop(conversationID(c.m, c.key));
      }, listed);
    } else if (reply.t === "err")
      end({ code: reply.code, text: refusal(model, c, reply) });
  }
  /** The list changed: the screen becomes the agent's once it's listed, and what was typed goes
   * along where that agent's field is empty. It isn't sent. */
  listed(model: HubStore) {
    for (const [id, c] of this.list.get()) {
      const made = c.made;
      const a =
        made &&
        model.agents.find(
          (a) => a.m === boxMachine(made.box) && a.term === made.agent,
        );
      if (!a) continue;
      const path = `/a/${a.m}/${a.term}`;
      const to = a.conv ? conversationID(a.m, a.conv.key) : path;
      const typed = model.drafts[id];
      if (typed && !model.drafts[to]) {
        model.putDraft(to, typed);
        model.dropDraft(id);
      }
      this.drop(id);
      if (model.route === `/c/${c.m}/${c.key}`) model.navigate(path, true);
    }
  }
}
