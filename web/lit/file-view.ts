import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { guard } from "lit/directives/guard.js";
import { repeat } from "lit/directives/repeat.js";
import { SignalWatcher } from "@lit-labs/signals";
import { ref } from "lit/directives/ref.js";
import { ifDefined } from "lit/directives/if-defined.js";
import {
  attachmentName,
  type FileContents,
  type FilePlace,
} from "../shared/files.ts";
import { boxMachine } from "../shared/box-address.ts";
import type { CommentSelection } from "../shared/protocol.ts";
import { uuid4 } from "../shared/uuid.ts";
import { fileSize } from "./attachments.ts";
import { codeLines } from "./code-colours.ts";
import { filled, shownText } from "./code-lines.ts";
import {
  commentBar,
  commentCard,
  lineNames,
  lineRange,
  lostComment,
  partNames,
  type Names,
} from "./comment-card.ts";
import {
  commentsOf,
  commentsOwner,
  followed,
  keepComment,
  lastLine,
  placeOf,
  quote,
  type Comment,
} from "./comments.ts";
import { RangeLines } from "./range-lines.ts";
import { CommentField } from "./comment-field.ts";
import { keepTab, PaneEscape } from "./side-pane.ts";
import { selectionIn } from "./selected-text.ts";
import { SelectingForComment, type Selected } from "./select-comment.ts";
import { byTap, LinePicking, type Range } from "./line-picking.ts";
import {
  blockLines,
  proseBlocks,
  widestLines,
  wrappedRows,
} from "./line-blocks.ts";
import {
  busyTries,
  busyWait,
  fileDelay,
  inBox,
  choosePicture,
  pictureFileName,
  PictureRetries,
  type Opened,
} from "./host-file.ts";
import { icon } from "./icons.ts";
import { markdownBlocks, type Pickable } from "./markdown-view.ts";
import {
  collectRefDefs,
  headingAnchors,
  headingSlug,
  locateHeading,
  markdownWindowStart,
  MAX_MARKDOWN_TABLE_CELLS,
  parseMarkdown,
  spansText,
  type MdBlock,
  type MdItem,
  type MdPart,
  type MdSpan,
} from "./markdown.ts";
import type { HubStore } from "./model.ts";
import { dayOrTime, lineCount, shownPath } from "./presentation.ts";
import { placeName } from "./boxes.ts";

export interface FileSelection {
  link: FilePlace;
  /** What gets the focus back. A file that history brought up has none. */
  trigger?: HTMLElement;
}

type DownloadTicket = { url: string; expires: number };
const renewBefore = 60_000;
const renewalRetryDelays = [3_000, 6_000, 12_000, 30_000] as const;
const maxPreviewLines = 20_000;
/** The errors that say what the file is now, which Reload shows as opening it would. */
const toSay = new Set(["gone", "denied", "folder", "special"]);
/** The text at `url`, or what the request came to. */
async function fetchText(url: string, signal: AbortSignal) {
  let status = 0;
  let bytes: Uint8Array | undefined;
  try {
    const response = await fetch(url, { signal });
    status = response.status;
    if (response.ok) bytes = new Uint8Array(await response.arrayBuffer());
  } catch {
    // The connection failed, or it was given up.
  }
  return { status, bytes };
}
/** The answer for a file whose text turns out to be too large to show. */
function tooLarge({ content: _, ...result }: Opened): Opened {
  const file = result.file as Extract<FileContents, { size: number }>;
  return { ...result, file: { ...file, kind: "unknown_large" } };
}
const count = (value: number) => value.toLocaleString("en-US");
/** A desk has the file beside the conversation; a phone has the file alone. */
export const deskWidth = () => matchMedia("(min-width: 900px)");
const desk = () => deskWidth().matches;
/** How far a line is indented, a tab counting two, for where its wrapped rest goes. Set on the
 * element: the page's policy allows no style attribute. */
/** How many rows the lines `top` to `bottom` stand in, guessed until they've been drawn: a
 * narrow screen wraps them. */
function guessedRows(lines: readonly string[], top: number, bottom: number) {
  if (desk()) return bottom - top + 1;
  // A character is about 7.8 px wide, and the number stands beside the text.
  const fit =
    Math.floor((window.innerWidth - 40) / 7.8) - String(lines.length).length;
  return wrappedRows(lines.slice(top - 1, bottom), fit, 2);
}
const indented = (space: string) =>
  space
    ? ref((element) => {
        if (element instanceof HTMLElement)
          element.style.setProperty(
            "--indent",
            String(space.replace(/\t/g, "  ").length),
          );
      })
    : nothing;
/** A part of a Markdown file that a comment can go on: what stands for it in the parsed text, and
 * its lines of the file. */
type Part = { node: object; from: number; to: number; kind: MdPart };
/** The parts that stand for `value` or for anything in it. */
function partsIn(
  value: unknown,
  byNode: ReadonlyMap<object, Part>,
  found: Part[] = [],
) {
  if (value && typeof value === "object") {
    const part = byNode.get(value);
    if (part) found.push(part);
    for (const inner of Object.values(value)) partsIn(inner, byNode, found);
  }
  return found;
}
/** The first words of a part, to tell its **+** from the others. */
const firstWords = (node: object) => {
  const n = node as Partial<MdItem> & { text?: string };
  const words = Array.isArray(node)
    ? (node as MdSpan[][]).map(spansText).join(", ")
    : n.spans
      ? spansText(n.spans)
      : (n.text ?? "").split("\n")[0]!;
  return [...words.trim()].slice(0, 40).join("");
};
/** The last part that begins at or before `line`: what a comment ending there stands under. */
const partAt = (parts: readonly Part[], line: number) =>
  parts.findLast((part) => part.from <= line);
const overlaps = (part: Part, { from, to }: Range) =>
  part.from <= to && part.to >= from;
const previewStart = (total: number, line: number) =>
  line > maxPreviewLines
    ? Math.min(
        Math.max(0, total - maxPreviewLines),
        line - 1 - maxPreviewLines / 2,
      )
    : 0;
/** Where the part shown begins: around `line`, or after a Reload where it did, at `kept`. */
const partStart = (total: number, line: number, kept: number | undefined) =>
  kept === undefined
    ? previewStart(total, line)
    : Math.max(0, Math.min(kept, total - maxPreviewLines));

