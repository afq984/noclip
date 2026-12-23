import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ref } from "lit/directives/ref.js";
import { ifDefined } from "lit/directives/if-defined.js";
import {
  attachmentName,
  type FileContents,
  type FileLink,
} from "../shared/chat.ts";
import { fileSize } from "./chat-view.ts";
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
import { lineCount, time } from "./presentation.ts";

export interface FileSelection {
  link: FileLink;
  trigger: HTMLElement;
}

type Opened = { file: FileContents; download?: string; downloadTTL?: number };
type DownloadTicket = { url: string; expires: number };
const renewBefore = 60_000;
const renewalRetryDelays = [3_000, 6_000, 12_000, 30_000] as const;
const maxPreviewLines = 20_000;
const count = (value: number) => value.toLocaleString("en-US");
const previewStart = (total: number, line: number) =>
  line > maxPreviewLines
    ? Math.min(
        Math.max(0, total - maxPreviewLines),
        line - 1 - maxPreviewLines / 2,
      )
    : 0;

@customElement("hub-file-view")
export class HubFileView extends LitElement {
  @property({ attribute: false }) accessor selection: FileSelection | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  @state() private accessor result: Opened | undefined;
  @state() private accessor failedImage = false;
  @state() private accessor ticket: DownloadTicket | undefined;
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
    super.disconnectedCallback();
  }

  private escape = (event: KeyboardEvent) => {
    if (!this.selection || event.key !== "Escape") return;
    event.preventDefault();
    event.stopPropagation();
    this.close();
  };

  protected willUpdate(changed: PropertyValues<this>) {
    if (changed.has("selection")) {
      this.result = undefined;
      this.failedImage = false;
      this.clearTicket();
      if (this.selection) void this.open(this.selection);
    }
  }

  protected updated(changed: Map<PropertyKey, unknown>) {
    if (changed.has("selection") && this.selection)
      this.querySelector<HTMLButtonElement>(".viewer-close")?.focus();
    if (changed.has("result") && this.scrollTarget) {
      const target = this.querySelector(`#${CSS.escape(this.scrollTarget)}`);
      target?.scrollIntoView({
        block: this.selection?.link.line ? "center" : "start",
        inline: "nearest",
      });
    }
  }

  private async open(selection: FileSelection) {
    const { machine, path } = selection.link;
    const started = performance.now();
    const response = await this.model.chat.request({
      t: "file.open",
      id: this.model.id(),
      m: machine,
      path,
    });
    if (!this.isConnected || this.selection !== selection) return;
    this.result =
      response?.t === "file.content"
        ? response
        : {
            file: response
              ? {
                  error: "unreadable",
                  reason:
                    response.t === "err"
                      ? response.msg
                      : "The file response was unavailable.",
                }
              : { error: "offline" },
          };
    if (this.result.download) {
      this.installTicket(
        this.result.download,
        (this.result.downloadTTL ?? 0) - (performance.now() - started),
      );
    }
  }

  private close() {
    this.dispatchEvent(new Event("close"));
    this.selection?.trigger.focus();
  }

  private key(event: KeyboardEvent) {
    if (event.key === "Tab") {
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

  private stage(link: FileLink, name: string) {
    this.scrollTarget = undefined;
    if (!this.result)
      return this.center(
        html`<span
          class="spinner"
          role="status"
          aria-label="Loading file"
        ></span>`,
      );
    const { file, download } = this.result;
    if (file.error) {
      const machine =
        this.model.machines.find((item) => item.m === link.machine)?.label ??
        link.machine;
      const reason =
        file.error === "gone"
          ? `This file is gone: ${attachmentName(link.path)}`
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
    if (file.kind === "image" && download && !this.failedImage) {
      return html`<div class="file-image">
        <img
          src=${download}
          alt=${name}
          @error=${() => (this.failedImage = true)}
        />
      </div>`;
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
    const bytes = Uint8Array.from(atob(file.data ?? ""), (ch) =>
      ch.charCodeAt(0),
    );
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
              `Line ${missingLine} is past the end of the file (${lineCount(lines.length)}). It may have changed since the link was sent.`,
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
    const directory = attachmentName(link.path.slice(0, slash) || "/");
    const file = this.result?.file;
    const download = this.result?.download;
    return html`<section
      class="viewer viewer--file"
      role="dialog"
      aria-modal="true"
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
        ${
          file && !file.error
            ? html`<span
                class="viewer-details"
                title=${attachmentName(link.path)}
              >
                <b>${name}</b
                ><small
                  >${file.kind === "unknown_large" ? "Over 1 MiB" : fileSize(file.size)}
                  · modified ${time(file.modified)} · ${directory}</small
                >
              </span>`
            : nothing
        }
        ${
          download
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
