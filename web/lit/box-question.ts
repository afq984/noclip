import { html, nothing } from "lit";
import { answerNote } from "../shared/box-status.ts";
import type { Agent, BoxQuestion } from "../shared/protocol.ts";

/** One question as the harness asked it. Its words are the harness's: shown as text. */
function asked(question: BoxQuestion) {
  return html`${question.parts.map(
    (part) =>
      html`${part.header ? html`<p class="box-question-head">${part.header}</p>` : nothing}
        <p class="box-question-text">${part.question}</p>
        ${
          part.options?.length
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
        ${part.multiple ? html`<p class="box-question-more">Any number of these.</p>` : nothing}`,
  )}
  ${question.moreParts ? html`<p class="box-question-more">and ${question.moreParts} more</p>` : nothing}
  ${question.clipped ? html`<p class="box-question-more">Shortened to fit.</p>` : nothing}`;
}

/**
 * A box or host agent's open questions, to read only (tasks/first-day-ux-2.md, point 1).
 * `stoppable`: the agent takes an Interrupt, so there is a Stop to tell the user to press.
 */
export function boxQuestions(a: Agent, stoppable: boolean) {
  if (!a.questions?.length) return nothing;
  const more = a.moreQuestions;
  return html`<section class="box-question" aria-label="The agent asks">
    <div class="box-question-body" tabindex="0">
      ${a.questions.map((q) => html`<div>${asked(q)}</div>`)}
      ${more ? html`<p class="box-question-more">and ${more} more ${more === 1 ? "question" : "questions"}</p>` : nothing}
    </div>
    <p class="box-question-note">
      ${stoppable ? answerNote : "Can’t be answered here yet."}
    </p>
  </section>`;
}