@customElement("hub-file-view")
export class HubFileView extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor selection: FileSelection | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  /** It lies on a folder, which closing it goes back to. */
  @property({ type: Boolean }) accessor back = false;
  @state() private accessor result: Opened | undefined;
  /** A text's bytes, where they are fetched apart from the answer. */
  @state() private accessor fetched: Uint8Array | undefined;
  /** They couldn't be. */
  @state() private accessor failed = false;
  private fetching: AbortController | undefined;
  /** A Reload under way. What's on screen stays until it has brought the file. */
  @state() private accessor reloading: AbortController | undefined;
  /** The last Reload left the old text: the head says so, lest it be taken for the new. */
  @state() private accessor notReloaded = false;
  /** Puts what was at the top there again, once the reloaded text is drawn. */
  private keepPlace: (() => void) | undefined;
  /** Where the part shown of a long file began at the last Reload, where it begins from then on:
   * the reader is in it, and every line that was before them or after them. */
  private keptFrom: number | undefined;
  /** How many of the file's lines come before the part on screen. */
  private windowFrom = 0;
  private retries = new PictureRetries();
  /** The addresses that gave no picture. */
  @state() private accessor broken: ReadonlySet<string> = new Set();
  @state() private accessor ticket: DownloadTicket | undefined;
  /** The app had no hub to ask; it asks again when it has one. */
  @state() private accessor waiting = false;
  /** The hub has had a while and said nothing. What it says is still taken. */
  @state() private accessor slow = false;
  private slowTimer: ReturnType<typeof setTimeout> | undefined;
  /** The screen the file was opened over. */
  private over = "";
  private renewTimer: ReturnType<typeof setTimeout> | undefined;
  private expireTimer: ReturnType<typeof setTimeout> | undefined;
  private renewing: object | undefined;
  private retryAttempt = 0;
  private retryAt = 0;
  private scrollTarget: string | undefined;
  /** The line of the comment the file was opened at, which the part shown is chosen by. It
   * stays when that comment is deleted: the text doesn't jump away. */
  private around: number | undefined;
  /** The text on screen is one whose lines can be picked. */
  private showsLines = false;
  /** The parts of the Markdown on screen; none where a text shows its lines. */
  private parts: Part[] | undefined;
  /** The last Markdown parsed: every letter of a comment draws the view again. */
  private prose: ReturnType<HubFileView["parse"]> | undefined;
  private field = new CommentField(
    this,
    () => this.model,
    () => this.owner,
  );
  /** The text that's on screen: its lines, decoded once, and when it came. */
  private shown:
    | {
        from: unknown;
        lines: string[];
        at: number;
        colours?: ReturnType<typeof codeLines>;
      }
    | undefined;
  private width = deskWidth();
  private widthChanged = () => this.requestUpdate();
  private picking = new LinePicking(this, {
    pick: (range) => this.pick(range),
    extend: (range) => this.extend(range),
    // Of selected words only the words are marked (range-lines.ts).
    writing: () =>
      this.field.writing?.c.selection ? undefined : this.writingAt(),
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
      () => !!this.selection,
      () => this.escape(),
    );
  }

  protected createRenderRoot() {
    return this;
  }

  connectedCallback() {
    super.connectedCallback();
    this.width.addEventListener("change", this.widthChanged);
    window.addEventListener("focus", this.checkTicket);
    window.addEventListener("pageshow", this.checkTicket);
    document.addEventListener("visibilitychange", this.visibilityChanged);
    this.checkTicket();
  }

  disconnectedCallback() {
    this.width.removeEventListener("change", this.widthChanged);
    window.removeEventListener("focus", this.checkTicket);
    window.removeEventListener("pageshow", this.checkTicket);
    document.removeEventListener("visibilitychange", this.visibilityChanged);
    this.clearTicket();
    this.stopAwaiting();
    this.stopFetching();
    this.stopReloading();
    super.disconnectedCallback();
  }

  /** An open comment closes first, then a selection or marks come off, then the file. */
  private escape() {
    if (this.field.writing) this.field.finish();
    else if (this.selecting.selected) this.selecting.unselect();
    else if (!this.picking.unmark()) this.close();
  }

  /** Whether words of the file on screen can be selected for a comment. */
  private get selectable() {
    return !!this.owner && !!this.model.boxSupport?.comments?.selection;
  }

  private readSelection(): Selected | undefined {
    const selection = getSelection(),
      container = this.querySelector(".file-lines, .viewer-stage > .prose");
    if (!selection || selection.isCollapsed || !container || !this.selectable)
      return;
    const range = selection.getRangeAt(0);
    if (!range.intersectsNode(container)) return;
    return selectionIn(
      container,
      range,
      this.parts ? this.shown?.lines : undefined,
    );
  }

  private get delay() {
    return this.selection && fileDelay(this.model, this.selection.link.machine);
  }

  private get availableTicket() {
    return this.delay ? undefined : this.ticket;
  }

  private generation = 0;
  protected willUpdate(changed: PropertyValues<this>) {
    if (changed.has("selection")) {
      // Another file, or none.
      this.field.leave();
      this.picking.unmark();
      this.selecting.forget();
      this.shown = undefined;
      this.around = undefined;
      this.keptFrom = undefined;
      this.result = undefined;
      this.fetched = undefined;
      this.failed = false;
      this.broken = new Set();
      this.retries = new PictureRetries();
      this.waiting = false;
      this.stopFetching();
      this.stopReloading();
      this.stopAwaiting();
      this.clearTicket();
      if (this.selection) {
        this.over = this.model.route;
        if (!this.delay) void this.open(this.selection);
      }
    }
    // Leave an open file and its comments in place. An unfinished read waits for
    // the next start, including when an answer was already on the way.
    if (this.delay && !this.waiting && (!this.answered || this.fetching)) {
      this.generation++;
      this.stopFetching();
      this.stopReloading();
      this.stopAwaiting();
      this.result = undefined;
      this.waiting = true;
    }
  }

  protected updated(changed: Map<PropertyKey, unknown>) {
    if (changed.has("selection")) {
      const before = changed.get("selection") as FileSelection | undefined;
      if (this.selection) {
        // What was being typed in the message field beside the file goes on there.
        const at = document.activeElement;
        if (!(
          desk() &&
          at instanceof HTMLTextAreaElement &&
          !this.contains(at)
        ))
          this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
      }
      // Not when another screen closed it: that has a focus of its own.
      else if (this.model && this.over === this.model.route) {
        // Nor from the message field, which can have it beside the file.
        const at = document.activeElement;
        if (!at || at === document.body || !at.checkVisibility())
          before?.trigger?.focus();
      }
    }
    // A link that turns out to lead to a folder opens that folder.
    const link = this.selection?.link;
    if (
      changed.has("result") &&
      this.result?.file.error === "folder" &&
      link &&
      this.browsable(link.machine)
    )
      this.openFolder(link.path, true);
    // With the connection gone, what failed is asked again when it's back.
    if (this.failed && !this.model.online) {
      this.failed = false;
      this.waiting = true;
    }
    if (this.waiting && this.selection && this.model.online && !this.delay) {
      this.waiting = false;
      void this.open(this.selection);
    }
    const read = changed.has("result") || changed.has("fetched");
    if (read && this.keepPlace) {
      this.keepPlace();
      this.keepPlace = undefined;
    } else if (read && this.scrollTarget) {
      const target = this.querySelector(`#${CSS.escape(this.scrollTarget)}`);
      target?.scrollIntoView({
        block: this.selection?.link.line ? "center" : "start",
        inline: "nearest",
      });
    }
  }

  /** The answer has the file, its text with it, here since, or on its way. */
  private get answered() {
    const result = this.result;
    return (
      !!result &&
      !result.file.error &&
      (!result.content || !!this.fetched || !!this.fetching)
    );
  }

  /** A read that's to bring the file is under way: Reload is off until it's done, so that no
   * older answer can come to stand over a newer one. */
  private get reading() {
    const result = this.result;
    return (
      !result ||
      !!this.fetching ||
      (!!result.content && !result.file.error && !this.fetched && !this.failed)
    );
  }

  private async open(selection: FileSelection, tries = 0) {
    const { machine, path } = selection.link;
    const started = performance.now();
    this.failed = false;
    this.awaitAnswer();
    const generation = this.generation;
    const response = await this.model.askRequest({
      t: "file.open",
      id: this.model.id(),
      m: machine,
      path,
      fetch: true,
    });
    if (
      !this.isConnected ||
      this.selection !== selection ||
      generation !== this.generation
    )
      return;
    // Asked again, the first answer with the file is the one.
    if (this.answered) return;
    this.stopAwaiting();
    // No reply at all: the connection is gone.
    if (!response) {
      this.waiting = true;
      return;
    }
    this.result =
      response.t === "file.content"
        ? response
        : {
            file: {
              error: "unreadable",
              reason:
                response.t === "err"
                  ? response.msg
                  : "The file response was unavailable.",
            },
          };
    if (this.result.download) this.ticketFrom(this.result, started);
    if (this.result.content && !this.result.file.error)
      void this.load(selection, this.result.content, tries);
  }

  private stopReloading() {
    this.reloading?.abort();
    this.reloading = undefined;
    this.keepPlace = undefined;
    this.notReloaded = false;
  }

  /** Reads the file on screen again. */
  private async reload(tries = 0): Promise<void> {
    const selection = this.selection!;
    this.stopReloading();
    // What was asked before this press has nothing to add: a Try again that's still out.
    this.generation++;
    this.stopAwaiting();
    const reloading = (this.reloading = new AbortController());
    /** Another Reload, another file or none has taken this one's place. */
    const given = () => this.reloading !== reloading;
    const { machine, path } = selection.link;
    const started = performance.now();
    const response = await this.model.askRequest({
      t: "file.open",
      id: this.model.id(),
      m: machine,
      path,
      fetch: true,
    });
    if (given()) return;
    let result: Opened | undefined =
      response?.t === "file.content" ? response : undefined;
    // What only says that it couldn't be read this time leaves what's there.
    if (result?.file.error && !toSay.has(result.file.error)) result = undefined;
    let bytes: Uint8Array | undefined;
    let status = 0;
    if (result?.content && !result.file.error) {
      ({ status, bytes } = await fetchText(result.content, reloading.signal));
      if (given()) return;
      if (status === 404) result = { file: { error: "gone" } };
      else if (status === 413) result = tooLarge(result);
      else if (!bytes) result = undefined;
    }
    // As on opening: the address has run out, or the hub is busy.
    if ((status === 403 || status === 409) && !tries)
      return this.reload(tries + 1);
    if (status === 503 && tries < busyTries) {
      await new Promise((next) => setTimeout(next, busyWait));
      if (!given()) return this.reload(tries + 1);
      return;
    }
    this.reloading = undefined;
    if (!result) {
      this.notReloaded = true;
      return;
    }
    this.keepPlace = this.readingPlace();
    this.keptFrom = this.keepPlace && this.windowFrom;
    this.selecting.forget();
    this.picking.unmark();
    this.broken = new Set();
    this.retries = new PictureRetries();
    this.failed = false;
    this.result = result;
    this.fetched = bytes;
    this.clearTicket();
    if (result.download) this.ticketFrom(result, started);
  }

  /** What puts the same at the top again, of the text on screen, once it's drawn anew: a line by
   * its number, a part of a Markdown page by its words. */
  private readingPlace() {
    const stage = this.querySelector<HTMLElement>(".viewer-stage");
    if (!stage || !this.showsLines) return;
    const top = stage.getBoundingClientRect().top;
    const { scrollTop, scrollLeft } = stage;
    /** The stage as far down as it was, for where no line or part is to be held. */
    const asScrolled = () => {
      stage.scrollTop = scrollTop;
      stage.scrollLeft = scrollLeft;
    };
    // At the file's very start the reader stays there, and sees what's new above the old text.
    if (!scrollTop && !this.windowFrom) return asScrolled;
    const inSight = (element: Element) =>
      element.getBoundingClientRect().bottom > top;
    const markdown = !!this.parts;
    const all = () => [
      ...stage.querySelectorAll<HTMLElement>(
        markdown
          ? ".prose :is(h1, h2, h3, h4, h5, h6, p, li, pre, tr)"
          : ".file-line",
      ),
    ];
    // By the block first: the rows of one that's passed over would all be laid out.
    const block = [...stage.querySelectorAll(".line-block")].find(inSight);
    const at = [
      ...(block?.querySelectorAll<HTMLElement>(
        markdown ? "h1, h2, h3, h4, h5, h6, p, li, pre, tr" : ".file-line",
      ) ?? all()),
    ].find(inSight);
    if (!at) return asScrolled;
    const offset = at.getBoundingClientRect().top - top;
    const words = at.textContent;
    const index = all().indexOf(at);
    const same = all()
      .slice(0, index)
      .filter((part) => part.textContent === words).length;
    const id = at.id;
    const restore = () => {
      const parts = all();
      const to = markdown
        ? (parts.filter((part) => part.textContent === words)[same] ??
          parts[Math.min(index, parts.length - 1)])
        : (stage.querySelector<HTMLElement>(`#${CSS.escape(id)}`) ??
          parts.at(-1));
      if (!to) return;
      to.scrollIntoView({ block: "start", inline: "nearest" });
      // From where the text's pane begins now: a warning may have come above it.
      stage.scrollTop +=
        to.getBoundingClientRect().top -
        stage.getBoundingClientRect().top -
        offset;
      stage.scrollLeft = scrollLeft;
    };
    return restore;
  }

  /** Fetches the text that the answer left out. */
  private async load(selection: FileSelection, url: string, tries: number) {
    const fetching = (this.fetching = new AbortController());
    this.awaitAnswer();
    const { status, bytes } = await fetchText(url, fetching.signal);
    if (status === 503 && tries < busyTries)
      await new Promise((next) => setTimeout(next, busyWait));
    // Given up: the view has been left, or the file asked for again.
    if (this.fetching !== fetching) return;
    this.fetching = undefined;
    this.stopAwaiting();
    if (bytes) this.fetched = bytes;
    // The address has run out, or the hub is busy: asked again, it says how things are.
    else if (
      ((status === 403 || (status === 409 && inBox(selection.link.machine))) &&
        !tries) ||
      (status === 503 && tries < busyTries)
    )
      void this.open(selection, tries + 1);
    else if (status === 409 && inBox(selection.link.machine))
      this.result = { file: { error: "changed" } };
    else if (status === 404) this.result = { file: { error: "gone" } };
    else if (status === 413) this.grown();
    else this.failed = true;
  }

  /** It has grown past what's shown since the answer. */
  private grown() {
    this.result = tooLarge(this.result!);
  }

  private stopFetching() {
    this.fetching?.abort();
    this.fetching = undefined;
  }

  private again() {
    this.stopReloading();
    this.stopFetching();
    void this.open(this.selection!);
    // The button goes with what it retries: the keyboard stays in the view.
    this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
  }

  /** Said in the file's place, with a way to ask for it again. */
  private retry(words: string) {
    return this.center(
      html`<p role="status">${words}</p>
        <button class="btn" @click=${this.again}>Try again</button>`,
    );
  }

  private spinner() {
    return this.center(
      html`<span
        class="spinner"
        role="status"
        aria-label="Loading file"
      ></span>`,
    );
  }

  private awaitAnswer() {
    this.stopAwaiting();
    this.slowTimer = setTimeout(() => (this.slow = true), 10_000);
  }

  private stopAwaiting() {
    clearTimeout(this.slowTimer);
    this.slow = false;
  }

  private async failedPicture(url: string) {
    const selection = this.selection;
    const result = this.result;
    if (selection && url === result?.download) {
      const retry = await this.retries.retry(selection.link.machine, url);
      if (result !== this.result || !this.isConnected) return;
      if (retry) {
        this.stopReloading();
        this.result = undefined;
        this.clearTicket();
        return this.open(selection);
      }
    }
    this.broken = new Set(this.broken).add(url);
  }

  private close() {
    this.dispatchEvent(new Event("close"));
  }

  /** Whether the file's folder can be browsed: one of the host, where the hub lists files. */
  private browsable(machine: string) {
    return !!this.model.boxSupport?.browse && machine === boxMachine("host");
  }

  private openFolder(folder: string, replace: boolean) {
    this.dispatchEvent(
      new CustomEvent("open-folder", { detail: { folder, replace } }),
    );
  }

  private key(event: KeyboardEvent) {
    // At a desk the list beside the file is within reach of Tab.
    if (!desk()) keepTab(event, this);
  }

  /** The ticket that came with an answer asked for at `started`. */
  private ticketFrom({ file, download, downloadTTL }: Opened, started: number) {
    // A picture's address is of the file as it was answered for, and ends when that changes:
    // to download it, a ticket of its own is asked for.
    this.installTicket(
      download!,
      "kind" in file && file.kind === "image"
        ? undefined
        : (downloadTTL ?? 0) - (performance.now() - started),
    );
  }

  private clearTicket() {
    clearTimeout(this.renewTimer);
    clearTimeout(this.expireTimer);
    this.renewing = undefined;
    this.ticket = undefined;
    this.retryAttempt = 0;
    this.retryAt = 0;
  }

  private installTicket(url: string, ttl?: number) {
    clearTimeout(this.renewTimer);
    clearTimeout(this.expireTimer);
    if (!ttl || ttl <= 0) {
      this.ticket = undefined;
      void this.renewTicket();
      return;
    }
    this.retryAttempt = 0;
    this.retryAt = 0;
    const ticket: DownloadTicket = { url, expires: Date.now() + ttl };
    this.ticket = ticket;
    this.scheduleRenewal(ttl - Math.min(renewBefore, ttl / 2));
    this.expireTimer = setTimeout(() => {
      if (this.ticket === ticket) this.ticket = undefined;
    }, ttl);
  }

  private scheduleRenewal(delay: number) {
    clearTimeout(this.renewTimer);
    if (!document.hidden) {
      this.renewTimer = setTimeout(() => void this.renewTicket(), delay);
    }
  }

  private visibilityChanged = () => {
    if (document.hidden) {
      clearTimeout(this.renewTimer);
      return;
    }
    if (this.ticket && this.ticket.expires <= Date.now())
      this.ticket = undefined;
    void this.renewTicket(true);
  };

  private checkTicket = () => {
    if (document.hidden) return;
    const left = (this.ticket?.expires ?? 0) - Date.now();
    if (left <= 0) this.ticket = undefined;
    if (left <= renewBefore) void this.renewTicket();
  };

  private async renewTicket(onShow = false) {
    const selection = this.selection;
    if (
      !selection ||
      !this.result?.download ||
      this.renewing ||
      !this.isConnected ||
      document.hidden ||
      (!onShow && this.retryAt > performance.now())
    )
      return;
    const attempt = {};
    this.renewing = attempt;
    const { machine, path } = selection.link;
    const started = performance.now();
    const v =
      inBox(machine) &&
      !this.result.file.error &&
      this.result.file.kind === "image"
        ? new URL(this.result.download, location.href).searchParams.get("v")
        : null;
    const reply = await this.model.askRequest({
      t: "file.ticket",
      ...(v ? { v } : {}),
      id: this.model.id(),
      m: machine,
      path,
    });
    if (
      !this.isConnected ||
      selection !== this.selection ||
      this.renewing !== attempt
    )
      return;
    this.renewing = undefined;
    const ttl =
      reply?.t === "file.ticket"
        ? reply.downloadTTL - (performance.now() - started)
        : 0;
    if (reply?.t === "file.ticket" && ttl > 0) {
      this.installTicket(reply.download, ttl);
    } else {
      const delay = renewalRetryDelays[this.retryAttempt]!;
      this.retryAt = performance.now() + delay;
      this.retryAttempt = Math.min(
        this.retryAttempt + 1,
        renewalRetryDelays.length - 1,
      );
      this.scheduleRenewal(delay);
    }
  }

  // A backgrounded tab can miss its renewal timer. Never navigate to the
  // expired URL, and let the user click the real link once renewal finishes.
  private checkDownload = (event: MouseEvent) => {
    if (this.availableTicket && this.availableTicket.expires > Date.now())
      return;
    event.preventDefault();
    this.checkTicket();
  };

  private get owner() {
    const link = this.selection?.link;
    return link && commentsOwner(this.model, link.machine);
  }

  /** Where the open comment's lines are in the text on screen. */
  private writingAt(): Range | undefined {
    const c = this.field.writing?.c;
    if (!c || !this.shown) return;
    return placeOf(this.shown.lines, c) ?? { from: c.line, to: lastLine(c) };
  }

  /** A comment's field comes up below the lines. Nothing is kept before its first letter. */
  private pick({ from, to }: Range, selection?: CommentSelection) {
    const owner = this.owner,
      path = this.selection?.link.path;
    if (!owner || !path || !this.shown) return;
    const c: Comment = {
      id: uuid4(),
      path,
      ...quote(this.shown.lines, from, to),
      ...(selection ? { selection } : {}),
      seenAt: this.shown.at,
      text: "",
    };
    this.field.open(c);
  }

  /** Shift+click with a field open: the nearer end of its lines goes there. */
  private extend(to: Range) {
    const at = this.writingAt();
    const open = this.field.writing?.c;
    if (!at || !open || !this.shown) return false;
    const first =
      to.from < at.from ||
      (to.to <= at.to && to.from - at.from <= at.to - to.to);
    const range = first
      ? { from: to.from, to: at.to }
      : { from: at.from, to: to.to };
    // A comment on selected words becomes one on lines.
    const { endLine, more, selection, ...c } = open;
    this.field.type(c.text, {
      ...c,
      ...quote(this.shown.lines, range.from, range.to),
    });
    return true;
  }

  /** Back to the conversation, the cursor in its message field. */
  private write() {
    const owner = this.owner;
    this.field.finish();
    // The field gets the focus, not what opened the file.
    if (this.selection && !desk()) delete this.selection.trigger;
    if (owner)
      this.dispatchEvent(
        new CustomEvent("write-message", {
          detail: { m: owner.m, term: owner.term },
        }),
      );
  }

  /** The file's comments, the open one as it stands in its field. One on a change has a name of
   * the diff's, which may read like this file's path. */
  private comments(path: string) {
    return this.field.all(
      (c) => !c.change && c.path === path,
      () => this.selection?.link.path === path,
    );
  }

  /** The file's comments, each with where it stands in this text of it. One whose lines have
   * moved is kept under the numbers it's shown at. */
  private placed(lines: string[], path: string) {
    const owner = this.owner,
      seenAt = this.shown!.at;
    const comments = this.comments(path);
    const moved = comments.flatMap((c) => followed(lines, c, seenAt) ?? []);
    if (owner && moved.length)
      // Outside this draw, which watches what that writes.
      queueMicrotask(() => {
        for (const c of moved)
          if (c.id !== this.field.writing?.c.id)
            keepComment(this.model, owner, c);
          else {
            const { text } = this.field.writing.c;
            this.field.type(text, { ...c, text });
          }
      });
    // In the order their cards stand: by where their lines end, and of two that end at the same
    // line the shorter one first.
    return comments
      .map((c) => ({ c, at: placeOf(lines, c) }))
      .sort(
        (a, b) =>
          (a.at?.to ?? 0) - (b.at?.to ?? 0) ||
          (b.at?.from ?? 0) - (a.at?.from ?? 0),
      );
  }

  /** What the lines `range` of the text on screen are called. */
  private names(range: Range): Names {
    return this.parts
      ? partNames(
          this.parts.filter((p) => overlaps(p, range)).map((p) => p.kind),
        )
      : lineNames(range);
  }

  private card(c: Comment, names: Names, at?: Range) {
    const writing = c.id === this.field.writing?.c.id;
    const focus = c.id === this.field.focusOn;
    return commentCard(c, names, at, writing, focus, {
      type: (text) => this.field.type(text),
      done: () => this.field.finish(),
      remove: () => this.field.discard(c.id),
      edit: () => this.field.open(c),
      blank: this.field.blank(c.id),
    });
  }

  private lineLimitNote(start: number, end: number, total: number) {
    return this.note(
      `Showing lines ${count(start + 1)}–${count(end)} of ${count(total)}. Download for the rest.`,
    );
  }

  private note(text: string) {
    return html`<p class="ask-note ask-note--muted" role="status">${text}</p>`;
  }

  private center(content: unknown) {
    return html`<div class="file-center">${content}</div>`;
  }

  /** What says that the file may not be as the link or comment left it. It stands under the
   * head, where it's seen also as the file opens far down. */
  private warning: string | undefined;

  private stage(link: FilePlace, name: string) {
    this.warning = undefined;
    this.showsLines = false;
    this.parts = undefined;
    // What the file may have changed since.
    const said = link.step ? "this step" : "this message";
    const sent = link.step ? "this step" : "the link was sent";
    this.scrollTarget = undefined;
    // Read whatever the app's state, so that the page follows the hub coming back.
    const online = this.model.online;
    if (this.waiting && !online)
      return this.center(
        html`<p role="status">
          noclip isn't connected. The file opens when it's back.
        </p>`,
      );
    const delay = fileDelay(this.model, link.machine, this.result?.file);
    if (delay && !this.answered) {
      if (delay.retry) return this.retry(delay.words);
      const box = delay.start;
      const m = this.model;
      return this.center(
        html`<p role="status">
            ${delay.heading ? html`<b>${delay.heading}</b> ` : nothing}${delay.words}
          </p>
          ${delay.failure ? html`<p role="alert">${delay.failure}</p>` : nothing}
          ${
            box
              ? html`<button
                  type="button"
                  class="btn"
                  ?disabled=${!online || !!m.boxAsks.pending(box)}
                  @click=${() => void m.boxAsks.send(m, box, "start")}
                >
                  Start box
                </button>`
              : nothing
          }`,
      );
    }
    if (!this.result)
      return this.slow
        ? this.retry("No answer yet. The file shows here when it comes.")
        : this.spinner();
    const { file, download } = this.result;
    // The same picture as stands in the answer that names it.
    const picture = choosePicture(
      this.result,
      link.since,
      link.seen,
      this.broken,
    );
    if (picture.show !== "none") {
      if (picture.show === "changed") this.warning = `Changed since ${said}.`;
      return html`<div class="file-image">
        <img
          src=${picture.url}
          alt=${name}
          @error=${() => this.failedPicture(picture.url)}
        />
      </div>`;
    }
    if (file.error) {
      const machine = placeName(this.model, link.machine);
      switch (file.error) {
        case "box_old":
          return this.center(
            html`<p role="status">
              ${machine} was started before noclip could open its files. Stop it
              and start it again once its agents are done.
            </p>`,
          );
        case "timeout":
          return this.retry(
            "noclip can't read this file: the file could not be read in time",
          );
        case "box_reply":
          return this.retry(
            `noclip can't read this file: ${machine} gave no usable answer`,
          );
        case "changed":
          return this.retry("The file changed while it was being read.");
        case "special":
          return this.center(
            html`<p role="status">
              noclip can't read this file: not a regular file
            </p>`,
          );
      }
      // It's about to be a folder's listing.
      if (file.error === "folder" && this.browsable(link.machine))
        return this.spinner();
      const reason =
        file.error === "gone"
          ? `There's no file here now: ${attachmentName(shownPath(link.path))}`
          : file.error === "folder"
            ? "This is a folder. noclip can't show folders yet."
            : file.error === "denied"
              ? `noclip can't read this file: ${file.reason ?? "permission denied"}`
              : file.error === "offline"
                ? `${machine} is offline, so this file can't be opened now.`
                : file.error === "busy"
                  ? `Too many files are being read on ${machine}. Try again shortly.`
                  : file.error === "read_pending"
                    ? (file.reason ??
                      "Still waiting for an earlier read of this file. Try again later.")
                    : `noclip can't read this file: ${file.reason ?? "unknown error"}`;
      return this.center(html`<p role="status">${reason}</p>`);
    }
    if (file.kind !== "text") {
      return this.center(
        html`<p>
            ${
              file.kind === "large"
                ? `${fileSize(file.size)}, not shown here.`
                : file.kind === "unknown_large"
                  ? "Over 1 MiB, not shown here."
                  : "Not a text file."
            }
          </p>
          ${
            download
              ? html`<a
                  class="btn"
                  href=${ifDefined(this.availableTicket?.url)}
                  download=${inBox(link.machine) ? placeName(this.model, link.machine) + " - " + name : name}
                  aria-disabled=${!this.availableTicket}
                  @click=${this.checkDownload}
                  >Download</a
                >`
              : nothing
          }`,
      );
    }
    if (this.result.content && !this.fetched) {
      if (this.failed) return this.retry("The file couldn't be loaded.");
      return this.slow ? this.retry("Still loading.") : this.spinner();
    }
    const lines = this.lines(file.data);
    const total = lines.length;
    // A comment's lines don't turn a Markdown file into its source; a link to a line does.
    if (/\.(?:md|markdown)$/i.test(name) && (!link.line || link.near)) {
      return this.markdownPreview(lines, link);
    }
    // A comment that waits is shown by itself, not by marking its old numbers.
    const start = link.comment ? 0 : (link.line ?? 0);
    const end = link.endLine ?? start;
    const missingLine = start > total ? start : end > total ? end : 0;
    const placed = this.placed(lines, link.path);
    this.around ??= placed.find(({ c }) => c.id === link.comment)?.at?.from;
    const from = partStart(total, start || (this.around ?? 0), this.keptFrom);
    const to = Math.min(total, from + maxPreviewLines);
    this.windowFrom = from;
    this.showsLines = true;
    if (link.comment) this.scrollTarget = `comment-${link.comment}`;
    else if (start && start <= total) this.scrollTarget = `L${start}`;
    const commentable = !!this.owner;
    const colours = (this.shown!.colours ??= codeLines(lines, name));
    const first = start > from && start <= to ? start : from + 1;
    this.warning = missingLine
      ? `Line ${missingLine} is past the end of the file (${lineCount(lines.length)}). It may have changed since ${link.near ? "your comment" : sent}.`
      : link.since && file.modified > link.since && start
        ? `Changed since ${said}. Line ${start} may be a different one now.`
        : link.heading
          ? `No heading “${attachmentName(link.heading)}” in the file now. It may have changed since the link was sent.`
          : undefined;
    return html`${total > maxPreviewLines ? this.lineLimitNote(from, to, total) : nothing}
      ${placed
        .filter(({ at }) => !at)
        .map(({ c }) =>
          lostComment(
            c,
            this.card(c, lineNames({ from: c.line, to: lastLine(c) })),
          ),
        )}
      <div
        class="file-lines"
        ${ref((element) => {
          if (element instanceof HTMLElement) {
            element.style.setProperty(
              "--gutter-width",
              `${String(lines.length).length}ch`,
            );
          }
        })}
      >
        ${guard([lines, from], () => {
          const widest = widestLines(lines.slice(from, to));
          return html`<div class="file-widest" data-text=${widest}></div>`;
        })}
        ${Array.from(
          { length: Math.ceil((to - from) / blockLines) },
          (_, i) => {
            const top = from + i * blockLines + 1,
              bottom = Math.min(to, top + blockLines - 1);
            const cards = placed.filter(
              ({ at }) => at && at.to >= top && at.to <= bottom,
            );
            // What this block is drawn from, and no more, so that the rest stay as they are.
            const named = start <= bottom && end >= top;
            const stop = first >= top && first <= bottom ? first : 0;
            return guard(
              [
                lines,
                colours,
                top,
                bottom,
                named && `${start}-${end}`,
                commentable,
                stop,
                this.drawn(cards),
              ],
              () =>
                html`<div
                  class="line-block"
                  data-start=${top}
                  data-stop=${bottom}
                  ?data-cards=${cards.length > 0}
                  ${ref((element) => {
                    if (element instanceof HTMLElement)
                      element.style.setProperty(
                        "--block-height",
                        `calc(${guessedRows(lines, top, bottom)} * var(--leading-sm))`,
                      );
                  })}
                >
                  ${lines.slice(top - 1, bottom).map((line, i) => {
                    const number = top + i;
                    const indent = indented(/^[ \t]*/.exec(line)![0]);
                    const parts = colours[number - 1];
                    return html`<div
                        id=${`L${number}`}
                        class=${number >= start && number <= end ? "file-line file-line--selected" : "file-line"}
                        data-from=${ifDefined(commentable ? number : undefined)}
                      >
                        <span
                          class="file-line-number"
                          ?data-gutter=${commentable}
                          role=${ifDefined(commentable ? "button" : undefined)}
                          tabindex=${ifDefined(commentable ? (number === first ? 0 : -1) : undefined)}
                          aria-label=${ifDefined(commentable ? `Comment on line ${number}` : undefined)}
                          aria-hidden=${ifDefined(commentable ? undefined : "true")}
                          >${number}</span
                        >
                        ${
                          parts
                            ? html`<span
                                class="file-line-text"
                                ${indent}
                                ${filled(parts)}
                              ></span>`
                            : html`<span class="file-line-text" ${indent}
                                >${shownText(line)}</span
                              >`
                        }
                      </div>
                      ${repeat(
                        cards.filter(({ at }) => at!.to === number),
                        ({ c }) => c.id,
                        ({ c, at }) => this.card(c, this.names(at!), at),
                      )}`;
                  })}
                </div>`,
            );
          },
        )}
        <div class="range-layer" aria-hidden="true"></div>
      </div>`;
  }

  /** The lines of the text on screen. */
  private lines(data: string | undefined) {
    const from: unknown = this.fetched ?? data;
    if (!this.shown || this.shown.from !== from) {
      const bytes =
        this.fetched ??
        Uint8Array.from(atob(data ?? ""), (ch) => ch.charCodeAt(0));
      const text = new TextDecoder("utf-8", { ignoreBOM: true })
        .decode(bytes)
        .replace(/\r\n?/g, "\n");
      const lines = text ? text.replace(/\n$/, "").split("\n") : [];
      this.shown = { from, lines, at: Date.now() };
    }
    return this.shown.lines;
  }

  /** What the cards in a text are drawn from. */
  private drawn(placed: readonly { c: Comment; at: Range | undefined }[]) {
    const open = this.field.writing?.c.id;
    return [
      placed.some(({ c }) => c.id === open) ? open : "",
      ...placed.map(
        ({ c, at }) =>
          `${c.id} ${at?.from} ${at?.to} ${!!c.selection} ${this.field.drawnAs(c)}`,
      ),
    ].join("\n");
  }

  /** `around` is the line the file was opened at, if it's a comment's. `kept` is where the part
   * shown at a Reload began: the same is shown again, as parts are found in it by their words. */
  private parse(
    lines: string[],
    heading: string | undefined,
    around: number | undefined,
    kept: number | undefined,
  ) {
    const total = lines.length;
    const refs = total > maxPreviewLines ? collectRefDefs(lines) : undefined;
    const target =
      heading && refs ? locateHeading(lines, heading, refs) : undefined;
    const desired = partStart(
      total,
      target === undefined ? (around ?? 0) : target + 1,
      kept,
    );
    const from = desired ? markdownWindowStart(lines, desired) : 0;
    const to = Math.min(total, from + maxPreviewLines);
    let targetBlock: number | undefined;
    const parts: Part[] = [];
    const blocks: MdBlock[] = parseMarkdown(lines.slice(from, to).join("\n"), {
      file: true,
      maxTableCells: MAX_MARKDOWN_TABLE_CELLS,
      ...(refs ? { refs } : {}),
      onHeading: (line, block) => {
        if (line + from === target) targetBlock = block;
      },
      onPart: (node, first, last, kind) =>
        parts.push({ node, from: from + first, to: from + last, kind }),
    });
    const anchors = headingAnchors(blocks);
    const byNode = new Map(parts.map((p) => [p.node, p]));
    // A long text is drawn in blocks, each with the lines it's of (line-blocks.ts).
    let start = 0;
    const chunks = proseBlocks(blocks).map((end) => {
      const own = partsIn(blocks.slice(start, end), byNode);
      const chunk = {
        start,
        end,
        from: Math.min(...own.map((p) => p.from)),
        to: Math.max(...own.map((p) => p.to)),
      };
      start = end;
      return chunk;
    });
    const anchor = !heading
      ? undefined
      : targetBlock !== undefined
        ? (anchors[targetBlock] ?? undefined)
        : [heading, headingSlug(heading)].find((a) => anchors.includes(a));
    return {
      ...{ lines, heading, around, kept, from, to },
      ...{ blocks, anchors, anchor, parts, byNode, chunks },
      // A long file's heading may be in another part of it than the one shown.
      elsewhere: target !== undefined && (target < from || target >= to),
    };
  }

  private markdownPreview(lines: string[], link: FilePlace) {
    const { heading } = link;
    const placed = this.placed(lines, link.path);
    // A comment that waits is where its card is now, not at the numbers it's listed by.
    this.around ??= link.comment
      ? placed.find(({ c }) => c.id === link.comment)?.at?.from
      : link.near
        ? link.line
        : undefined;
    if (
      this.prose?.lines !== lines ||
      this.prose.heading !== heading ||
      this.prose.around !== this.around ||
      this.prose.kept !== this.keptFrom
    )
      this.prose = this.parse(lines, heading, this.around, this.keptFrom);
    const { from, to, blocks, anchors, anchor, parts, byNode, chunks } =
      this.prose;
    this.windowFrom = from;
    const total = lines.length;
    this.parts = parts;
    this.showsLines = true;
    const commentable = !!this.owner;
    // A comment's lines in the file, as its list or its message names them.
    const named =
      link.near && link.line && !link.comment
        ? { from: link.line, to: link.endLine ?? link.line }
        : undefined;
    this.scrollTarget = link.comment
      ? `comment-${link.comment}`
      : named
        ? `L${partAt(parts, named.from)?.from ?? parts[0]?.from}`
        : anchor;
    const tabbed = (named && parts.find((p) => overlaps(p, named))) ?? parts[0];
    const clippedTable = blocks.some(
      (block) => block.kind === "table" && block.clipped,
    );
    // What draws the blocks `start` to `end` of the text, and the cards under their parts.
    const draw = (
      cardsOf: typeof placed,
      start: number,
      end: number,
      first: boolean,
    ) => {
      const under = new Map<Part | undefined, unknown[]>();
      for (const { c, at } of cardsOf) {
        // Lines before the first part, as a rule's, stand at the top.
        const part = partAt(parts, at!.to);
        const cards = under.get(part) ?? [];
        under.set(part, [...cards, this.card(c, this.names(at!), at)]);
      }
      const pickable = (node: object): Pickable | undefined => {
        const p = byNode.get(node);
        if (!p || (!commentable && !named)) return;
        return {
          from: p.from,
          to: p.to,
          label: `Comment on ${p.kind.toLowerCase()}: ${firstWords(node)}`,
          tabbed: p === tabbed,
          selected: !!named && overlaps(p, named),
          after: under.get(p) ?? [],
        };
      };
      return [
        first ? (under.get(undefined) ?? nothing) : nothing,
        markdownBlocks(blocks.slice(start, end), {
          anchors: anchors.slice(start, end),
          ...(commentable || named ? { part: pickable } : {}),
        }),
      ];
    };
    const found = placed.filter(({ at }) => at);
    // The part each card stands under, looked up once: a long text has thousands of parts.
    const under = found.map((card) => ({
      card,
      part: partAt(parts, card.at!.to),
    }));
    const key = [this.prose, commentable, named?.from, named?.to];
    const content = chunks.length
      ? chunks.map((chunk, i) => {
          const own = under
            .filter(({ part }) =>
              part ? part.from >= chunk.from && part.from <= chunk.to : !i,
            )
            .map(({ card }) => card);
          return guard(
            [...key, this.drawn(own)],
            () =>
              html`<div
                class="line-block"
                data-start=${chunk.from}
                data-stop=${chunk.to}
                ?data-cards=${own.length > 0}
                ${ref((element) => {
                  if (element instanceof HTMLElement)
                    element.style.setProperty(
                      "--block-height",
                      `calc(${chunk.to - chunk.from + 1} * var(--leading-sm))`,
                    );
                })}
              >
                ${draw(own, chunk.start, chunk.end, !i)}
              </div>`,
          );
        })
      : guard([...key, this.drawn(placed)], () =>
          draw(found, 0, blocks.length, true),
        );
    if (heading && !anchor && !this.prose.elsewhere)
      this.warning = `No heading “${attachmentName(heading)}” in the file now. It may have changed since the link was sent.`;
    return html`${total > maxPreviewLines ? this.lineLimitNote(from, to, total) : nothing}
      ${clippedTable ? this.note(`Table preview limited to ${count(MAX_MARKDOWN_TABLE_CELLS)} cells. Download for the rest.`) : nothing}
      <div class="prose" ?data-parts=${commentable || !!named}>
        ${placed
          .filter(({ at }) => !at)
          .map(({ c }) =>
            lostComment(c, this.card(c, { on: "the old lines" })),
          )}
        ${content}
        <div class="range-layer" aria-hidden="true"></div>
      </div>`;
  }

  /** What the phone's bar says is marked. */
  private marked(range: Range) {
    if (!this.parts) return lineRange(range);
    const marked = this.parts.filter((p) => overlaps(p, range));
    return marked.length > 1 ? `${marked.length} parts` : marked[0]?.kind;
  }

  protected render() {
    const link = this.selection?.link;
    if (!link) return nothing;
    const slash = link.path.lastIndexOf("/");
    const name = attachmentName(link.path.slice(slash + 1));
    const prefix = inBox(link.machine)
      ? placeName(this.model, link.machine)
      : "";
    const folder = link.path.slice(0, slash) || "/";
    const shown = attachmentName(shownPath(folder));
    // A long one loses its start, so that the folder's own name stays. It isn't a <button>:
    // that stays whole, and where the line is too short all of it gives way to "…".
    const cut = html`<bdi dir="ltr">${shown}</bdi>`;
    const directory = html`${prefix ? `${prefix} · ` : ""}${
      this.browsable(link.machine)
        ? html`<span
            class="file-path file-folder"
            role="button"
            tabindex="0"
            aria-label=${`Browse ${shown}`}
            @click=${() => this.openFolder(folder, false)}
            @keydown=${(event: KeyboardEvent) => {
              if (event.key !== "Enter" && event.key !== " ") return;
              event.preventDefault();
              this.openFolder(folder, false);
            }}
            >${cut}</span
          >`
        : html`<span class="file-path">${cut}</span>`
    }`;
    const file = this.result?.file;
    const download = this.result?.download;
    const seen =
      this.result &&
      choosePicture(this.result, link.since, link.seen, this.broken).show ===
        "seen"
        ? link.seen
        : undefined;
    const stage = this.stage(link, name);
    const delay = this.delay;
    // Said beside the button, or in a narrow head in place of the file's time.
    const word = this.notReloaded ? "Couldn't reload" : "";
    const blocked =
      download && delay && this.answered
        ? this.note(
            delay.start
              ? delay.frame + ". Start it to download this file."
              : delay.words,
          )
        : nothing;
    const selectable = this.selectable;
    // Only where one can comment: a text that shows its lines, by tap.
    const marked = this.picking.marked;
    const bar =
      byTap() && this.owner && this.showsLines
        ? commentBar(
            marked && this.marked(marked),
            commentsOf(this.model, this.owner).length,
            this.parts ? "paragraph" : "line",
            {
              comment: () => this.picking.comment(),
              unmark: () => this.picking.unmark(),
              write: () => this.write(),
              press: this.selecting.press,
              commentSelected: this.selecting.comment,
            },
            { words: this.selecting.selected?.words, selectable },
          )
        : nothing;
    return html`<section
      class="viewer viewer--file side-pane"
      ?data-box-wait=${!!delay}
      role="dialog"
      aria-modal=${desk() ? "false" : "true"}
      aria-label="File viewer"
      @keydown=${this.key}
    >
      <div class="viewer-head">
        <header class="viewer-bar file-bar">
          <button
            class="icon-btn viewer-close"
            aria-label=${this.back ? "Back to the folder" : "Close file"}
            @click=${this.close}
          >
            ${icon(this.back ? "back" : "close")}
          </button>
          <span class="viewer-details" title=${attachmentName(link.path)}>
            <b>${name}</b>${
              seen
                ? html`<small
                    >${fileSize(seen.bytes)} · as the agent saw it ·
                    ${directory}</small
                  >`
                : file && !file.error
                  ? html`<small
                      >${file.kind === "unknown_large" ? "Over 1 MiB" : fileSize(file.size)}
                      ·
                      <span
                        class=${word ? "file-modified file-modified--over" : "file-modified"}
                        >modified ${dayOrTime(file.modified)}</span
                      >${word ? html`<span class="file-word-in" aria-hidden="true">${word}</span>` : nothing}
                      · ${directory}</small
                    >`
                  : prefix || this.browsable(link.machine)
                    ? html`<small>${directory}</small>`
                    : nothing
            }
          </span>
          ${
            // Announced without the role: the viewer's one status is the note about the file.
            nothing
          }
          <span class="sr-only" aria-live="polite" aria-atomic="true"
            >${word}</span
          >
          ${word ? html`<span class="file-word" aria-hidden="true">${word}</span>` : nothing}
          ${
            // A picture as the agent saw it never changes.
            seen
              ? nothing
              : html`<button
                  type="button"
                  class="icon-btn reload"
                  aria-label="Reload file"
                  title="Reload file"
                  aria-busy=${!!this.reloading}
                  ?disabled=${!this.model.online || !!delay || this.reading}
                  @click=${() => void this.reload()}
                >
                  ${icon("refresh")}
                </button>`
          }
          ${
            // What is downloaded is what is shown.
            seen
              ? html`<a
                  class="icon-btn"
                  href=${seen.url}
                  download=${pictureFileName(name, seen.media)}
                  aria-label="Download file"
                  >${icon("download")}</a
                >`
              : download
                ? html`<a
                    class="icon-btn"
                    href=${ifDefined(this.availableTicket?.url)}
                    download=${inBox(link.machine) ? placeName(this.model, link.machine) + " - " + name : name}
                    aria-label="Download file"
                    aria-disabled=${!this.availableTicket}
                    @click=${this.checkDownload}
                    >${icon("download")}</a
                  >`
                : nothing
          }
        </header>
        ${this.warning ? this.note(this.warning) : nothing}
      </div>
      <div class="viewer-stage">${blocked}${stage}</div>
      ${bar} ${this.selecting.button()}
    </section>`;
  }
}
