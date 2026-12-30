import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { attachmentName, type FilePlace } from "../shared/files.ts";
import { changeTitle, isDeleted } from "./change-card.ts";
import type { LineComment } from "../shared/protocol.ts";
import { sentID } from "./change-comments.ts";
import {
  changeBox,
  commentCount,
  commentName,
  commentPlace,
  commentsOf,
  dropComment,
  dropComments,
  takesChanges,
  type Comment,
} from "./comments.ts";
import { inBox } from "./host-file.ts";
import { placeName } from "./boxes.ts";
import type { FileSelection } from "./file-view.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";
import type { ChangePlace } from "./state.ts";
import { SheetElement } from "./sheet.ts";

// Comments on lines where they're seen apart from their file: the chip above the message field,
// its list, and a message that took them.

const label = (m: HubStore, machine: string) =>
  inBox(machine) ? placeName(m, machine) + " · " : "";

/** In the tray above the field. No × of its own: one press would delete several texts. */
export function commentChip(
  model: HubStore,
  comments: readonly Comment[],
  open: (trigger: HTMLElement) => void,
) {
  const files = [...new Set(comments.map((c) => c.path))];
  // All on one revision of one change, that says more than a file's name.
  const [first] = comments;
  const revision = comments.every(
    (c) =>
      c.change &&
      c.change.id === first!.change?.id &&
      c.change.revision === first!.change.revision,
  )
    ? first!.change!.revision
    : undefined;
  return html`<button
    type="button"
    class="att att--comments"
    data-testid="comment-chip"
    @click=${(event: Event) => open(event.currentTarget as HTMLElement)}
  >
    <span class="file-ext">${icon("chat")}</span>
    <span class="att-text"
      ><b>${commentCount(comments.length)}</b
      ><small
        >${label(model, model.agent!.m)}${
          revision
            ? `Revision ${revision}`
            : files.length === 1
              ? attachmentName(files[0]!.slice(files[0]!.lastIndexOf("/") + 1))
              : `${files.length} files`
        }</small
      ></span
    >
  </button>`;
}

/** One comment in a list: its place and words. Away from a change, "keys.go:50" alone would
 * read as a comment on a file, so the change is named too. */
export function commentRow(
  model: HubStore,
  machine: string,
  c: LineComment & { title?: string },
  /** Without it the comment is only read. */
  open: ((event: Event) => void) | undefined,
) {
  const { words } = commentName(c),
    place = label(model, machine) + attachmentName(commentPlace(c)),
    at = c.change,
    deleted = !!at && isDeleted(model, changeBox(machine), at.id);
  // A sent comment has no title: the conversation may.
  const title =
    at &&
    (c.title ?? changeTitle(model, changeBox(machine), at.id, at.revision));
  const said = html`${
      at
        ? html`<small class="comment-of"
              ><span>${`${place} · `}</span
              ><span class="comment-change"
                >${
                  deleted
                    ? `Change ${at.id} · Deleted`
                    : title
                      ? html`<bdi>${attachmentName(title)}</bdi
                          ><span> · revision ${at.revision}</span>`
                      : `revision ${at.revision} of a change`
                }</span
              ></small
            >${words ? html`<small>${words}</small>` : nothing}`
        : html`<small>${place}${words ? ` · ${words}` : ""}</small>`
    } <span>${c.text}</span>`;
  return open
    ? html`<button type="button" class="comment-row" @click=${open}>
        ${said}
      </button>`
    : html`<div class="comment-row">${said}</div>`;
}

/** Whether there's a change to open at a comment: one that isn't deleted, on a hub that does
 * that box's. */
const opens = (model: HubStore, machine: string, change: string) =>
  takesChanges(model, changeBox(machine)) &&
  !isDeleted(model, changeBox(machine), change);

/** Asks the screen to show a change's revision at a comment on it. */
function showChange(
  from: Element,
  machine: string,
  c: LineComment & { title?: string; id?: string },
) {
  const { id: change, revision } = c.change!;
  from.dispatchEvent(
    new CustomEvent<ChangePlace>("chat-change", {
      bubbles: true,
      detail: {
        box: changeBox(machine),
        change,
        revision,
        // A sent comment doesn't have it: the view has it once it has read the change.
        title: c.title ?? "Change",
        comment: c.id ?? sentID(c),
      },
    }),
  );
}

