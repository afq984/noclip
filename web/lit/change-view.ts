import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { guard } from "lit/directives/guard.js";
import { ifDefined } from "lit/directives/if-defined.js";
import { ref } from "lit/directives/ref.js";
import { repeat } from "lit/directives/repeat.js";
import { SignalWatcher } from "@lit-labs/signals";
import { uuid4 } from "../shared/uuid.ts";
import { attachmentName } from "../shared/files.ts";
import { boxMachine } from "../shared/box-address.ts";
import type {
  ChangeContent,
  CommentSelection,
  FileDiff,
  SentChangeComment,
} from "../shared/protocol.ts";
import {
  changePath,
  lineOf,
  takesLineComments,
  quoteRows,
  quotesRows,
  rowsOfComment,
  sentID,
} from "./change-comments.ts";
import { fromAgent, latestRevision } from "./change-card.ts";
import {
  changeHunks,
  changeNotes,
  type ChangeHunk,
  type ChangeRow,
} from "./change-rows.ts";
import { hunkLines, type CodePart } from "./code-colours.ts";
import { filled, fitted, hung, shownText } from "./code-lines.ts";
import {
  commentBar,
  commentCard,
  lineRange,
  sentCard,
} from "./comment-card.ts";
import { CommentField } from "./comment-field.ts";
import { commentRow } from "./comment-list.ts";
import {
  commentsOf,
  commentsOwner,
  takesChanges,
  removedRange,
  type Comment,
} from "./comments.ts";
import { dayOrTime, namedFile, shownFile } from "./presentation.ts";
import { deskWidth } from "./file-view.ts";
import { icon } from "./icons.ts";
import { blockLines, wrappedRows } from "./line-blocks.ts";
import { byTap, LinePicking, type Range } from "./line-picking.ts";
import { RangeLines } from "./range-lines.ts";
import { SelectingForComment, type Selected } from "./select-comment.ts";
import { selectionIn } from "./selected-text.ts";
import type { HubStore } from "./model.ts";
import { keepTab, PaneEscape } from "./side-pane.ts";
import type { ChangePlace } from "./state.ts";

/** A diff the hub is too busy to give is asked for again in a moment, this often. */
const busyTries = 3;
const busyWait = 2_000;

/** Why there's nothing to show, and whether asking again may help. */
type Refused = { words: string; again?: true };
/** By what one of `change.content`'s addresses answered, where asking again wouldn't help. */
const failed: Record<number, string> = {
  404: "This change isn't available.",
  422: "This change can't be read.",
};

/** Why the hub won't open a revision, where asking again wouldn't help. */
function forGood(reply: { t: string; code?: string }): Refused | undefined {
  if (reply.t !== "err") return;
  if (reply.code === "not_found")
    return { words: "This change isn't here anymore." };
  if (reply.code === "not_supported")
    return { words: "noclip can't show changes here." };
  return;
}

const deleted: Refused = { words: "This change was deleted." };

/** What an address of `change.content` gives: the status, and the value of a whole answer. No
 * status where the connection failed. */
async function fetched<T>(url: string) {
  let status = 0;
  try {
    const response = await fetch(url);
    status = response.status;
    if (response.ok) return { status, value: (await response.json()) as T };
  } catch {
    // The connection failed.
  }
  return { status };
}

/** Whether to ask for the revision again: its address has run out, so that a new one is due, or
 * the hub is busy, which it may not be in a moment. */
async function askAgain(status: number, tries: number) {
  if (status === 503 && tries < busyTries) {
    await new Promise((next) => setTimeout(next, busyWait));
    return true;
  }
  return status === 403 && !tries;
}

const files = (n: number) => `${n} file${n === 1 ? "" : "s"}`;
const what = { add: "New", delete: "Deleted", copy: "Copy" } as Record<
  FileDiff["op"],
  string | undefined
>;
const counts = (added: number, removed: number) =>
  html`<span class="add">+${added}</span> <span class="del">−${removed}</span>`;
/** Nothing where nothing was added or removed: a binary file, a mode, an empty one. */
const countsOf = ({ added, removed }: FileDiff) =>
  added || removed
    ? html`<span class="change-counts">${counts(added, removed)}</span>`
    : nothing;

/** A file of the change, and its rows: `first` is the number its first row has among all the
 * rows of the change, the first of those being 1. `digits`, the same for all of them, is how many
 * the highest line number of the change has: the code starts at one place all the way down. */
