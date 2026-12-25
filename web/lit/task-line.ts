import { html, nothing } from "lit";
import { repeat } from "lit/directives/repeat.js";
import type { Agent } from "../shared/protocol.ts";
import { span } from "./age.ts";
import type { HubStore } from "./model.ts";
import { openSubagent } from "./subagent.ts";
import { atMost, type Row } from "./tasks.ts";

/** The line under "Working", and opened, a row for each task. */
export function taskLine(model: HubStore) {
  const a = model.agent;
  const background = a?.background;
  const tasks = background?.tasks;
  if (
    !a?.box ||
    !tasks?.length ||
    a.driver?.state === "stopping" ||
    model.agentStops.underWay(a)
  )
    return nothing;
  const list = model.tasks.of(a);
  const rows: Row[] = list.open && list.rows.length ? list.rows : tasks;
  const agents = background!.agents ?? 0,
    commands = background!.commands ?? 0;
  if (agents + commands === 1 && rows.length === 1)
    return html`<div class="tasks" data-testid="tasks">
      ${line(model, a, rows[0]!, true)}
    </div>`;
  const counts = [
    agents ? `${agents} subagent${agents > 1 ? "s" : ""}` : "",
    commands ? `${commands} command${commands > 1 ? "s" : ""}` : "",
  ]
    .filter(Boolean)
    .join(", ");
  const shown =
    list.all || rows.length <= atMost ? rows : rows.slice(0, atMost - 1);
  // Those the hub had no room to list are counted and no more.
  const unlisted = Math.max(0, agents + commands - tasks.length),
    hidden = rows.length - shown.length;
  return html`<div class="tasks" data-testid="tasks">
    <button
      type="button"
      class="task-row tasks-toggle"
      aria-expanded=${list.open}
      @click=${() => model.tasks.toggle(a)}
    >
      <span>${counts} running</span
      ><span class="chev" aria-hidden="true"></span>
    </button>
    ${
      list.open
        ? html`<ul>
            ${repeat(
              shown,
              (row) => row.id,
              (row) =>
                html`<li class=${row.ended ? "task-row--ended" : ""}>
                  ${line(model, a, row, false)}
                </li>`,
            )}
            ${
              hidden
                ? html`<li>
                    <button
                      type="button"
                      class="task-row"
                      @click=${() => model.tasks.all(a)}
                    >
                      ${hidden + unlisted} more
                    </button>
                  </li>`
                : unlisted
                  ? html`<li class="task-row task-row--ended">
                      and ${unlisted} more
                    </li>`
                  : nothing
            }
          </ul>`
        : nothing
    }
  </div>`;
}

/** One task. A subagent's opens its conversation; a workflow, which has no type, has none. */
function line(model: HubStore, a: Agent, task: Row, alone: boolean) {
  const inside = html`${words(task, alone)}${time(model, a, task)}`;
  const open =
    task.kind === "agent" && task.type
      ? openSubagent(model, task.id)
      : undefined;
  return open
    ? html`<button type="button" class="task-row" @click=${open}>
        ${inside}<span class="chev" aria-hidden="true"></span>
      </button>`
    : html`<div class="task-row">${inside}</div>`;
}

/** What a task is. `alone`, its row is the whole line, and says which kind it is of. */
function words(task: Row, alone: boolean) {
  const kind = task.kind === "command" ? "Command" : "Subagent";
  // A command's own words don't tell it from a subagent's, so it says so in a list too.
  const lead = alone || task.kind === "command" ? kind : "";
  const said = task.description || task.type;
  return html`<span class="task-words"
    >${said ? html`${lead ? `${lead} · ` : ""}<bdi>${said}</bdi>` : kind}</span
  >`;
}

/** How long it has run, or ran; nothing where its start isn't known. */
function time(model: HubStore, a: Agent, task: Row) {
  if (task.ended)
    return html`<span class="task-time"
      >Ended${task.ended.ran === undefined ? "" : ` · ${span(Math.floor(task.ended.ran / 1000))}`}</span
    >`;
  if (task.startedAt === undefined) return nothing;
  // An agent out of contact keeps what was last known, and nothing counts on.
  return html`<span class="task-time"
    >${
      a.stale && a.asOf !== undefined
        ? span(Math.max(0, Math.floor((a.asOf - task.startedAt) / 1000)))
        : html`<hub-age
            precise
            .since=${task.startedAt}
            .now=${model.now}
          ></hub-age>`
    }</span
  >`;
}
