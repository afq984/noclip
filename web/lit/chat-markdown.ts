import { html } from "lit";
import { until } from "lit/directives/until.js";
import type { FileLink } from "../shared/chat.ts";
import {
  fileOccurrenceDigest,
  parseFileTarget,
  scanFileMarkdown,
  type FileOccurrence,
} from "./file-links.ts";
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
  const chars = Array.from(source);
  const marker = /\ue006([0-9]+)\ue006/g;
  const rendered = new Set<number>();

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
            >${label}</a
          >`
        : fallback;
    const match = verifiedOccurrence(record, link);
    return typeof match === "boolean"
      ? show(match)
      : until(match.then(show), fallback);
  };

  const replacements = [
    ...definitions.map((def) => ({ ...def, index: -1 })),
    ...links.map((link, index) => ({ ...link, index })),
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
      return [...span.text.matchAll(marker)].some(
        (match) => !!byOccurrence.get(Number(match[1]))?.digest,
      );
    return "spans" in span && span.spans.some(containsFileLink);
  };
  const renderedBlocks = markdownBlocks(
    parseMarkdown(chunks.join(""), chatOptions),
    {
      containsFileLink,
      literal: (text) =>
        escapeMarker(
          text.replace(marker, (raw, index: string) => {
            const link = links[Number(index)];
            if (!link) return raw;
            rendered.add(Number(index));
            return inertText(link);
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
            link ? renderOccurrence(link, i) : escapeMarker(match[0]),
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
  // visible as inert text even in that case.
  return [
    ...renderedBlocks,
    ...links.flatMap((link, i) =>
      rendered.has(i) ? [] : [html`<p>${inertText(link)}</p>`],
    ),
  ];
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
