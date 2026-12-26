import { html } from "lit";
import { until } from "lit/directives/until.js";
import type { FileLink } from "../shared/chat.ts";
import type { TextLink } from "../shared/protocol.ts";
import {
  fileOccurrenceDigest,
  parseFileTarget,
  scanFileMarkdown,
  type FileOccurrence,
} from "./file-links.ts";
import { atDesk } from "./enter.ts";
import { markdownBlocks, spans } from "./markdown-view.ts";
import {
  MAX_MARKDOWN_TABLE_CELLS,
  parseInline,
  parseMarkdown,
  spansText,
  type MdSpan,
} from "./markdown.ts";

const chatOptions = {
  breaks: true,
  chat: true,
  maxTableCells: MAX_MARKDOWN_TABLE_CELLS,
};

type OpenFile = (link: FileLink, trigger: HTMLElement) => void;

const verified = new WeakMap<
  FileLink,
  { source: string; matches: boolean | Promise<boolean> }
>();

function verifiedOccurrence(record: FileLink, link: FileOccurrence) {
  const source = `${link.start}:${link.end}:${link.target}`;
  const previous = verified.get(record);
  if (previous?.source === source) return previous.matches;
  const matches = fileOccurrenceDigest(link).then(
    (digest) => record.digest === digest,
    () => false,
  );
  const check: { source: string; matches: boolean | Promise<boolean> } = {
    source,
    matches,
  };
  verified.set(record, check);
  void matches.then((valid) => (check.matches = valid));
  return matches;
}

// Keep literal private-use characters visibly escaped so neither source text
// nor a substituted occurrence can leak the renderer's delimiter.
const escapeMarker = (text: string) => text.replaceAll("\ue006", "\\ue006");

function labelSpans(link: FileOccurrence) {
  return parseInline(
    escapeMarker(link.label || link.target),
    0,
    true,
    undefined,
    undefined,
    true,
  );
}

function inertText(link: FileOccurrence) {
  return `${spansText(labelSpans(link))} (${escapeMarker(link.target)})`;
}

export function chatMarkdown(
  source: string,
  records: FileLink[],
  open: OpenFile,
) {
  const { links, definitions } = scanFileMarkdown(source);
  if (!links.length && !definitions.length)
    return markdownBlocks(parseMarkdown(escapeMarker(source), chatOptions));
  const byOccurrence = new Map(
    records.map((record) => [record.occurrence, record]),
  );
  const renderOccurrence = (link: FileOccurrence, i: number) => {
    const record = byOccurrence.get(i);
    const label = spans(labelSpans(link));
    const fallback = html`${label} (${escapeMarker(link.target)})`;
    if (!record?.digest || !parseFileTarget(link.target)) return fallback;
    const show = (valid: boolean) =>
      valid
        ? html`<a
            href="#"
            @click=${(event: MouseEvent) => {
              event.preventDefault();
              open(record, event.currentTarget as HTMLElement);
            }}
            ><span class="words">${label}</span></a
          >`
        : fallback;
    const match = verifiedOccurrence(record, link);
    return typeof match === "boolean"
      ? show(match)
      : until(match.then(show), fallback);
  };

  return markedBlocks(source, links, {
    removed: definitions,
    options: chatOptions,
    show: renderOccurrence,
    plain: inertText,
    isLink: (i) => !!byOccurrence.get(i)?.digest,
    lost: (link) => html`<p>${inertText(link)}</p>`,
  });
}

type Marked = {
  /** Spans of the source that are dropped from it. */
  removed?: { start: number; end: number }[];
  options?: Parameters<typeof parseMarkdown>[1];
  show: (link: FileOccurrence, i: number) => unknown;
  /** What an occurrence reads as where nothing can be drawn, as in a code block. */
  plain: (link: FileOccurrence, source: string) => string;
  isLink: (i: number) => boolean;
  /** Draws an occurrence whose marker the Markdown around it swallowed. */
  lost: (link: FileOccurrence, i: number) => unknown;
  code?: (text: string) => unknown;
  /** Draws a paragraph that holds these occurrences and nothing else, or leaves it be. */
  alone?: (occurrences: number[]) => unknown;
};

/** Renders `source` as Markdown with each of `links` drawn by `show`: a marker stands in for it
 * while the Markdown is read. */
