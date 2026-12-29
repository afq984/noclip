import "./copy-button.ts";
import { html, nothing } from "lit";
import type { Clip } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { dayOrTime, time } from "./presentation.ts";

/** The whole of these texts as they were written: what the hub cut is read first. */
function whole(model: HubStore, parts: readonly Clip[]) {
  const join = (texts: string[]) => texts.join("\n\n");
  const had = parts.map((p) => (p.more ? model.readText(p.more.h) : p.text));
  // At once where that's possible: the clipboard takes a text only soon after the press.
  if (had.every((text) => text !== undefined)) return join(had);
  return Promise.all(
    parts.map((p) => (p.more ? model.wholeText(p.more.h) : p.text)),
  ).then(join);
}

/** "14:02", and with the day where that isn't today. */
function when(at: number) {
  const day = dayOrTime(at);
  return day === time(at) ? day : `${day} ${time(at)}`;
}

/** The quiet line under an answer, or under a message sent while a turn went on: when it was
 * said, and Copy. The time comes first, so that nothing moves as Copy's word changes. An answer
 * that may have begun before what's loaded (`partly`) has no Copy, which would give a part of it:
 * a press there reads on instead. */
export const saidLine = (
  model: HubStore,
  parts: readonly Clip[],
  at: number | undefined,
  partly: boolean,
  label = "Copy answer",
) =>
  html`<div class="msg-meta said-line">
    ${at ? html`<time datetime=${new Date(at).toISOString()}>${when(at)}</time>` : nothing}
    ${
      partly
        ? html`<button
            type="button"
            class="btn btn-quiet"
            ?disabled=${!model.online || model.readingEarlier}
            @click=${() => model.earlier()}
          >
            Load the rest to copy
          </button>`
        : html`<hub-copy
            look="btn btn-quiet"
            drawn="both"
            label=${label}
            .source=${() => whole(model, parts)}
          ></hub-copy>`
    }
  </div>`;

/** The small button beside the user's own bubble. */
export const copyOwn = (model: HubStore, message: Clip) =>
  html`<hub-copy
    class="own-copy"
    drawn="icon"
    look="btn btn-quiet"
    label="Copy message"
    .source=${() => whole(model, [message])}
  ></hub-copy>`;
