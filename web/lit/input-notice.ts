import { html, nothing } from "lit";
import type { HubStore, InputOrigin } from "./model.ts";
export function inputNotice(model: HubStore, origin: InputOrigin) {
  const notice = model.inputNotice;
  return notice?.origin === origin
    ? html`<div
        class="notice notice--danger"
        role="alert"
        data-testid="input-refusal"
      >
        <span>${notice.label} wasn't sent. ${notice.reason}</span
        ><button
          class="btn btn-quiet"
          @click=${() => model.dismissInputNotice()}
        >
          Dismiss
        </button>
      </div>`
    : nothing;
}
