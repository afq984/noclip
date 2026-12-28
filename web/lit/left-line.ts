// The line under a conversation for what its ended runs left running; left.ts holds the state.
// It only opens the list (left-sheet.ts): the conversation moves, so nothing to press is in it.
import { html, nothing } from "lit";
import { beforeResume, counted, leftCount } from "./left.ts";
import type { HubStore } from "./model.ts";

export function leftLine(model: HubStore) {
  const a = model.agent;
  if (!a?.box) return nothing;
  const ends = model.leftEnds;
  const rows = ends.rows(a);
  // Nothing is said while the hub can't tell, also with the list open over it.
  if (!a.left || !rows.length) return nothing;
  const listed = a.left.commands.length;
  return html`<div class="tasks" data-testid="left-running">
    <button
      type="button"
      class="task-row tasks-toggle"
      aria-haspopup="dialog"
      @click=${() => ends.toggle(a)}
    >
      <span
        >${listed ? `${counted(leftCount(a))} left running${beforeResume(a, rows)}` : `${counted(rows.length)} ended`}</span
      ><span class="chev" aria-hidden="true"></span>
    </button>
  </div>`;
}