function markedBlocks(
  source: string,
  links: FileOccurrence[],
  { removed = [], options, show, plain, isLink, lost, code, alone }: Marked,
) {
  const chars = Array.from(source);
  const marker = /\ue006([0-9]+)\ue006/g;
  const rendered = new Set<number>();
  const replacements = [
    ...removed.map((span) => ({ ...span, index: -1 })),
    ...links.map(({ start, end }, index) => ({ start, end, index })),
  ].sort((a, b) => a.start - b.start || b.end - a.end);
  const chunks: string[] = [];
  let cursor = 0;
  for (const part of replacements) {
    if (part.start >= cursor)
      chunks.push(escapeMarker(chars.slice(cursor, part.start).join("")));
    else chunks.push(" "); // A linked image inside a link needs its own anchor.
    if (part.index >= 0) chunks.push(`\ue006${part.index}\ue006`);
    cursor = Math.max(cursor, part.end);
  }
  chunks.push(escapeMarker(chars.slice(cursor).join("")));

  const containsFileLink = (span: MdSpan): boolean => {
    if (span.kind === "text")
      return [...span.text.matchAll(marker)].some((match) =>
        isLink(Number(match[1])),
      );
    return "spans" in span && span.spans.some(containsFileLink);
  };
  const paragraph = (spans: readonly MdSpan[]) => {
    const found: number[] = [];
    for (const span of spans) {
      if (span.kind === "break") continue;
      if (span.kind !== "text" || span.text.replace(marker, "").trim()) return;
      for (const match of span.text.matchAll(marker))
        found.push(Number(match[1]));
    }
    const drawn = found.length ? alone?.(found) : undefined;
    if (drawn !== undefined) for (const i of found) rendered.add(i);
    return drawn;
  };
  const renderedBlocks = markdownBlocks(
    parseMarkdown(chunks.join(""), options),
    {
      containsFileLink,
      paragraph,
      code,
      literal: (text) =>
        escapeMarker(
          text.replace(marker, (raw, index: string) => {
            const link = links[Number(index)];
            if (!link) return raw;
            rendered.add(Number(index));
            return plain(link, chars.slice(link.start, link.end).join(""));
          }),
        ),
      text: (text) => {
        const parts: unknown[] = [];
        let offset = 0;
        for (const match of text.matchAll(marker)) {
          const i = Number(match[1]);
          const link = links[i];
          if (link) rendered.add(i);
          parts.push(
            escapeMarker(text.slice(offset, match.index)),
            link ? show(link, i) : escapeMarker(match[0]),
          );
          offset = match.index + match[0].length;
        }
        return parts.length
          ? [...parts, escapeMarker(text.slice(offset))]
          : escapeMarker(text);
      },
    },
  );
  // A Markdown construct may consume a marker entirely. Keep the occurrence
  // visible even in that case.
  return [
    ...renderedBlocks,
    ...links.flatMap((link, i) => (rendered.has(i) ? [] : [lost(link, i)])),
  ];
}

/** The names a picture's file has; the hub goes by the same. */
const pictureName = /\.(?:png|jpe?g|gif|webp)$/i;

/** A host agent's text, with the paths the hub lists as `links` opening as files: a Markdown
 * link to one, and a code span that is one. */
export function textMarkdown(
  source: string,
  links: TextLink[],
  open: (link: TextLink, trigger: HTMLElement) => void,
  picture: (link: TextLink, words: string) => unknown,
) {
  const byTarget = new Map(links.map((link) => [link.target, link]));
  const anchor = (link: TextLink, content: unknown) =>
    html`<a
      href="#"
      class="file-link"
      @mousedown=${(event: MouseEvent) => {
        // At a desk a field keeps its focus, so that it can return there.
        if (atDesk()) event.preventDefault();
      }}
      @click=${(event: MouseEvent) => {
        event.preventDefault();
        open(link, event.currentTarget as HTMLElement);
      }}
      ><span class="words">${content}</span></a
    >`;
  // Found in the text as the hub finds them; other links, web ones among them, stay as written.
  const scan = scanFileMarkdown(source);
  const listed = ({ target }: { target: string }) => byTarget.has(target);
  const found = scan.links.filter(listed);
  const show = (occurrence: FileOccurrence) =>
    anchor(byTarget.get(occurrence.target)!, spans(labelSpans(occurrence)));
  const chars = Array.from(source);
  /** A Markdown picture of a picture's file, which shows in place where it stands alone. */
  const isPicture = ({ start, target }: FileOccurrence) =>
    chars[start] === "!" && pictureName.test(byTarget.get(target)!.path);
  return markedBlocks(source, found, {
    removed: scan.definitions.filter(listed),
    options: { images: true },
    alone: (occurrences) => {
      const pictures = occurrences.map((i) => found[i]!);
      if (!pictures.every(isPicture)) return undefined;
      return html`<div
        class=${pictures.length > 1 ? "pictures pictures--grid" : "pictures"}
      >
        ${pictures.map((occurrence) =>
          picture(
            byTarget.get(occurrence.target)!,
            spansText(labelSpans(occurrence)),
          ),
        )}
      </div>`;
    },
    show,
    plain: (_, written) => written,
    isLink: () => true,
    lost: (occurrence) => html`<p>${show(occurrence)}</p>`,
    code: (text) => {
      const link = byTarget.get(text);
      return link && anchor(link, html`<code>${text}</code>`);
    },
  });
}

export function inertFileLinks(source: string) {
  const { links } = scanFileMarkdown(source);
  if (!links.length) return escapeMarker(source);
  const chars = Array.from(source);
  const chunks: string[] = [];
  let cursor = 0;
  for (const { start, end, label, target } of links) {
    chunks.push(start >= cursor ? chars.slice(cursor, start).join("") : " ");
    chunks.push(inertText({ start, end, label, target }));
    cursor = Math.max(cursor, end);
  }
  return escapeMarker(chunks.join("") + chars.slice(cursor).join(""));
}
