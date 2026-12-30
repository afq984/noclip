/** What stands where something of a box would be, until the box can answer (host-file.ts,
 * `fileDelay`). */
import { html, nothing } from "lit";
import type { fileDelay } from "./host-file.ts";
import type { HubStore } from "./model.ts";

export function boxWait(
  model: HubStore,
  delay: NonNullable<ReturnType<typeof fileDelay>>,
  pressed?: () => void,
) {
  const box = delay.start;
  return html`<p role="status">
      ${delay.heading ? html`<b>${delay.heading}</b> ` : nothing}${delay.words}
    </p>
    ${delay.failure ? html`<p role="alert">${delay.failure}</p>` : nothing}
    ${
      box
        ? html`<button
            type="button"
            class="btn"
            ?disabled=${!model.online || !!model.boxAsks.pending(box)}
            @click=${() => {
              pressed?.();
              void model.boxAsks.send(model, box, "start");
            }}
          >
            Start box
          </button>`
        : nothing
    }`;
}
