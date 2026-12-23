import { html, nothing } from "lit";
import { boxDropped, boxRecoveryText } from "../shared/recovery.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";
import type { BoxMessage } from "./box-send.ts";
import { boxHold } from "./boxes.ts";
import { heldFor } from "./catch-up.ts";
import type { HubStore } from "./model.ts";
import { time } from "./presentation.ts";

const twice = "Sending it again could deliver it twice.";

/** What to say of a message that needs the user: empty while it's on its way. */
function trouble(model: HubStore, m: BoxMessage): [string, risky?: boolean] {
  if (m.elsewhere)
    return m.posted
      ? [`May not have arrived: this device was paired again. ${twice}`, true]
      : ["Not sent: this device was paired again. Your text is kept."];
  if (m.rejected === "not_supported")
    return [
      "Not sent: this hub can't send to agents in boxes yet. Your text is kept.",
    ];
  if (m.rejected) return [`Not sent (${m.rejected}). Your text is kept.`];
  const s = m.state;
  if (!s) return [""];
  if (boxDropped(s)) return [boxRecoveryText(s)];
  if (s.state !== "done") return [""];
  // Kept only until the conversation shows it.
  if (s.receipt?.includes("started")) return [""];
  if (s.outcome !== "delivered")
    return [
      boxRecoveryText(s),
      s.outcome === "unknown" || s.outcome === "unconfirmed",
    ];
  const a = model.agent;
  const state = a?.driver?.state;
  return a?.driver?.run !== m.run || state === "stopped" || state === "failed"
    ? [
        `The agent's run ended before it started on this, so it may not have worked on it. ${twice}`,
        true,
      ]
    : [""];
}

function progress(model: HubStore, m: BoxMessage) {
  const s = m.state;
  if (!s)
    return m.first || model.boxSends.sendingNow(model, m)
      ? "Sending…"
      : "◷ Held on this device";
  if (s.state === "queued") {
    const held = model.agent && heldFor(model.agent);
    if (held) return held;
    const state = model.agent?.driver?.state;
    return state === "starting" || state === "initializing"
      ? "◷ Goes in when the agent is ready"
      : "◷ Waiting · goes in at a safe point";
  }
  if (s.state !== "done")
    return model.boxSends.unconfirmed(m) ? "Not confirmed yet" : "Sending…";
  return `✓ Taken by the agent ${time(s.at)}`;
}

/** The user's messages to the box agent on screen that its conversation doesn't show yet, or
 * that need a word. Only this device's own: nobody else's ever stands here. */
export function boxPending(
  model: HubStore,
  m: BoxMessage,
  events: TranscriptEvent[],
) {
  const [wrong, risky] = trouble(model, m);
  const echo = m.state?.promptUid;
  // The conversation can show it before the agent says it has started on it.
  if (!wrong && echo && events.some((e) => e.uid === echo)) return nothing;
  const sends = model.boxSends;
  const a = model.agent!;
  const said = html`<div class="msg-user pending">
    <span class="message-text">${m.text}</span>
  </div>`;
  // A start that failed is said below, with the way on (box-end.ts): the message only stands.
  if (a.driver?.state === "failed" && !a.driver.resume)
    return html`<article
      class="pending-message"
      data-testid="pending-message"
      data-rid=${m.rid}
    >
      ${said}
    </article>`;
  const cancel = sends.cancellable(model, m);
  return html`<article
    class="pending-message"
    data-testid="pending-message"
    data-rid=${m.rid}
  >
    ${said}
    ${
      wrong
        ? html`<div
            data-testid="send-refusal"
            class="refusal"
            role="alert"
            aria-live="assertive"
          >
            ${wrong}
            <button
              data-testid="send-again"
              data-once
              ?disabled=${!model.online || !!boxHold(model, a)}
              @click=${() => {
                if (
                  !risky ||
                  window.confirm("It may already be there. Send again?")
                )
                  void sends.again(model, m);
              }}
            >
              Send again
            </button>
            <button
              class="text-button"
              data-once
              @click=${() => {
                model.setDraft(
                  [model.draft, m.text].filter(Boolean).join("\n"),
                );
                sends.dismiss(model, m);
              }}
            >
              Edit retained text
            </button>
            <button
              class="text-button"
              data-once
              @click=${() => sends.dismiss(model, m)}
            >
              Dismiss
            </button>
          </div>`
        : html`<div class="msg-meta">
            ${progress(model, m)}
            ${
              cancel
                ? html`<button
                    class="btn btn-quiet"
                    data-once
                    ?disabled=${cancel === "wait"}
                    @click=${() => sends.takeBack(model, m)}
                  >
                    Cancel
                  </button>`
                : nothing
            }
          </div>`
    }
  </article>`;
}
