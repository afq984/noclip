import { html, nothing } from "lit";
import { ref } from "lit/directives/ref.js";
import { commentCount, type Comment } from "./comments.ts";
import { enterToSend } from "./enter.ts";
import { icon } from "./icons.ts";
import type { Range } from "./line-picking.ts";

// A comment where its lines are, and the phone's bar below them. The file view and, later,
// Changes draw both.

/** "Line 42", "Lines 42–48". */
export const lineRange = ({ from, to }: Range) =>
  to > from ? `Lines ${from}–${to}` : `Line ${from}`;

export type CardActions = {
  type(text: string): void;
  /** Keeps it as it stands, and closes its field. */
  done(): void;
  remove(): void;
  edit(): void;
};

const fit = (field: HTMLTextAreaElement) => {
  field.style.height = "auto";
  field.style.height = `${field.scrollHeight + 2}px`;
};

/** `range` is where the lines are now. With `focus`, a field that comes up takes the cursor. */
export function commentCard(
  c: Comment,
  range: Range,
  editing: boolean,
  focus: boolean,
  actions: CardActions,
) {
  const lines = lineRange(range);
  if (!editing)
    return html`<div class="comment" data-comment id=${`comment-${c.id}`}>
      <button
        type="button"
        class="comment-added"
        aria-label=${`Edit the comment on ${lines.toLowerCase()}: ${c.text}`}
        @click=${actions.edit}
      >
        ${range.to > range.from ? html`<small>${lines}</small>` : nothing}<span
          >${c.text}</span
        >
      </button>
    </div>`;
  return html`<div
    class="comment comment--writing"
    data-comment
    id=${`comment-${c.id}`}
  >
    <textarea
      rows="1"
      placeholder="Comment…"
      aria-label=${`Comment on ${lines.toLowerCase()}`}
      enterkeyhint="enter"
      .value=${c.text}
      ${ref((element) => {
        if (!(element instanceof HTMLTextAreaElement)) return;
        if (element.dataset.shown !== undefined) return;
        element.dataset.shown = "";
        // Once it has its value and its place.
        queueMicrotask(() => {
          if (!element.isConnected) return;
          fit(element);
          if (!focus) return;
          element.focus({ preventScroll: true });
          element.setSelectionRange(element.value.length, element.value.length);
          element.closest(".comment")!.scrollIntoView({
            block: "nearest",
            inline: "nearest",
          });
        });
      })}
      @input=${(event: Event) => {
        const field = event.target as HTMLTextAreaElement;
        fit(field);
        actions.type(field.value);
      }}
      @keydown=${(event: KeyboardEvent) => enterToSend(event, actions.done)}
    ></textarea>
    <div class="comment-actions">
      <button type="button" class="btn btn-quiet" @click=${actions.remove}>
        Delete
      </button>
      <button type="button" class="btn btn-primary" @click=${actions.done}>
        Add comment
      </button>
    </div>
  </div>`;
}

/** A comment whose lines the file no longer has in one place: above the text, with the lines
 * as they were. */
export function lostComment(c: Comment, card: unknown) {
  return html`<section class="comment-lost" data-comment>
    <p>The file has changed. Your comment was on these lines:</p>
    <pre>${c.lines.join("\n")}${c.more ? `\n(${c.more} more lines)` : ""}</pre>
    ${card}
  </section>`;
}

/** Below a file on a phone, where comments can be written: what a tap has marked, or how many
 * comments wait. */
export function commentBar(
  marked: Range | undefined,
  waiting: number,
  what: "line" | "paragraph",
  actions: { comment(): void; unmark(): void; write(): void },
) {
  return html`<div class="comment-bar" data-testid="comment-bar">
    ${
      marked
        ? html`<span role="status">${lineRange(marked)}</span>
            <button type="button" class="text-button" @click=${actions.comment}>
              Comment
            </button>
            <button
              type="button"
              class="icon-btn"
              aria-label="Unmark"
              @click=${actions.unmark}
            >
              ${icon("close")}
            </button>`
        : waiting
          ? html`<span>${commentCount(waiting)}</span>
              <button type="button" class="text-button" @click=${actions.write}>
                Write message
              </button>`
          : html`<span class="muted">Tap a ${what} to comment</span>`
    }
  </div>`;
}
