import { Signal } from "signal-polyfill";
import type { Agent, BackgroundTask } from "../shared/protocol.ts";

// What runs in the background of a box's or the host's agent: the subagents, also those its
// turn waits for, and the commands (api.md, "Background work"). This is what the lists of them
// hold; task-line.ts draws them.

/** A row: a task that runs, or one that ended while the list was open. `ran` is how long it ran,
 * in ms; not there where the app can't tell. */
export type Row = BackgroundTask & { ended?: { ran?: number } };
type List = { open: boolean; all: boolean; rows: Row[] };

/** A list longer than this shows one fewer, and says how many more there are. */
export const atMost = 6;
/** With all of them shown, so many ended ones stay. The team's choice. */
const endedAtMost = 10;

const shut: List = { open: false, all: false, rows: [] };

const idOf = (a: Agent) => `${a.m}/${a.term}`;

/** The rows as they were, with what has ended marked where it stands and what is new at the
 * end, so that no row moves up under the finger. Only when there are too many do ended ones go,
 * from the top: none keeps one that runs out of view, and they don't pile up beside a command
 * that never ends. */
function merge(
  { rows, all }: List,
  tasks: BackgroundTask[],
  now: number | undefined,
) {
  const running = new Map(tasks.map((task) => [task.id, task]));
  const kept = rows.flatMap((row): Row[] => {
    const task = running.get(row.id);
    // One that was told to go on is listed anew, at the end.
    if (row.ended) return task ? [] : [row];
    if (task) {
      running.delete(row.id);
      return [task];
    }
    const ran =
      now === undefined || row.startedAt === undefined
        ? undefined
        : Math.max(0, now - row.startedAt);
    return [{ ...row, ended: ran === undefined ? {} : { ran } }];
  });
  const merged: Row[] = [...kept, ...running.values()];
  let over = merged.length - (all ? tasks.length + endedAtMost : atMost);
  return merged.filter((row) => !row.ended || over-- <= 0);
}

/** Which agents' lists are open, and the rows of those. Never saved. */
export class TaskLists {
  private lists = new Signal.State(new Map<string, List>());
  /** Until when a task may be found gone that ended unseen, while the app was away. */
  private unseen = 0;
  of(a: Agent) {
    return this.lists.get().get(idOf(a)) ?? shut;
  }
  private put(a: Agent, list: List) {
    this.lists.set(new Map(this.lists.get()).set(idOf(a), list));
  }
  toggle(a: Agent) {
    this.put(
      a,
      this.of(a).open
        ? shut
        : { open: true, all: false, rows: a.background?.tasks ?? [] },
    );
  }
  all(a: Agent) {
    this.put(a, { ...this.of(a), all: true });
  }
  /** These agents' records have come. `now` is by the hub's clock. */
  seen(agents: Agent[], now: number) {
    const late = Date.now() < this.unseen;
    for (const a of agents) {
      const list = this.of(a);
      if (!list.open) continue;
      const tasks = a.background?.tasks;
      // With the last one the line goes, and what had ended with it.
      this.put(
        a,
        tasks?.length
          ? {
              ...list,
              rows: merge(list, tasks, late ? undefined : now),
            }
          : { open: true, all: false, rows: [] },
      );
    }
  }
  offline() {
    this.unseen = Infinity;
  }
  /** The hub is there again, and what was missed comes at once. */
  back() {
    if (this.unseen) this.unseen = Date.now() + 5000;
  }
}
