import { html, nothing } from "lit";
import type { Cleared, Page } from "../shared/protocol.ts";
import { beginsCleared, earlierPath } from "./clear.ts";
import type { HubStore } from "./model.ts";
import { dayOrTime, time } from "./presentation.ts";
import { openOver } from "./subagent.ts";

/** The line that a cleared conversation begins with, in place of the command. */
export function clearedLine(model: HubStore, { at, before }: Partial<Cleared>) {
  const day = at && dayOrTime(at);
  const when = !at
    ? ""
    : day === time(at)
      ? ` at ${day}`
      : ` ${day}, ${time(at)}`;
  return html`<p class="boundary" data-testid="cleared">
    Cleared${when}${
      before
        ? html` ·
            <button
              type="button"
              class="text-button"
              @click=${() => openOver(model, earlierPath(model.machine, before))}
            >
              Show earlier conversation
            </button>`
        : nothing
    }
  </p>`;
}

/** The same above the first event, where that isn't the command: a subagent that ran over the
 * /clear goes on without one. */
export const clearedAbove = (model: HubStore, page: Page | undefined) =>
  page?.cleared && page.fromStart && !beginsCleared(page)
    ? clearedLine(model, page.cleared)
    : nothing;
