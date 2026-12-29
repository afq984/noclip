import { html, nothing } from "lit";
import { ifDefined } from "lit/directives/if-defined.js";
import { ref } from "lit/directives/ref.js";
import { shownText } from "./code-lines.ts";
import {
  commentCount,
  commentName,
  inQuotes,
  removedRange,
  type Comment,
} from "./comments.ts";
import { enterToSend } from "./enter.ts";
import { icon } from "./icons.ts";
import type { Range } from "./line-picking.ts";

// A comment where its lines are, and the phone's bar below them. The file view and, later,
// Changes draw both.

/** "Line 42", "Lines 42–48". */
export const lineRange = ({ from, to }: Range) =>
  to > from ? `Lines ${from}–${to}` : `Line ${from}`;

/** What a comment is on: `on` as it's read out, `above` as it stands over its words. Selected
 * text is named by itself, behind the lines where those have `numbers` to be known by. */
export type Names = {
  on: string;
  above?: string | undefined;
  numbers?: true;
};

export const lineNames = (range: Range): Names => ({
  on: lineRange(range).toLowerCase(),
  above: lineRange(range),
  numbers: true,
});

/** In prose, which shows no line numbers, a comment is on `kinds`: a paragraph, a list item. */
export const partNames = (kinds: readonly string[]): Names => {
  if (kinds.length < 2)
    return { on: kinds[0]?.toLowerCase() ?? "this part", above: kinds[0] };
  const parts = `${kinds.length} parts`;
  return { on: parts, above: parts };
};

export type CardActions = {
  type(text: string): void;
  /** Keeps it as it stands, and closes its field. */
  done(): void;
  remove(): void;
  edit(): void;
  /** It's a new comment with nothing written: there's nothing to delete. */
  blank: boolean;
};

const fit = (field: HTMLTextAreaElement) => {
  const scrolled = field.scrollTop;
  field.style.height = "auto";
  field.style.height = `${field.scrollHeight + 2}px`;
  // Where it's held to less than its words, as above a phone's keyboard, it stays where it
  // was, or at the end with the cursor there.
  field.scrollTop =
    field.selectionEnd === field.value.length ? field.scrollHeight : scrolled;
};

/** What a comment on selected text says above its words: by the lines the text has now, where
 * the view shows numbers. */
function selected(c: Comment, at: Range | undefined, numbers?: true) {
  // A change's lines don't move, and `at` counts its rows, not their numbers.
  if (c.change) at = undefined;
  const removed = removedRange(c);
  if (removed) return `${removed} ${commentName(c).words}`;
  const { endLine, ...rest } = c;
  const now = at
    ? { ...rest, line: at.from, ...(at.to > at.from ? { endLine: at.to } : {}) }
    : c;
  const { place, plural, words, alone } = commentName(now);
  return numbers ? `${plural ? "Lines" : "Line"} ${place} ${words}` : alone;
}

/** A comment that has gone with a message, where its lines are: it isn't changed any more. */
export function sentCard(c: Comment, on: string, sent: string, at: Range) {
  return html`<div
    class="comment comment--sent"
    data-comment
    data-selection=${ifDefined(c.selection && JSON.stringify(c.selection))}
    data-first=${at.from}
    data-last=${at.to}
    id=${`comment-${c.id}`}
  >
    <small>${c.selection ? selected(c, at, true) : on} · Sent ${sent}</small>
    <p>${c.text}</p>
  </div>`;
}

/** `names` is what it's on now, and `at` its lines where the text has them, which a line is
 * drawn from (range-lines.ts). With `focus`, a field that comes up takes the cursor. */
export function commentCard(
  c: Comment,
  { on, above, numbers }: Names,
  at: Range | undefined,
  editing: boolean,
  focus: boolean,
  actions: CardActions,
) {
  const said = c.selection ? selected(c, at, numbers) : above;
  const label = said ? html`<small>${said}</small>` : nothing;
  if (!editing)
    return html`<div
      class="comment"
      data-comment
      data-selection=${ifDefined(c.selection && JSON.stringify(c.selection))}
      data-first=${ifDefined(at?.from)}
      data-last=${ifDefined(at?.to)}
      id=${`comment-${c.id}`}
    >
      <button
        type="button"
        class="comment-added"
        aria-label=${`Edit the comment on ${on}: ${c.text}`}
        @click=${actions.edit}
      >
        ${label}<span>${c.text}</span>
      </button>
    </div>`;
  return html`<div
    class="comment comment--writing"
    data-comment
    data-selection=${ifDefined(c.selection && JSON.stringify(c.selection))}
    data-first=${ifDefined(at?.from)}
    data-last=${ifDefined(at?.to)}
    id=${`comment-${c.id}`}
  >
    ${label}
    <textarea
      rows="1"
      placeholder="Comment…"
      aria-label=${`Comment on ${on}`}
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
        // The buttons stay in sight as the words grow.
        field.closest(".comment")!.scrollIntoView({ block: "nearest" });
        actions.type(field.value);
      }}
      @keydown=${(event: KeyboardEvent) => enterToSend(event, actions.done)}
    ></textarea>
    <div class="comment-actions">
      <button type="button" class="btn btn-quiet" @click=${actions.remove}>
        ${actions.blank ? "Cancel" : "Delete"}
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
    <pre>
${shownText(c.lines.join("\n"))}${c.more ? `\n(${c.more} more lines)` : ""}</pre>
    ${card}
  </section>`;
}

/** Below a file on a phone, where comments can be written: the selected words, else what a tap
 * has marked, or how many comments wait. `selectable` says that words can be selected for one. */
export function commentBar(
  marked: string | undefined,
  waiting: number,
  what: "line" | "paragraph",
  actions: {
    comment(): void;
    unmark(): void;
    write(): void;
    /** A press on **Comment** for selected words begins, before the tap can clear them. */
    press(): void;
    commentSelected(): void;
  },
  { words, selectable }: { words: string | undefined; selectable: boolean },
) {
  return html`<div class="comment-bar" data-testid="comment-bar">
    ${
      words
        ? html`<span class="comment-words" role="status"
              >${inQuotes(words)}</span
            >
            <button
              type="button"
              class="text-button"
              @pointerdown=${actions.press}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${actions.commentSelected}
            >
              Comment
            </button>`
        : marked
          ? html`<span role="status">${marked}</span>
              <button
                type="button"
                class="text-button"
                @click=${actions.comment}
              >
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
                <button
                  type="button"
                  class="text-button"
                  @click=${actions.write}
                >
                  Write message
                </button>`
            : html`<span class="muted"
                >Tap a ${what}${selectable ? " or select text" : ""} to
                comment</span
              >`
    }
  </div>`;
}
