import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { ref } from "lit/directives/ref.js";
import { ifDefined } from "lit/directives/if-defined.js";
import {
  attachmentName,
  type FileContents,
  type FilePlace,
} from "../shared/chat.ts";
import { fileSize } from "./attachments.ts";
import { choosePicture, pictureFileName, type Opened } from "./host-file.ts";
import { icon } from "./icons.ts";
import { markdownBlocks } from "./markdown-view.ts";
import {
  collectRefDefs,
  headingAnchors,
  headingSlug,
  locateHeading,
  markdownWindowStart,
  MAX_MARKDOWN_TABLE_CELLS,
  parseMarkdown,
} from "./markdown.ts";
import type { HubStore } from "./model.ts";
import { lineCount, shownPath, time } from "./presentation.ts";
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
/** A text the hub is too busy to give is asked for again in a moment, this often. */
const busyTries = 3;
const busyWait = 2_000;
const count = (value: number) => value.toLocaleString("en-US");
/** A desk has the list beside the file; a phone has the file alone. */
const desk = () => matchMedia("(min-width: 900px)").matches;
/** The time of day of a change made today, else its day. */
function modified(at: number) {
  const then = new Date(at),
    now = new Date();
  if (then.toDateString() === now.toDateString()) return time(at);
  return then.toLocaleDateString("en-GB", {
    day: "numeric",
    month: "short",
    ...(then.getFullYear() === now.getFullYear() ? {} : { year: "numeric" }),
  });
}
const previewStart = (total: number, line: number) =>
  line > maxPreviewLines
    ? Math.min(
        Math.max(0, total - maxPreviewLines),
        line - 1 - maxPreviewLines / 2,
      )
    : 0;

