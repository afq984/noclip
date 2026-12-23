import { html, nothing } from "lit";
import { answerNote } from "../shared/box-status.ts";
import type { AskQuestion, BoxQuestion } from "../shared/protocol.ts";

/** What a waiting plan, or something else that can't be answered here, shows on its card
 * (ask.ts). `parts` are the whole ones once `ask.fetch` has brought them. The words are the
 * harness's: shown as text. */
export function readOnlyBody(
  plan: boolean,
  parts: AskQuestion[],
  q: BoxQuestion,
) {
  if (plan)
    // The text is set as a property: it keeps its lines, and the template's own would show too.
    return html`<div
        class="ask-plan"
        tabindex="0"
        .textContent=${
          parts[0]?.question ||
          "The agent has a plan and waits for your approval."
        }
      ></div>
      ${q.clipped ? html`<p class="box-question-more">Shortened to fit.</p>` : nothing}`;
  return html`<div class="ask-read-body" tabindex="0">
    ${parts.map(
      (part) =>
        html`${part.header ? html`<p class="box-question-head">${part.header}</p>` : nothing}
          <p class="box-question-text">${part.question}</p>
          ${
            part.options.length
              ? html`<ul>
                  ${part.options.map(
                    (o) =>
                      html`<li>
                        ${o.label}${o.description ? html`<span> — ${o.description}</span>` : nothing}
                      </li>`,
                  )}
                </ul>`
              : nothing
          }
          ${part.multiSelect ? html`<p class="box-question-more">Any number of these.</p>` : nothing}`,
    )}
    ${q.moreParts ? html`<p class="box-question-more">and ${q.moreParts} more</p>` : nothing}
    ${q.clipped ? html`<p class="box-question-more">Shortened to fit.</p>` : nothing}
  </div>`;
}

/** `stoppable`: the agent takes an Interrupt, so there is a Stop to tell the user to press. */
export function readOnlyNote(q: BoxQuestion, stoppable: boolean) {
  if (!stoppable)
    return q.kind === "plan"
      ? "Plans can’t be approved here yet."
      : "Can’t be answered here yet.";
  if (q.kind === "plan")
    return "Plans can’t be approved here yet. Press Stop, then write “go ahead” or what to change. It can then start right away.";
  // The hub's own words name no question to answer.
  return q.parts[0]?.question ===
    "The agent is waiting for something that can't be answered here yet."
    ? "Press Stop, then write what to do."
    : answerNote;
}