type Section = {
  file: FileDiff;
  path: string;
  hunks: ChangeHunk[];
  rows: ChangeRow[];
  /** The head of the hunk that begins with each row, and nothing for the rows inside one. */
  heads: (string | undefined)[];
  first: number;
  digits: number;
};
const numbered = new WeakMap<ChangeContent, Section[]>();
function sections(content: ChangeContent) {
  let found = numbered.get(content);
  if (!found) {
    let first = 1,
      highest = 0;
    found = content.files.map((file) => {
      const hunks = changeHunks(file),
        rows = hunks.flatMap((hunk) => hunk.rows),
        heads = hunks.flatMap((hunk) =>
          hunk.rows.map((_, i) => (i ? undefined : hunk.head)),
        ),
        path = changePath(file);
      const section = { file, path, hunks, rows, heads, first, digits: 0 };
      first += rows.length;
      for (const { old = 0, new: next = 0 } of rows)
        highest = Math.max(highest, old, next);
      return section;
    });
    for (const section of found) section.digits = String(highest).length;
    numbered.set(content, found);
  }
  return found;
}

const tinted = new WeakMap<ChangeRow[], (CodePart[] | undefined)[]>();
/** The parts of a file's rows, by their index, once it is drawn. */
function colours({ hunks, rows, path }: Section) {
  let found = tinted.get(rows);
  if (!found)
    tinted.set(
      rows,
      (found = hunks.flatMap((hunk) => hunkLines(hunk.rows, path))),
    );
  return found;
}

/** A comment, and the numbers of the rows it's on. */
type Placed = { c: Comment; at: Range };
/** A card below a row: of a comment that waits, or of one that's gone, sent at `sent`. */
type Card = Placed & { sent?: number };

/** A line, its wrapped rest two characters further in than it begins. Set on the element: the
 * page's policy allows no style attribute. With a `number` one can comment on it: the cell that
 * has its line number is the stop for the keyboard. */
function row(
  line: ChangeRow,
  parts: CodePart[] | undefined,
  number: number | undefined,
  first: boolean,
) {
  const { mark, old, new: next, text, end } = line;
  const cell = (side: "old" | "new", value: number | undefined) => {
    const stop = number !== undefined && (side === "old") === (mark === "-");
    return html`<span
      class=${`change-${side}`}
      ?data-gutter=${number !== undefined}
      role=${ifDefined(stop ? "button" : undefined)}
      tabindex=${ifDefined(stop ? (first ? 0 : -1) : undefined)}
      aria-label=${ifDefined(stop ? `Comment on ${mark === "-" ? "removed " : ""}line ${lineOf(line)}` : undefined)}
      >${value}</span
    >`;
  };
  return html`<div
      class=${mark === "+" ? "change-line change-line--add" : mark === "-" ? "change-line change-line--del" : "change-line"}
      data-from=${ifDefined(number)}
    >
      ${cell("old", old)}${cell("new", next)}<span
        class="change-sign"
        ?data-gutter=${number !== undefined}
        >${mark === "-" ? "−" : mark}</span
      >${
        parts
          ? html`<span
              class="file-line-text"
              ${hung(text)}
              ${filled(parts)}
            ></span>`
          : html`<span class="file-line-text" ${hung(text)}
              >${shownText(text)}</span
            >`
      }
    </div>
    ${end ? html`<p class="change-note">No newline at end of file</p>` : nothing}`;
}

/** What a part of the diff with these cards is drawn from, `words` being what it takes of each
 * comment's. */
const drawnFrom = (cards: readonly Card[], words: (c: Comment) => string) =>
  cards
    .map(
      ({ c, at }) => `${c.id} ${at.from} ${at.to} ${!!c.selection} ${words(c)}`,
    )
    .join("\n");

/** How many rows a block of a diff stands in, guessed until it's been drawn: long lines wrap. */
function guessedRows({ rows, digits }: Section, from: number, to: number) {
  // A character is about 7.8 px wide. At a desk the change has about half of the window, and two
  // columns of numbers; a phone has one, and both have the + or − beside the text.
  const desk = deskWidth().matches;
  const fit =
    Math.floor((window.innerWidth / (desk ? 2 : 1) - 36) / 7.8) -
    (desk ? 2 : 1) * digits -
    4;
  const texts = rows.slice(from, to).map((line) => line.text);
  return wrappedRows(texts, fit, desk ? 4 : 2);
}

/** A file's lines, each comment's card below the last of its own. The lines stand in blocks
 * (line-blocks.ts). */