@customElement("hub-file-view")
export class HubFileView extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor selection: FileSelection | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  @state() private accessor result: Opened | undefined;
  /** A text's bytes, where they are fetched apart from the answer. */
  @state() private accessor fetched: Uint8Array | undefined;
  /** They couldn't be. */
  @state() private accessor failed = false;
  private fetching: AbortController | undefined;
  /** The picture's address that failed, and was asked after once more. */
  private askedAfter = "";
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

  protected createRenderRoot() {
    return this;
  }

  connectedCallback() {
    super.connectedCallback();
    window.addEventListener("keydown", this.escape, true);
    window.addEventListener("focus", this.checkTicket);
    window.addEventListener("pageshow", this.checkTicket);
    document.addEventListener("visibilitychange", this.visibilityChanged);
    this.checkTicket();
  }

  disconnectedCallback() {
    window.removeEventListener("keydown", this.escape, true);
    window.removeEventListener("focus", this.checkTicket);
    window.removeEventListener("pageshow", this.checkTicket);
    document.removeEventListener("visibilitychange", this.visibilityChanged);
    this.clearTicket();
    this.stopAwaiting();
    this.stopFetching();
    super.disconnectedCallback();
  }

  private escape = (event: KeyboardEvent) => {
    if (!this.selection || event.key !== "Escape") return;
    // A sheet opened from the list beside the file lies over it, and the words of a search go first.
    const at = event.target;
    if (
      document.querySelector(".sheet-backdrop") ||
      (at instanceof HTMLInputElement && at.type === "search" && at.value)
    )
      return;
    event.preventDefault();
    event.stopPropagation();
    this.close();
  };

  protected willUpdate(changed: PropertyValues<this>) {
    if (changed.has("selection")) {
      this.result = undefined;
      this.fetched = undefined;
      this.failed = false;
      this.broken = new Set();
      this.askedAfter = "";
      this.waiting = false;
      this.stopFetching();
      this.stopAwaiting();
      this.clearTicket();
      if (this.selection) {
        this.over = this.model.route;
        void this.open(this.selection);
      }
    }
  }

  protected updated(changed: Map<PropertyKey, unknown>) {
    if (changed.has("selection")) {
      const before = changed.get("selection") as FileSelection | undefined;
      if (this.selection)
        this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
      // Not when another screen closed it: that has a focus of its own.
      else if (this.model && this.over === this.model.route)
        before?.trigger?.focus();
    }
    // With the connection gone, what failed is asked again when it's back.
    if (this.failed && !this.model.online) {
      this.failed = false;
      this.waiting = true;
    }
    if (this.waiting && this.selection && this.model.online) {
      this.waiting = false;
      void this.open(this.selection);
    }
    if (
      (changed.has("result") || changed.has("fetched")) &&
      this.scrollTarget
    ) {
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

  private async open(selection: FileSelection, tries = 0) {
    const { machine, path } = selection.link;
    const started = performance.now();
    this.failed = false;
    this.awaitAnswer();
    const response = await this.model.chat.request(
      { t: "file.open", id: this.model.id(), m: machine, path, fetch: true },
      true,
    );
    if (!this.isConnected || this.selection !== selection) return;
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
    const { file, download, downloadTTL } = this.result;
    if (download) {
      // A picture's address is of the file as it was answered for, and ends when that changes:
      // to download it, a ticket of its own is asked for.
      this.installTicket(
        download,
        "kind" in file && file.kind === "image"
          ? undefined
          : (downloadTTL ?? 0) - (performance.now() - started),
      );
    }
    if (this.result.content && !this.result.file.error)
      void this.load(selection, this.result.content, tries);
  }

  /** Fetches the text that the answer left out. */
  private async load(selection: FileSelection, url: string, tries: number) {
    const fetching = (this.fetching = new AbortController());
    this.awaitAnswer();
    let status = 0;
    let bytes: Uint8Array | undefined;
    try {
      const response = await fetch(url, { signal: fetching.signal });
      status = response.status;
      if (response.ok) bytes = new Uint8Array(await response.arrayBuffer());
    } catch {
      // The connection failed, or it was given up.
    }
    if (status === 503 && tries < busyTries)
      await new Promise((next) => setTimeout(next, busyWait));
    // Given up: the view has been left, or the file asked for again.
    if (this.fetching !== fetching) return;
    this.fetching = undefined;
    this.stopAwaiting();
    if (bytes) this.fetched = bytes;
    // The address has run out, or the hub is busy: asked again, it says how things are.
    else if (
      (status === 403 && !tries) ||
      (status === 503 && tries < busyTries)
    )
      void this.open(selection, tries + 1);
    else if (status === 404) this.result = { file: { error: "gone" } };
    else if (status === 413) this.grown();
    else this.failed = true;
  }

  /** It has grown past what's shown since the answer. */
  private grown() {
    const { content: _, ...result } = this.result!;
    const file = result.file as Extract<FileContents, { size: number }>;
    this.result = { ...result, file: { ...file, kind: "unknown_large" } };
  }

  private stopFetching() {
    this.fetching?.abort();
    this.fetching = undefined;
  }

  private again() {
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

  private failedPicture(url: string) {
    // The file may have changed, which ends its address: the hub says how it is now.
    if (url === this.result?.download && url !== this.askedAfter) {
      this.askedAfter = url;
      this.result = undefined;
      this.clearTicket();
      void this.open(this.selection!);
    } else this.broken = new Set(this.broken).add(url);
  }

  private close() {
    this.dispatchEvent(new Event("close"));
  }

  private key(event: KeyboardEvent) {
    // At a desk the list beside the file is within reach of Tab.
    if (event.key === "Tab" && !desk()) {
      const focusable = this.querySelectorAll<HTMLElement>(
        "button:not(:disabled), a[href]",
      );
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last?.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first?.focus();
      }
    }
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
    const reply = await this.model.chat.request({
      t: "file.ticket",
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
    if (this.ticket && this.ticket.expires > Date.now()) return;
    event.preventDefault();
    this.checkTicket();
  };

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

  private stage(link: FilePlace, name: string) {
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
      return html`<div class="file-image">
        ${
          picture.show === "changed"
            ? this.note(`Changed since ${said}.`)
            : nothing
        }
        <img
          src=${picture.url}
          alt=${name}
          @error=${() => this.failedPicture(picture.url)}
        />
      </div>`;
    }
    if (file.error) {
      const machine = placeName(this.model, link.machine);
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
                  href=${ifDefined(this.ticket?.url)}
                  download=${name}
                  aria-disabled=${!this.ticket}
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
    const bytes =
      this.fetched ??
      Uint8Array.from(atob(file.data ?? ""), (ch) => ch.charCodeAt(0));
    const text = new TextDecoder("utf-8", { ignoreBOM: true })
      .decode(bytes)
      .replace(/\r\n?/g, "\n");
    const lines = text ? text.replace(/\n$/, "").split("\n") : [];
    const total = lines.length;
    if (/\.(?:md|markdown)$/i.test(name) && !link.line) {
      return this.markdownPreview(lines, link.heading);
    }
    const start = link.line ?? 0;
    const end = link.endLine ?? start;
    const missingLine = start > total ? start : end > total ? end : 0;
    const from = previewStart(total, start);
    const to = Math.min(total, from + maxPreviewLines);
    if (start && start <= total) this.scrollTarget = `L${start}`;
    return html`${
        missingLine
          ? this.note(
              `Line ${missingLine} is past the end of the file (${lineCount(lines.length)}). It may have changed since ${sent}.`,
            )
          : link.since && file.modified > link.since && start
            ? this.note(
                `Changed since ${said}. Line ${start} may be a different one now.`,
              )
            : link.heading
              ? this.note(
                  `No heading “${attachmentName(link.heading)}” in the file now. It may have changed since the link was sent.`,
                )
              : nothing
      }
      ${total > maxPreviewLines ? this.lineLimitNote(from, to, total) : nothing}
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
        ${lines.slice(from, to).map((line, i) => {
          const number = from + i + 1;
          return html`<div
            id=${`L${number}`}
            class=${number >= start && number <= end ? "file-line file-line--selected" : "file-line"}
          >
            <span class="file-line-number" aria-hidden="true">${number}</span>
            <span class="file-line-text">${line}</span>
          </div>`;
        })}
      </div>`;
  }

  private markdownPreview(lines: string[], heading: string | undefined) {
    const total = lines.length;
    const refs = total > maxPreviewLines ? collectRefDefs(lines) : undefined;
    const target =
      heading && refs ? locateHeading(lines, heading, refs) : undefined;
    const desired = previewStart(total, (target ?? -1) + 1);
    const from = desired ? markdownWindowStart(lines, desired) : 0;
    const to = Math.min(total, from + maxPreviewLines);
    let targetBlock: number | undefined;
    const blocks = parseMarkdown(lines.slice(from, to).join("\n"), {
      maxTableCells: MAX_MARKDOWN_TABLE_CELLS,
      ...(refs ? { refs } : {}),
      onHeading: (line, block) => {
        if (line + from === target) targetBlock = block;
      },
    });
    const anchors = headingAnchors(blocks);
    if (heading) {
      if (targetBlock !== undefined)
        this.scrollTarget = anchors[targetBlock] ?? undefined;
      else if (anchors.includes(heading)) this.scrollTarget = heading;
      else if (anchors.includes(headingSlug(heading)))
        this.scrollTarget = headingSlug(heading);
    }
    const clippedTable = blocks.some(
      (block) => block.kind === "table" && block.clipped,
    );
    return html`${
        heading && !this.scrollTarget
          ? this.note(
              `No heading “${attachmentName(heading)}” in the file now. It may have changed since the link was sent.`,
            )
          : nothing
      }
      ${total > maxPreviewLines ? this.lineLimitNote(from, to, total) : nothing}
      ${clippedTable ? this.note(`Table preview limited to ${count(MAX_MARKDOWN_TABLE_CELLS)} cells. Download for the rest.`) : nothing}
      <div class="prose">${markdownBlocks(blocks, { anchors })}</div>`;
  }

  protected render() {
    const link = this.selection?.link;
    if (!link) return nothing;
    const slash = link.path.lastIndexOf("/");
    const name = attachmentName(link.path.slice(slash + 1));
    const directory = attachmentName(
      shownPath(link.path.slice(0, slash) || "/"),
    );
    const file = this.result?.file;
    const download = this.result?.download;
    const seen =
      this.result &&
      choosePicture(this.result, link.since, link.seen, this.broken).show ===
        "seen"
        ? link.seen
        : undefined;
    return html`<section
      class="viewer viewer--file"
      role="dialog"
      aria-modal=${desk() ? "false" : "true"}
      aria-label="File viewer"
      @keydown=${this.key}
    >
      <header class="viewer-bar">
        <button
          class="icon-btn viewer-close"
          aria-label="Close file"
          @click=${this.close}
        >
          ${icon("close")}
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
                    · modified ${modified(file.modified)} · ${directory}</small
                  >`
                : nothing
          }
        </span>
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
                  href=${ifDefined(this.ticket?.url)}
                  download=${name}
                  aria-label="Download file"
                  aria-disabled=${!this.ticket}
                  @click=${this.checkDownload}
                  >${icon("download")}</a
                >`
              : nothing
        }
      </header>
      <div class="viewer-stage">${this.stage(link, name)}</div>
    </section>`;
  }
}
