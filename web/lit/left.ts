// What the ended runs of a host agent left running (api.md §2.9, agent.left), and ending it.
import { Signal } from "signal-polyfill";
import type { Agent, LeftCommand } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

/** How long after a press a command that is still listed counts as not ended: the hub's SIGKILL
 * comes after 10 s, and it asks the box every 3. */
const settled = 15_000;

export const counted = (n: number) => `${n} command${n > 1 ? "s" : ""}`;
export const leftCount = (a: Agent) =>
  a.left ? a.left.commands.length + (a.left.more ?? 0) : 0;
/** An agent's row says it once the agent has ended; a resumed one's is said on its page. */
export function leftSays(a: Agent) {
  const state = a.driver?.state;
  return a.left && (state === "stopped" || state === "failed")
    ? `${counted(leftCount(a))} left running`
    : undefined;
}
/** Set apart from what the run now started: all that is listed is from runs before it. */
export const beforeResume = (a: Agent, rows: LeftCommand[]) =>
  a.driver?.state !== "stopped" &&
  a.driver?.state !== "failed" &&
  rows.every((c) => c.run !== a.driver?.run)
    ? " before Resume"
    : "";

export const rowId = (c: LeftCommand) => `${c.run}/${c.pid}/${c.start}`;
type Press = { row: LeftCommand; at: number };
type View = {
  agent: string;
  open: boolean;
  /** The row pressed for the whole of its command. */
  full: string;
  /** The rows "End all" asks about: those listed when it was pressed. */
  asking: LeftCommand[] | undefined;
  pressed: Map<string, Press>;
};
export type RowState = "" | "ending" | "ended" | "stuck";

/** The list on screen, of one agent at a time. Nothing of it is saved. */
export class LeftEnds {
  private view = new Signal.State<View>(fresh(""));
  now = () => Date.now();

  of(a: Agent) {
    const view = this.view.get();
    return view.agent === `${a.m}/${a.term}` ? view : fresh(`${a.m}/${a.term}`);
  }
  private change(a: Agent, part: Partial<View>) {
    this.view.set({ ...this.of(a), ...part });
  }
  toggle(a: Agent) {
    const view = this.of(a);
    // Closed, the list forgets the rows that are gone.
    const listed = new Set(a.left?.commands.map(rowId));
    this.change(a, {
      open: !view.open,
      asking: undefined,
      full: "",
      pressed: new Map([...view.pressed].filter(([id]) => listed.has(id))),
    });
  }
  show(a: Agent, id: string) {
    this.change(a, { full: this.of(a).full === id ? "" : id });
  }
  ask(a: Agent, rows: LeftCommand[] | undefined) {
    this.change(a, { asking: rows });
  }
  /** The rows to draw: those listed, and those ended here, which keep their place. */
  rows(a: Agent) {
    const listed = a.left?.commands ?? [];
    const ids = new Set(listed.map(rowId));
    const gone = [...this.of(a).pressed.values()]
      .map((p) => p.row)
      .filter((c) => !ids.has(rowId(c)));
    return [...listed, ...gone].sort((x, y) => x.start - y.start);
  }
  state(a: Agent, c: LeftCommand): RowState {
    const press = this.of(a).pressed.get(rowId(c));
    if (!press) return "";
    if (!a.left?.commands.some((x) => rowId(x) === rowId(c))) return "ended";
    return this.now() - press.at < settled ? "ending" : "stuck";
  }
  async end(model: HubStore, a: Agent, rows: LeftCommand[]) {
    if (!a.box || !model.online || !rows.length) return;
    const pressed = new Map(this.of(a).pressed);
    const at = this.now();
    for (const row of rows) pressed.set(rowId(row), { row, at });
    this.change(a, { pressed, asking: undefined });
    // Draws again once what is still listed counts as not ended.
    setTimeout(() => this.view.set({ ...this.view.get() }), settled);
    const reply = await model.askRequest({
      t: "agent.endLeft",
      id: model.id(),
      box: a.box,
      commands: rows.map(({ run, pid, start }) => ({ run, pid, start })),
    });
    if (reply?.t === "ok") return;
    // No answer, or a refusal: the list tells, and End is back on what it still has.
    const view = this.view.get();
    if (view.agent !== `${a.m}/${a.term}`) return;
    const kept = new Map(view.pressed);
    for (const row of rows)
      if (kept.get(rowId(row))?.at === at) kept.delete(rowId(row));
    this.view.set({ ...view, pressed: kept });
  }
}
function fresh(agent: string): View {
  return {
    agent,
    open: false,
    full: "",
    asking: undefined,
    pressed: new Map(),
  };
}