function body(
  section: Section,
  commentable: boolean,
  /** A note below the file's own. */
  why: string | undefined,
  /** The row that Tab goes to is this file's first. */
  stop: boolean,
  cards: readonly Card[],
  card: (card: Card) => unknown,
  words: (c: Comment) => string,
) {
  const { file, rows, heads, first, digits } = section;
  const parts = colours(section);
  return html`<div class="change-body" ${fitted(digits)}>
    ${[...changeNotes(file), ...(why ? [why] : [])].map(
      (note) => html`<p class="change-note">${note}</p>`,
    )}
    ${Array.from({ length: Math.ceil(rows.length / blockLines) }, (_, i) => {
      const from = i * blockLines,
        to = Math.min(rows.length, from + blockLines);
      const own = cards.filter(
        ({ at }) => at.to >= first + from && at.to < first + to,
      );
      const tabbed = stop && !from;
      // What this block is drawn from, and no more, so that the rest stay as they are.
      return guard(
        [rows, from, commentable, tabbed, drawnFrom(own, words)],
        () =>
          html`<div
            class="line-block"
            data-start=${first + from}
            data-stop=${first + to - 1}
            ?data-cards=${own.length > 0}
            ${ref((element) => {
              if (element instanceof HTMLElement)
                element.style.setProperty(
                  "--block-height",
                  `calc(${guessedRows(section, from, to)} * var(--leading-sm))`,
                );
            })}
          >
            ${rows.slice(from, to).map((r, j) => {
              const at = first + from + j,
                head = heads[from + j];
              return html`${head ? html`<div class="change-hunk">${head}</div>` : nothing}${row(r, parts[from + j], commentable ? at : undefined, tabbed && !j)}${own.filter((p) => p.at.to === at).map(card)}`;
            })}
          </div>`,
      );
    })}
  </div>`;
}

const sameChange = (a: ChangePlace, b: ChangePlace | undefined) =>
  a.box === b?.box && a.change === b.change;

/** An answer asked for one place holds for another object that names the same revision. */
const sameRevision = (a: ChangePlace, b: ChangePlace | undefined) =>
  sameChange(a, b) && a.revision === b?.revision;

