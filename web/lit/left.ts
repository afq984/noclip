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
  return a.left?.commands.length && (state === "stopped" || state === "failed")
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

/** A program's folder, at the start of a command. */
const program = /^()((?:\.{0,2}|~)\/(?:[^\s]*\/)?)(?=[^\s/])/;
/** An interpreter, by itself or in a folder, and the folder of the script right after it. With
 * anything between them, which word is the script isn't certain. */
const script =
  /^((?:\S*\/)?(?:node|nodejs|bun|deno|python[\d.]*|ruby|perl|sh|bash|dash|zsh) )((?:\.{0,2}|~)\/(?:\S*\/)?)(?=[^\s/])/;
/** The folder as a row says it: only its last `keep` names. */
function kept(folder: string, keep: number) {
  const names = folder.split("/").slice(1, -1);
  if (!keep) return "";
  return keep < names.length ? `…/${names.slice(-keep).join("/")}/` : folder;
}
/** The same with only the farthest of those names, the one that tells, where that is shorter:
 * a phone's line has to reach the program. */
function ends(folder: string, keep: number) {
  const whole = kept(folder, keep);
  const names = folder.split("/").slice(1, -1);
  if (!keep || !names.length) return whole;
  const lead =
    keep < names.length ? "…/" : folder.slice(0, folder.indexOf("/") + 1);
  const said = `${lead}${names[Math.max(0, names.length - keep)]}/…/`;
  return said.length < whole.length ? said : whole;
}
function without(command: string, keep: number, folders: typeof kept) {
  const cut = (_: string, before: string, folder: string) =>
    before + folders(folder, keep);
  // The script first, while the program's folder still says where the word begins.
  return command.replace(script, cut).replace(program, cut);
}
/** The programs of a row of several, or the row as it is. They are joined by ", " (the box's
 * `command`), which an argument may have too: the count at the start tells, unless the row
 * was cut at 200 bytes. */
function apart(command: string) {
  const [, count, rest] = /^(\d+) together: (.*)$/s.exec(command) ?? [];
  if (!count) return { head: "", parts: [command] };
  const parts = rest!.split(", ");
  return parts.length === Number(count) &&
    new TextEncoder().encode(command).length < 197
    ? { head: `${count} together: `, parts }
    : { head: command, parts: [] };
}
/** A command with the folders of its program and script left out, which the pressed row shows:
 * a phone's line has no room for them. No argument or option changes. */
function short(command: string, keep: number, folders = kept) {
  const { head, parts } = apart(command);
  return head + parts.map((p) => without(p, keep, folders)).join(", ");
}
/** What each row says, among the commands of all rows: as much of its folders as tells it from
 * the others. */
export function rowWords(all: string[]) {
  const rows = new Map(
    all.map((command) => {
      for (let keep = 0; ; keep++) {
        const said = short(command, keep);
        if (
          said === command ||
          !all.some((o) => o !== command && short(o, keep) === said)
        )
          return [command, { said, less: short(command, keep, ends) }];
      }
    }),
  );
  return new Map(
    [...rows].map(([command, { said, less }]) => [
      command,
      // Not where another row would then say the same.
      [...rows].some(([o, row]) => o !== command && row.less === less)
        ? said
        : less,
    ]),
  );
}

export const rowId = (c: LeftCommand) => `${c.run}/${c.pid}/${c.start}`;
type Press = { row: LeftCommand; at: number };
type View = {
  agent: string;
  open: boolean;
  /** The open list's rows as they stand on screen. */
  order: LeftCommand[];
  /** The open list has said of more, over what is listed or new, and keeps the line. */
  saidOver: boolean;
  saidNew: boolean;
  /** The row pressed for the whole of its command. */
  full: string;
  /** The rows seen gone while open: they stay ended while the hub can't tell. */
  ended: Set<string>;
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
      order: view.open ? [] : this.rows(a),
      saidOver: false,
      saidNew: false,
      ended: new Set(),
      asking: undefined,
      full: "",
      pressed: new Map([...view.pressed].filter(([id]) => listed.has(id))),
    });
  }
  close(a: Agent) {
    if (this.of(a).open) this.toggle(a);
  }
  show(a: Agent, id: string) {
    this.change(a, { full: this.of(a).full === id ? "" : id });
  }
  ask(a: Agent, rows: LeftCommand[] | undefined) {
    this.change(a, { asking: rows });
  }
  /** The rows to draw: those listed, and the gone ones that keep their place. The open list's
   * are those it opened with, so that nothing comes under a finger: what ends stays, and what
   * is new is only counted (`unseen`) until it is opened again. */
  rows(a: Agent) {
    const view = this.of(a);
    // No list is not an empty one: the hub can't tell, and nothing is said. An open list keeps
    // its rows, so that no press on its way lands on what is behind it.
    if (!a.left) return view.open ? view.order : [];
    const listed = a.left.commands;
    const now = new Map(listed.map((c) => [rowId(c), c]));
    // Each keeps what was last said of it: a row that ends doesn't go back to what it said when
    // the list opened.
    if (view.open) {
      view.order.forEach(
        (c, i) => (view.order[i] = now.get(rowId(c)) ?? view.order[i]!),
      );
      return view.order;
    }
    const gone = [...view.pressed.values()]
      .map((p) => p.row)
      .filter((c) => !now.has(rowId(c)));
    return [...listed, ...gone].sort((x, y) => x.start - y.start);
  }
  /** How many are listed that the open list has no row for. */
  unseen(a: Agent) {
    const had = new Set(this.of(a).order.map(rowId));
    return a.left?.commands.filter((c) => !had.has(rowId(c))).length ?? 0;
  }
  state(a: Agent, c: LeftCommand): RowState {
    const view = this.of(a),
      id = rowId(c);
    if (a.left && !a.left.commands.some((x) => rowId(x) === id))
      view.ended.add(id);
    if (view.ended.has(id)) return "ended";
    const press = view.pressed.get(id);
    if (!press) return "";
    return this.now() - press.at < settled ? "ending" : "stuck";
  }
  async end(model: HubStore, a: Agent, rows: LeftCommand[]) {
    if (!a.box || !a.left || !model.online || !rows.length) return;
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
    order: [],
    saidOver: false,
    saidNew: false,
    full: "",
    ended: new Set(),
    asking: undefined,
    pressed: new Map(),
  };
}
