import { LitElement, html, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { ref } from "lit/directives/ref.js";
import type { FileContents, FileLink } from "../shared/chat.ts";
import { fileSize } from "./chat-view.ts";
import { icon } from "./icons.ts";
import { markdownBlocks } from "./markdown-view.ts";
import { headingAnchors, headingSlug, parseMarkdown } from "./markdown.ts";
import type { HubStore } from "./model.ts";
import { time } from "./presentation.ts";

export interface FileSelection {
  link: FileLink;
  trigger: HTMLElement;
}

type Opened = { file: FileContents; download?: string };

@customElement("hub-file-view")
export class HubFileView extends LitElement {
  @property({ attribute: false }) accessor selection: FileSelection | undefined;
  @property({ attribute: false }) accessor model!: HubStore;
  @state() private accessor result: Opened | undefined;
  @state() private accessor failedImage = false;
  private scrollTarget: string | undefined;

  protected createRenderRoot() {
    return this;
  }

  protected willUpdate(changed: PropertyValues<this>) {
    if (changed.has("selection")) {
      this.result = undefined;
      this.failedImage = false;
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
    const response = await this.model.chat.request({
      t: "file.open",
      id: this.model.id(),
      m: machine,
      path,
    });
    if (this.selection !== selection) return;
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
  }

  private close() {
    this.dispatchEvent(new Event("close"));
    this.selection?.trigger.focus();
  }

  private key(event: KeyboardEvent) {
    if (event.key === "Escape") {
      event.stopPropagation();
      this.close();
    }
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
          ? `This file is gone: ${link.path}`
          : file.error === "offline"
            ? `${machine} is offline, so this file can't be opened now.`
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
                : "Not a text file."
            }
          </p>
          ${download ? html`<a class="btn" href=${download} download=${name}>Download</a>` : nothing}`,
      );
    }
    const bytes = Uint8Array.from(atob(file.data ?? ""), (ch) =>
      ch.charCodeAt(0),
    );
    const text = new TextDecoder("utf-8", { ignoreBOM: true })
      .decode(bytes)
      .replace(/\r\n?/g, "\n");
    if (/\.(?:md|markdown)$/i.test(name) && !link.line) {
      const blocks = parseMarkdown(text);
      const anchors = headingAnchors(blocks);
      if (link.heading) {
        if (anchors.includes(link.heading)) this.scrollTarget = link.heading;
        else if (anchors.includes(headingSlug(link.heading)))
          this.scrollTarget = headingSlug(link.heading);
      }
      return html`${
          link.heading && !this.scrollTarget
            ? this.note(
                `No heading “${link.heading}” in the file now. It may have changed since the link was sent.`,
              )
            : nothing
        }
        <div class="prose">${markdownBlocks(blocks, { anchors })}</div>`;
    }
    const lines = text ? text.replace(/\n$/, "").split("\n") : [];
    const start = link.line ?? 0;
    const end = link.endLine ?? start;
    const missingLine =
      start > lines.length ? start : end > lines.length ? end : 0;
    if (start && start <= lines.length) this.scrollTarget = `L${start}`;
    return html`${
        missingLine
          ? this.note(
              `Line ${missingLine} is past the end of the file (${lines.length} lines). It may have changed since the link was sent.`,
            )
          : link.heading
            ? this.note(
                `No heading “${link.heading}” in the file now. It may have changed since the link was sent.`,
              )
            : nothing
      }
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
        ${lines.map(
          (line, i) =>
            html`<div
              id=${`L${i + 1}`}
              class=${i + 1 >= start && i + 1 <= end ? "file-line file-line--selected" : "file-line"}
            >
              <span class="file-line-number" aria-hidden="true">${i + 1}</span>
              <span class="file-line-text">${line}</span>
            </div>`,
        )}
      </div>`;
  }

  protected render() {
    const link = this.selection?.link;
    if (!link) return nothing;
    const slash = link.path.lastIndexOf("/");
    const name = link.path.slice(slash + 1);
    const directory = link.path.slice(0, slash) || "/";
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
            ? html`<span class="viewer-details" title=${link.path}>
                <b>${name}</b
                ><small
                  >${fileSize(file.size)} · modified ${time(file.modified)} ·
                  ${directory}</small
                >
              </span>`
            : nothing
        }
        ${
          download
            ? html`<a
                class="icon-btn"
                href=${download}
                download=${name}
                aria-label="Download file"
                >${icon("download")}</a
              >`
            : nothing
        }
      </header>
      <div class="viewer-stage">${this.stage(link, name)}</div>
    </section>`;
  }
}