/** A presented change, where a file would be: all its files on one page. */
@customElement("hub-change-view")
export class HubChangeView extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor place: ChangePlace | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  /** It lies on a folder, which closing it goes back to. */
  @property({ type: Boolean }) accessor back = false;
  @state() private accessor content: ChangeContent | undefined;
  @state() private accessor refused: Refused | undefined;
  /** Why the sent comments aren't here. */
  @state() private accessor sentFailed: Refused | undefined;
  /** The newest revision the hub has named for this change. */
  @state() private accessor hubLatest = 0;
  /** The hub has named one for this change. */
  private heard = false;
  /** The connection went while this was open. */
  private away = false;
  /** The list of files is open, to jump from, or that of the revisions. */
  @state() private accessor listing: "" | "files" | "revisions" = "";
  /** The newest revision there was as this change was opened: a later one is news. */
  private opened = 0;
  @state() private accessor folded: ReadonlySet<FileDiff> = new Set();
  /** The comments that messages have taken to this change, of any revision. */
  @state() private accessor sent: SentChangeComment[] = [];
  /** How the messages with comments on it stood as those were asked for. */
  private messages = "";
  /** The asks for those, counted, and the last one answered: an answer that comes late doesn't
   * take a newer one's place. */
  private asks = 0;
  private answered = 0;
  /** There was no hub to ask; it's asked when there is. */
  private waiting = false;
  /** What had the focus as it opened. */
  private from: HTMLElement | undefined;
  private width = deskWidth();
  private widthChanged = () => this.requestUpdate();
  /** The comment that's still to be brought into view. */
  private scrollTarget: string | undefined;
  private field = new CommentField(
    this,
    () => this.model,
    () => this.owner,
  );
  private picking = new LinePicking(this, {
    pick: (range) => this.pick(range),
    extend: (range) => this.extend(range),
    // Of selected words only the words are marked (range-lines.ts).
    writing: () =>
      this.field.writing?.c.selection ? undefined : this.writingAt(),
    together: (a, b) => this.sectionOf(a.from) === this.sectionOf(b.from),
  });
  private selecting = new SelectingForComment(this, {
    read: () => this.readSelection(),
    selecting: () => this.picking.unmark(),
    pick: (selected) => this.pick(selected, selected.selection),
  });

  constructor() {
    super();
    new RangeLines(this, () => this.field.writing?.c.id);
    new PaneEscape(
      this,
      () => !!this.place,
      () => this.escape(),
    );
  }

  /** The list closes first, then an open comment, then a selection or marks come off, then the
   * change. */
  private escape() {
    if (this.listing) this.listing = "";
    else if (this.field.writing) this.field.finish();
    else if (this.selecting.selected) this.selecting.unselect();
    else if (!this.picking.unmark()) this.close();
  }
  protected createRenderRoot() {
    return this;
  }
  connectedCallback() {
    super.connectedCallback();
    this.width.addEventListener("change", this.widthChanged);
  }
  disconnectedCallback() {
    this.width.removeEventListener("change", this.widthChanged);
    super.disconnectedCallback();
  }

  protected willUpdate(changed: PropertyValues<this>) {
    if (!changed.has("place")) return;
    const before = changed.get("place");
    this.scrollTarget = this.place?.comment;
    // The revision on screen, asked for again: only where to look has changed.
    if (this.content && this.place && sameRevision(this.place, before)) {
      // A comment's card may be in a folded file.
      if (this.place.comment) this.folded = new Set();
      return;
    }
    this.field.leave();
    this.picking.unmark();
    this.selecting.forget();
    this.content = this.refused = this.sentFailed = undefined;
    this.sent = [];
    this.waiting = this.away = false;
    this.listing = "";
    this.folded = new Set();
    if (this.place && !sameChange(this.place, before)) {
      this.hubLatest = 0;
      this.heard = false;
      this.opened = this.latest();
    }
    if (this.place) void this.load(this.place);
  }

  protected updated(changed: PropertyValues<this>) {
    if (this.goneElsewhere && (this.content || this.refused !== deleted))
      this.takeDown(deleted);
    if (changed.has("place")) {
      const before = changed.get("place");
      const at = document.activeElement;
      if (this.place) {
        if (!before && at instanceof HTMLElement) this.from = at;
        // What was being typed in the message field beside it goes on there.
        if (!(this.width.matches && at instanceof HTMLTextAreaElement)) {
          // Another revision of the same change: the focus stays by what chose it.
          const chosen = sameChange(this.place, before)
            ? this.querySelector<HTMLButtonElement>(".change-revision")
            : null;
          (
            chosen ?? this.querySelector<HTMLButtonElement>(".viewer-close")
          )?.focus();
        }
      } else if (
        before &&
        (!at || at === document.body) &&
        this.from?.isConnected
      )
        this.from.focus();
    }
    if (this.scrollTarget && this.content) {
      const card = this.querySelector(
        `#comment-${CSS.escape(this.scrollTarget)}`,
      );
      card?.scrollIntoView({ block: "center" });
      // A sent one's card comes a little after the change.
      if (card) this.scrollTarget = undefined;
    }
    if (this.content) {
      const now = this.messagesNow();
      if (now !== this.messages) {
        this.messages = now;
        void this.askSent();
      }
    }
    if (this.waiting && this.place && this.model.online) {
      this.waiting = this.away = false;
      void this.load(this.place);
    }
    // Back after the connection went: the same revision is asked for again, which brings the
    // sent comments as they are and says whether there's a newer one.
    if (this.place && !this.model.online) this.away = true;
    else if (this.away) {
      this.away = false;
      if (this.content) void this.askSent();
      else if (this.refused?.again) void this.load(this.place!);
    }
  }

  private get goneElsewhere() {
    const place = this.place;
    return (
      !!place && this.model.goneElsewhere.has(`${place.box}/${place.change}`)
    );
  }

  private open({ box, change, revision }: ChangePlace) {
    // An older hub isn't asked for a box's, which it doesn't do: a kept link or entry may name one.
    if (this.model.online && !takesChanges(this.model, box))
      return Promise.resolve({ t: "err" as const, code: "not_supported" });
    return this.model.askRequest({
      t: "change.open",
      id: this.model.id(),
      box,
      change,
      revision,
    });
  }

  /** The hub has said which revision is the newest. The first time for this change, that one
   * isn't news. */
  private hear(latest: number) {
    this.hubLatest = Math.max(this.hubLatest, latest);
    if (!this.heard) this.opened = Math.max(this.opened, latest);
    this.heard = true;
  }

  private async load(place: ChangePlace, tries = 0): Promise<void> {
    this.refused = undefined;
    const ask = ++this.asks;
    const reply = await this.open(place);
    if (this.place !== place) return;
    // No reply at all: the connection is gone.
    if (!reply) {
      this.waiting = true;
      this.requestUpdate();
      return;
    }
    if (reply.t !== "change.content") {
      this.refused = forGood(reply) ?? {
        words: "The change couldn't be loaded.",
        again: true,
      };
      return;
    }
    this.hear(reply.latest);
    const { status, value } = await fetched<ChangeContent>(reply.content);
    if (this.place !== place) return;
    if (value) {
      this.content = value;
      this.messages = this.messagesNow();
      void this.loadSent(place, reply.comments, ask);
    } else if (await askAgain(status, tries)) {
      if (this.place === place) return this.load(place, tries + 1);
    } else
      this.refused = failed[status]
        ? { words: `${failed[status]} Ask the agent to present it again.` }
        : { words: "The change couldn't be loaded.", again: true };
  }

  private close() {
    this.dispatchEvent(new Event("close"));
  }

  /** The messages with comments on this change that the hub hasn't answered for good: as that
   * changes, the sent comments may have. */
  private messagesNow() {
    const change = this.place?.change;
    return this.model.boxSends.all
      .filter((m) => m.comments?.some((c) => c.change?.id === change))
      .map((m) => `${m.rid} ${!!m.state}`)
      .join();
  }

  /** Without them the change is read all the same, and says that they're missing. */
  private async loadSent(
    place: ChangePlace,
    url: string,
    ask: number,
    tries = 0,
  ): Promise<void> {
    const { status, value } = await fetched<SentChangeComment[]>(url);
    if (!sameRevision(place, this.place) || ask < this.answered) return;
    if (value) {
      this.answered = ask;
      this.sent = value;
      this.sentFailed = undefined;
    } else if (ask < this.asks) {
      // A later ask says how it stands.
    } else if (await askAgain(status, tries)) {
      if (sameRevision(place, this.place)) await this.askSent(tries + 1);
    } else
      this.sentFailed = failed[status]
        ? {
            words:
              "Sent comments can't be shown here. They're still in the conversation.",
          }
        : { words: "Sent comments couldn't be loaded.", again: true };
  }

  private async askSent(tries = 0) {
    const place = this.place!,
      ask = ++this.asks;
    const reply = await this.open(place);
    if (!reply || !sameRevision(place, this.place)) return;
    if (reply.t !== "change.content") {
      // Deleted while the connection was away, say: what's on screen isn't there any more.
      const refused = forGood(reply);
      if (refused) this.takeDown(refused);
      return;
    }
    this.hear(reply.latest);
    await this.loadSent(place, reply.comments, ask, tries);
  }

  private takeDown(refused: Refused) {
    this.field.leave();
    this.picking.unmark();
    this.selecting.forget();
    this.content = this.sentFailed = undefined;
    this.sent = [];
    this.listing = "";
    this.refused = refused;
  }

  /** Whose comments the change takes: a host agent's, on screen beside it. */
  private get owner() {
    const place = this.place;
    return place && takesChanges(this.model, place.box)
      ? commentsOwner(this.model, boxMachine(place.box))
      : undefined;
  }

  private sectionOf(number: number) {
    return (
      this.content &&
      sections(this.content).findLast((section) => section.first <= number)
    );
  }

  /** The rows that the open field's comment is on. */
  private writingAt() {
    const c = this.field.writing?.c;
    return c && this.content ? this.placeOf(c)?.at : undefined;
  }

  private placeOf(c: Comment): Placed | undefined {
    // Of two files of one path, the one that has the quoted lines there.
    const found = sections(this.content!).flatMap((section) => {
      const at = section.path === c.path && rowsOfComment(section.rows, c);
      return at ? [{ section, at }] : [];
    });
    const best =
      found.find((f) => quotesRows(f.section.rows, f.at, c)) ?? found[0];
    if (!best) return;
    const { section, at } = best;
    return {
      c,
      at: { from: section.first + at.from, to: section.first + at.to },
    };
  }

  /** What a comment holds of the rows `from` to `to`, which are of one file. */
  private quote({ from, to }: Range) {
    const { path, hunks, rows, first } = this.sectionOf(from)!,
      { change: id, revision } = this.place!;
    // Where the hunk that the range begins in ends.
    let end = 0;
    for (const hunk of hunks)
      if ((end += hunk.rows.length) > from - first) break;
    return {
      path,
      ...quoteRows(
        rows,
        { from: from - first, to: to - first },
        { id, revision },
        end,
      ),
    };
  }

  /** Whether words of the change can be selected for a comment. */
  private get selectable() {
    return !!this.owner && !!this.model.boxSupport?.comments?.selection;
  }

  private readSelection(): Selected | undefined {
    const selection = getSelection(),
      container = this.querySelector(".change-files");
    if (!selection || selection.isCollapsed || !container || !this.selectable)
      return;
    const range = selection.getRangeAt(0);
    if (!range.intersectsNode(container)) return;
    const found = selectionIn(container, range, undefined);
    // A comment is on one file's lines: words of two get none.
    const section = found && this.sectionOf(found.from);
    return section &&
      section === this.sectionOf(found!.to) &&
      takesLineComments(section.path)
      ? found
      : undefined;
  }

  /** A comment's field comes up below the lines. Nothing is kept before its first letter. */
  private pick(range: Range, selection?: CommentSelection) {
    if (!this.owner || !this.content) return;
    this.field.open({
      id: uuid4(),
      ...this.quote(range),
      ...(selection ? { selection } : {}),
      title: this.content.title,
      hash: 0,
      of: 0,
      seenAt: Date.now(),
      text: "",
    });
  }

  /** Shift+click with a field open: the nearer end of its lines goes there. */
  private extend(to: Range) {
    const at = this.writingAt(),
      open = this.field.writing?.c;
    if (!at || !open || this.sectionOf(at.from) !== this.sectionOf(to.from))
      return false;
    const first =
      to.from < at.from ||
      (to.to <= at.to && to.from - at.from <= at.to - to.to);
    const range = first
      ? { from: to.from, to: at.to }
      : { from: at.from, to: to.to };
    // A comment on selected words becomes one on lines.
    const { endLine, more, selection, ...c } = open;
    this.field.type(c.text, { ...c, ...this.quote(range) });
    return true;
  }

  /** The comments on this revision, the open one as it stands in its field, each with its rows:
   * in the order their cards stand. */
  private placed(): Placed[] {
    const place = this.place!;
    return this.field
      .all(
        (c) =>
          c.change?.id === place.change && c.change.revision === place.revision,
        () => this.place === place,
      )
      .flatMap((c) => this.placeOf(c) ?? [])
      .sort((a, b) => a.at.to - b.at.to || b.at.from - a.at.from);
  }

  /** The sent comments on this revision, each with its rows. */
  private gone(): Card[] {
    const { change, revision } = this.place!;
    return this.sent.flatMap(({ at: sent, comment }) => {
      if (comment.change?.id !== change || comment.change.revision !== revision)
        return [];
      const c = { ...comment, id: sentID(comment), hash: 0, of: 0 };
      const placed = this.placeOf(c);
      return placed ? [{ ...placed, sent }] : [];
    });
  }

  private card({ c, at, sent }: Card) {
    const removed = removedRange(c);
    const name =
      removed ?? lineRange({ from: c.line, to: c.endLine ?? c.line });
    if (sent !== undefined) return sentCard(c, name, dayOrTime(sent), at);
    return commentCard(
      c,
      { on: name.toLowerCase(), above: name, numbers: true },
      at,
      c.id === this.field.writing?.c.id,
      c.id === this.field.focusOn,
      {
        type: (text) => this.field.type(text),
        done: () => this.field.finish(),
        remove: () => this.field.discard(c.id),
        edit: () => this.field.open(c),
        blank: this.field.blank(c.id),
      },
    );
  }

  /** Back to the conversation, the cursor in its message field. */
  private write() {
    const owner = this.owner;
    this.field.finish();
    // The field gets the focus, not what opened the change.
    if (!this.width.matches) this.from = undefined;
    if (owner)
      this.dispatchEvent(
        new CustomEvent("write-message", {
          detail: { m: owner.m, term: owner.term },
        }),
      );
  }

  private bar() {
    const owner = this.owner;
    if (!byTap() || !owner || !this.content) return nothing;
    const marked = this.picking.marked;
    let name: string | undefined;
    if (marked) {
      const q = this.quote(marked);
      name =
        removedRange({ ...q, text: "", seenAt: 0 }) ??
        lineRange({ from: q.line, to: q.endLine ?? q.line });
    }
    return commentBar(
      name,
      commentsOf(this.model, owner).length,
      "line",
      {
        comment: () => this.picking.comment(),
        unmark: () => this.picking.unmark(),
        write: () => this.write(),
        press: this.selecting.press,
        commentSelected: this.selecting.comment,
      },
      {
        words: this.selecting.selected?.words,
        selectable: this.selectable,
      },
    );
  }

  /** The newest revision of this change that the app knows of: also one whose call has just
   * come into the conversation. */
  private latest() {
    const { box, change, revision, latest } = this.place!;
    return latestRevision(
      this.model,
      box,
      change,
      Math.max(revision, latest ?? 0, this.hubLatest),
    );
  }

  private choose(revision: number) {
    this.listing = "";
    const place = this.place!;
    if (revision === place.revision) return;
    // Who chooses among them knows of them all.
    this.opened = this.latest();
    this.model.openChange({ ...place, revision, latest: this.opened });
  }

  private head(file: FileDiff) {
    return [...this.querySelectorAll<HTMLElement>(".change-file")][
      this.content!.files.indexOf(file)
    ];
  }

  private async fold(file: FileDiff) {
    const folded = new Set(this.folded);
    if (!folded.delete(file)) folded.add(file);
    this.folded = folded;
    await this.updateComplete;
    // Folded from the middle of the file, its head stays where it was pressed.
    const section = this.head(file),
      stage = this.querySelector(".viewer-stage");
    if (
      section &&
      stage &&
      section.getBoundingClientRect().top < stage.getBoundingClientRect().top
    )
      section.scrollIntoView({ block: "start" });
  }

  private async jump(file: FileDiff) {
    this.listing = "";
    if (this.folded.has(file)) await this.fold(file);
    else await this.updateComplete;
    const section = this.head(file);
    section?.scrollIntoView({ block: "start" });
    section?.querySelector("button")?.focus({ preventScroll: true });
  }

  private summary({ files: all }: ChangeContent) {
    const total = (n: (file: FileDiff) => number) =>
      all.reduce((sum, file) => sum + n(file), 0);
    return html`${
      all.length > 1
        ? html`<button
            type="button"
            class="change-count"
            aria-expanded=${this.listing === "files"}
            @click=${() => (this.listing = this.listing === "files" ? "" : "files")}
          >
            ${files(all.length)}<span class="chev" aria-hidden="true"></span>
          </button>`
        : files(all.length)
    }
    ${
      total((f) => f.added + f.removed)
        ? html`·
          ${counts(
            total((f) => f.added),
            total((f) => f.removed),
          )}`
        : nothing
    }`;
  }

  /** The comments on this change that haven't been sent, where the change itself can't be
   * shown: what was written isn't lost with it. */
  private kept() {
    const change = this.place?.change,
      owner = this.owner;
    const kept = commentsOf(this.model, owner).filter(
      (c) => c.change?.id === change,
    );
    return kept.length
      ? html`<p>Not sent yet. They still go with your next message.</p>
          <ul class="change-kept">
            ${kept.map(
              (c) =>
                html`<li>
                  ${commentRow(this.model, owner!.m, c, undefined)}
                </li>`,
            )}
          </ul>`
      : nothing;
  }

  private stage() {
    // Read here, so that the notice redraws the view.
    void this.goneElsewhere;
    if (this.refused)
      return html`<div class="file-center">
        <p role="status">${this.refused.words}</p>
        ${this.refused.again ? nothing : this.kept()}
        ${
          this.refused.again
            ? html`<button
                class="btn"
                @click=${() => void this.load(this.place!)}
              >
                Try again
              </button>`
            : nothing
        }
      </div>`;
    if (this.waiting && !this.model.online)
      return html`<div class="file-center">
        <p role="status">
          noclip isn't connected. The change opens when it's back.
        </p>
      </div>`;
    if (!this.content)
      return html`<div class="file-center">
        <span class="spinner" role="status" aria-label="Loading change"></span>
      </div>`;
    // The sent ones stand above those that wait on the same lines.
    const placed = [...this.gone(), ...this.placed()].sort(
        (a, b) => a.at.to - b.at.to,
      ),
      commentable = !!this.owner,
      words = (c: Comment) => this.field.drawnAs(c);
    // Tab has one stop among the numbers: in the first file that's open and has lines.
    const stop = sections(this.content).find(
      (section) =>
        section.rows.length &&
        !this.folded.has(section.file) &&
        takesLineComments(section.path),
    );
    const files = repeat(
      sections(this.content),
      (section) => section.file,
      (section) => {
        const { file, first, rows, path } = section,
          open = !this.folded.has(file),
          takes = commentable && takesLineComments(path);
        const own = placed.filter(
          ({ at }) => at.from >= first && at.from < first + rows.length,
        );
        return html`<section class="change-file" aria-label=${namedFile(file)}>
          <h2 class="change-head">
            <button
              type="button"
              aria-expanded=${open}
              @click=${() => void this.fold(file)}
            >
              <span class="chev" aria-hidden="true"></span>
              <span class="path">${shownFile(file)}</span>
              ${what[file.op] ? html`<span class="change-op">${what[file.op]}</span>` : nothing}
              ${countsOf(file)}
            </button>
          </h2>
          ${
            open
              ? guard(
                  [
                    file,
                    commentable,
                    takes,
                    drawnFrom(own, words),
                    section === stop,
                  ],
                  () =>
                    body(
                      section,
                      takes,
                      // Why this file's lines take none, where the others' do.
                      commentable && !takes && rows.length
                        ? "No comments on this file: its name has a tab or a line break."
                        : undefined,
                      section === stop,
                      own,
                      (p) => this.card(p),
                      words,
                    ),
                )
              : nothing
          }
        </section>`;
      },
    );
    return html`<div class="change-files">
      ${
        this.sentFailed
          ? html`<p class="change-note" role="status">
              ${this.sentFailed.words}
              ${
                this.sentFailed.again
                  ? html`<button
                      type="button"
                      class="btn btn-quiet"
                      @click=${() => {
                        this.sentFailed = undefined;
                        void this.askSent();
                      }}
                    >
                      Try again
                    </button>`
                  : nothing
              }
            </p>`
          : nothing
      }
      ${files}
      <div class="range-layer" aria-hidden="true"></div>
    </div>`;
  }

  protected render() {
    const place = this.place;
    if (!place) return nothing;
    // Drawn again as a message with comments goes, which updated() looks at.
    void this.messagesNow();
    const content = this.content;
    // Drawn again when the connection comes back.
    void this.model.online;
    const title = attachmentName(content?.title ?? place.title);
    const latest = this.latest();
    // The conversation it lies on: a revision that another agent presented says whose.
    const under = this.model.agent?.box;
    const from = fromAgent(
      this.model,
      place.box,
      under?.box === place.box ? under.agent : undefined,
      content?.agent,
    );
    return html`<section
      class="viewer viewer--file viewer--change side-pane"
      role="dialog"
      aria-modal=${this.width.matches ? "false" : "true"}
      aria-label="Change viewer"
      @keydown=${(event: KeyboardEvent) => {
        if (!this.width.matches) keepTab(event, this);
      }}
    >
      <header class="viewer-bar">
        <button
          class="icon-btn viewer-close"
          aria-label=${this.back ? "Back to the folder" : "Close change"}
          @click=${this.close}
        >
          ${icon(this.back ? "back" : "close")}
        </button>
        <span class="viewer-details" title=${title}>
          <b>${title}</b>
          <small
            >${
              latest > 1
                ? html`<button
                    type="button"
                    class="change-count change-revision"
                    aria-expanded=${this.listing === "revisions"}
                    @click=${() => (this.listing = this.listing === "revisions" ? "" : "revisions")}
                  >
                    Revision ${place.revision}<span
                      class="chev"
                      aria-hidden="true"
                    ></span>
                  </button>`
                : `Revision ${place.revision}`
            }${from}${content ? html`<span class="change-summary"> · ${this.summary(content)}</span>` : nothing}</small
          >
        </span>
        ${
          latest > this.opened && latest > place.revision
            ? html`<p class="change-newer" role="status">
                Revision ${latest} is here
                <button
                  type="button"
                  class="btn btn-quiet"
                  @click=${() => this.choose(latest)}
                >
                  Show
                </button>
              </p>`
            : nothing
        }
      </header>
      <div class="viewer-stage">${this.stage()}</div>
      ${this.bar()} ${this.selecting.button()}
      ${
        this.listing === "files" && content
          ? html`<ul class="change-list" aria-label="Files">
              ${content.files.map(
                (file) =>
                  html`<li>
                    <button type="button" @click=${() => void this.jump(file)}>
                      <span class="path">${shownFile(file)}</span>
                      ${countsOf(file)}
                    </button>
                  </li>`,
              )}
            </ul>`
          : nothing
      }
      ${
        this.listing === "revisions"
          ? html`<ul class="change-list" aria-label="Revisions">
              ${Array.from({ length: latest }, (_, i) => latest - i).map(
                (n) =>
                  html`<li>
                    <button
                      type="button"
                      aria-current=${n === place.revision ? "true" : "false"}
                      @click=${() => this.choose(n)}
                    >
                      Revision ${n}
                    </button>
                  </li>`,
              )}
            </ul>`
          : nothing
      }
    </section>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-change-view": HubChangeView;
  }
}
