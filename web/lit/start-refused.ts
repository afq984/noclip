import { html, nothing } from "lit";
import type { HubMessage } from "../shared/protocol.ts";
import { homeRelative, picks, takesAgents, type Place } from "./agent-start.ts";
import { couldnt } from "./box-asks.ts";
import type { HubStore } from "./model.ts";

/** A start the hub refused: nothing was saved. */
export type Refusal = Extract<HubMessage, { t: "err" }>;

const words = {
  missing: "No such folder: ",
  not_folder: "Not a folder: ",
  no_access: "No access to ",
};

/** Why a start was refused, above the message (app-start-agent-ux.md section 4). A refused folder
 * is named as the hub resolved it. */
export function startRefused(
  model: HubStore,
  refusal: Refusal,
  use: (place: Place) => void,
) {
  const detail = refusal.detail;
  const { why, folder, from, boxFolder } = detail ?? {};
  // A hub that says no more than that a folder is bad is quoted, as for any other refusal.
  if (detail?.reason !== "folder" || !why || !folder)
    return html`<p class="box-notice" role="alert">
      ${couldnt("start", refusal)}
    </p>`;
  const link = from ? ` (from ${from})` : "";
  if (why !== "box_home")
    return html`<p class="box-notice" role="alert">
      ${words[why]}${folder}${link}
    </p>`;
  // What noclip does, not what a running agent can't: only the starting folder is checked.
  const box = model.boxes.find((b) => b.box === detail.box);
  const takes = takesAgents(model, box) && picks(model, box).length > 0;
  return html`<div class="box-notice start-refused" role="alert">
    <p>
      This folder is in
      ${box ? html`the box <b>${box.label}</b>` : "a box's home"}. noclip starts
      no host agents there, since they'd trust whatever the box left in it.
    </p>
    <p class="mono">${folder}${link}</p>
    ${
      // A box's journal folder has none: no box can use it.
      box && takes && boxFolder !== undefined
        ? html`<button
            type="button"
            class="btn"
            @click=${() => use({ box: box.box, folder: homeRelative(boxFolder) })}
          >
            Use box ${box.label}
          </button>`
        : nothing
    }
  </div>`;
}
