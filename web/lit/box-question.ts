import { html, nothing } from "lit";
import { answerNote } from "../shared/box-status.ts";
import { markdown } from "./markdown-view.ts";
import type { AskQuestion, BoxQuestion } from "../shared/protocol.ts";

/** What a waiting plan, or something that can't be answered here, shows on its card
 * (ask.ts). `parts` are the whole ones once `ask.fetch` has brought them. The words are the
 * harness's: shown as text. */
export function readOnlyBody(
  plan: boolean,
  parts: AskQuestion[],
  q: BoxQuestion,
  /** Even what `ask.fetch` brought was cut. */
  truncated?: boolean,
) {
  if (plan)
    // Formatted as an agent's text is: it's something to read.
    return html`<div class="ask-plan prose" tabindex="0">
        ${
          parts[0]?.question
            ? markdown(parts[0].question)
            : html`<p>
                The agent has a plan, but its text didn’t come. Ask to see it,
                or approve it as it is.
              </p>`
        }
      </div>
      ${
        truncated
          ? html`<p class="box-question-more">The rest is too long to show.</p>`
          : q.clipped
            ? html`<p class="box-question-more">Shortened to fit.</p>`
            : nothing
      }`;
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

/** Under what can't be answered here. `stoppable`: the agent takes an Interrupt, so there is a
 * Stop to tell the user to press. */
export function readOnlyNote(q: BoxQuestion, stoppable: boolean) {
  if (!stoppable) return "Can’t be answered here yet.";
  // The hub's own words name no question to answer.
  return q.parts[0]?.question ===
    "The agent is waiting for something that can't be answered here yet."
    ? "Press Stop, then write what to do."
    : answerNote;
}