/** Asks the screen to show a comment's file at its lines, as a link to it would. */
function show(
  from: Element,
  link: FilePlace,
  trigger: HTMLElement | undefined,
) {
  from.dispatchEvent(
    new CustomEvent<FileSelection>("chat-file", {
      bubbles: true,
      detail: { link, ...(trigger ? { trigger } : {}) },
    }),
  );
}
const place = (machine: string, c: LineComment): FilePlace => ({
  machine,
  path: c.path,
  line: c.line,
  ...(c.endLine ? { endLine: c.endLine } : {}),
  near: true,
});

/** The comments of a message that took them: three, and the rest when asked for. */
@customElement("hub-sent-comments")
export class HubSentComments extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor machine = "";
  @property({ attribute: false }) accessor comments: LineComment[] = [];
  @state() private accessor all = false;

  protected createRenderRoot() {
    return this;
  }
  protected render() {
    const shown = this.all ? this.comments : this.comments.slice(0, 3);
    const rest = this.comments.length - shown.length;
    return html`${shown.map((c) => {
      // A deleted change has nothing to open.
      const gone = c.change && !opens(this.model, this.machine, c.change.id);
      return commentRow(
        this.model,
        this.machine,
        c,
        gone
          ? undefined
          : (event) => {
              if (c.change) return showChange(this, this.machine, c);
              show(
                this,
                place(this.machine, c),
                event.currentTarget as HTMLElement,
              );
            },
      );
    })}${
      rest
        ? html`<button
            type="button"
            class="text-button"
            @click=${() => (this.all = true)}
          >
            ${rest} more
          </button>`
        : nothing
    }`;
  }
}

/** The comments that wait for an agent's next message. */
@customElement("hub-comments-sheet")
export class HubCommentsSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor m = "";
  @property() accessor term = "";
  /** The chip, which gets the focus back. */
  @property({ attribute: false }) accessor chip: HTMLElement | undefined;

  private get agent() {
    return { m: this.m, term: this.term };
  }
  protected updated() {
    if (!commentsOf(this.model, this.agent).length) this.close();
  }
  protected render() {
    const comments = commentsOf(this.model, this.agent);
    if (!comments.length) return nothing;
    return this.sheet(
      "Comments",
      html`<h2 class="model-title">${commentCount(comments.length)}</h2>
        <ul class="comment-list">
          ${comments.map(
            (c) =>
              html`<li>
                ${commentRow(
                  this.model,
                  this.m,
                  c,
                  // Where there's no change to open, the words are to be read here.
                  c.change && !opens(this.model, this.m, c.change.id)
                    ? undefined
                    : () => {
                        if (c.change) showChange(this, this.m, c);
                        else
                          show(
                            this,
                            { ...place(this.m, c), comment: c.id },
                            this.chip,
                          );
                        this.close();
                      },
                )}
                <button
                  type="button"
                  class="icon-btn"
                  aria-label=${`Delete the comment on ${attachmentName(commentPlace(c))}`}
                  @click=${() => dropComment(this.model, this.agent, c.id)}
                >
                  ${icon("delete")}
                </button>
              </li>`,
          )}
        </ul>
        ${
          comments.length > 1
            ? html`<div class="sheet-end">
                <button
                  type="button"
                  class="btn btn-quiet"
                  data-once
                  @click=${() => {
                    if (
                      window.confirm(`Delete all ${comments.length} comments?`)
                    )
                      dropComments(this.model, this.agent);
                  }}
                >
                  Delete all
                </button>
              </div>`
            : nothing
        }`,
    );
  }
}

declare global {
  interface HTMLElementEventMap {
    "chat-file": CustomEvent<FileSelection>;
    "chat-change": CustomEvent<ChangePlace>;
  }
  interface HTMLElementTagNameMap {
    "hub-sent-comments": HubSentComments;
    "hub-comments-sheet": HubCommentsSheet;
  }
}
