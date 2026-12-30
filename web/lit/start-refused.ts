import { html, nothing } from "lit";
import { encodedBytes } from "../shared/box-budget.ts";
import { attachmentName } from "../shared/files.ts";
import type { HubMessage } from "../shared/protocol.ts";
import {
  homeRelative,
  picks,
  shownFolder,
  takesAgents,
  type Place,
} from "./agent-start.ts";
import { copyFailure } from "./box-files.ts";
import { couldnt } from "./box-asks.ts";
import type { HubStore } from "./model.ts";

/** A start the hub refused, and what it had asked for: nothing was saved. */
export type Refusal = Extract<HubMessage, { t: "err" }> & { asked: Place };

/** What leads a refused folder's name. A box has its own folders, so it's named. */
const words = (box?: string) => {
  const at = box === undefined ? "" : ` in box ${box}`;
  return {
    missing: `No such folder${at}: `,
    not_folder: `Not a folder${at}: `,
    no_access: box === undefined ? "No access to " : `No access${at}: `,
  };
};

// The forms the hub refuses whatever the box's state, with no reason given (`badFolder`,
// internal/hub/api/boxes.go).
const badPath = (folder: string) =>
  folder !== "" &&
  folder !== "/" &&
  (encodedBytes(folder.replace(/^\/host(?=\/)/, "")) - 2 > 256 ||
    /\p{Cc}/u.test(folder) ||
    folder
      .replace(/^\//, "")
      .split("/")
      .some((part) => !part || part === "." || part === ".."));

/** A refused folder the hub says no more about, in words, or "" if the folder isn't why. */
export function plainFolder(model: HubStore, refusal: Refusal) {
  const { box, folder } = refusal.asked;
  if (refusal.code === "bad_request" && badPath(folder))
    return `Can't use this path: ${attachmentName(shownFolder(folder))}. Leave out ".", ".." and doubled slashes.`;
  if (refusal.detail?.reason !== "folder") return "";
  const at = model.boxes.find((b) => b.box === box);
  return at && at.kind !== "host"
    ? `Box ${at.label} can't use this folder: ${attachmentName(shownFolder(folder))}`
    : `Can't start in this folder: ${attachmentName(shownFolder(folder))}`;
}

/** Why a start was refused, above the message (app-start-agent-ux.md section 4). A refused folder
 * is named as the hub resolved it. */
export function startRefused(
  model: HubStore,
  refusal: Refusal,
  use: (place: Place) => void,
) {
  // Its chip says which, and what to do.
  const file =
    refusal.code === "file_gone"
      ? "Couldn't start: the hub no longer has one of the files. Attach it again."
      : refusal.code === "too_large"
        ? "Couldn't start: the files are too much for one message. Remove some."
        : "";
  const failure = copyFailure(
    refusal.code,
    model.boxes.find((b) => b.box === refusal.asked.box)?.label ??
      refusal.asked.box,
    "Couldn't start",
  );
  if (file || failure)
    return html`<p class="box-notice" role="alert">${file || failure}</p>`;
  const detail = refusal.detail;
  const { why, folder, from, boxFolder } = detail ?? {};
  const at = model.boxes.find((b) => b.box === refusal.asked.box);
  const said = words(at && at.kind !== "host" ? at.label : undefined);
  const explained =
    detail?.reason === "folder" &&
    !!folder &&
    (why === "box_home" || (!!why && why in said));
  if (!explained)
    return html`<p class="box-notice" role="alert">
      ${plainFolder(model, refusal) || couldnt("start", refusal)}
    </p>`;
  const link = from ? ` (from ${from})` : "";
  if (why !== "box_home")
    return html`<p class="box-notice" role="alert">
      ${said[why as keyof typeof said]}${attachmentName(folder!)}${attachmentName(link)}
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
    <p class="mono">${attachmentName(folder!)}${attachmentName(link)}</p>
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
