import { html, nothing } from "lit";
import type { HubStore } from "./model.ts";
import type { Subagent } from "./subagent.ts";
import "./age.ts";

// The words on a subagent's own page, apart from its conversation.

/** "Working · 3m", of one that runs. */
export function subagentWorking(model: HubStore, { agent, task }: Subagent) {
  const since = agent?.stale ? undefined : task!.startedAt;
  return html`<span class="mark mark--working" aria-hidden="true"></span
    ><span class="working-text"
      >Working${
        since === undefined
          ? nothing
          : html` ·
              <hub-age precise .since=${since} .now=${model.now}></hub-age>`
      }</span
    >`;
}

/** What stands in place of the message field. */
export const subagentDock = ({ agent }: Subagent) =>
  html`<div class="ended">
    Read
    only${agent ? html`. To change something, write to <bdi>${agent.label || agent.name}</bdi>.` : nothing}
  </div>`;

/** Said where its conversation would be, while there is none. */
export const subagentEmpty = (model: HubStore, { task }: Subagent) =>
  html`<p class="skeleton" role="status">
    ${
      // The hub found no file: it's about to be written, or gone.
      model.page?.stream.gen === "" && !task
        ? "This subagent’s conversation isn’t there anymore."
        : "Nothing written yet."
    }
  </p>`;
