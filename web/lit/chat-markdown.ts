import { html } from "lit";
import type { FileLink } from "../shared/chat.ts";
import {
  parseFileTarget,
  scanFileMarkdown,
  type FileOccurrence,
} from "./file-links.ts";
import { markdown, markdownBlocks, spans } from "./markdown-view.ts";
import {
  parseInline,
  parseMarkdown,
  spansText,
  type MdSpan,
} from "./markdown.ts";

type OpenFile = (link: FileLink, trigger: HTMLElement) => void;

export function chatMarkdown(
  source: string,
  records: FileLink[],
  open: OpenFile,
) {
  const { links, definitions } = scanFileMarkdown(source);
  if (!links.length && !definitions.length)
    return markdown(source, { breaks: true });
  const byOccurrence = new Map(
    records.map((record) => [record.occurrence, record]),
  );
  const chars = Array.from(source);
  // A source-absent marker lets the prose parser preserve the formatting
  // around each file link. Private-use delimiters also stop bare web URLs.
  const used = new Set(
    [...source.matchAll(/(?=(\ue006[0-9a-z]+\ue006))/g)].map(
      (match) => match[1],
    ),
  );
  let nonce = 0;
  while (used.has(`\ue006${nonce.toString(36)}\ue006`)) nonce++;
  const prefix = `\ue006${nonce.toString(36)}\ue006`;
  const marker = new RegExp(`${prefix}([0-9]+)\ue006`, "g");

  const renderOccurrence = (link: FileOccurrence, i: number) => {
    const record = byOccurrence.get(i);
    const label = spans(parseInline(link.label || link.target, 0, true));
    if (!record || !parseFileTarget(link.target))
      return html`${label} (${link.target})`;
    return html`<a
      href="#"
      @click=${(event: MouseEvent) => {
        event.preventDefault();
        open(record, event.currentTarget as HTMLElement);
      }}
      >${label}</a
    >`;
  };

  const replacements = [
    ...definitions.map((def) => ({ ...def, index: -1 })),
    ...links.map((link, index) => ({ ...link, index })),
  ].sort((a, b) => a.start - b.start || b.end - a.end);
  const chunks: string[] = [];
  let cursor = 0;
  for (const part of replacements) {
    if (part.start >= cursor)
      chunks.push(chars.slice(cursor, part.start).join(""));
    else chunks.push(" "); // A linked image inside a link needs its own anchor.
    if (part.index >= 0) chunks.push(`${prefix}${part.index}\ue006`);
    cursor = Math.max(cursor, part.end);
  }
  chunks.push(chars.slice(cursor).join(""));

  const containsFileLink = (span: MdSpan): boolean => {
    if (span.kind === "text")
      return [...span.text.matchAll(marker)].some((match) =>
        byOccurrence.has(Number(match[1])),
      );
    return "spans" in span && span.spans.some(containsFileLink);
  };
  return markdownBlocks(parseMarkdown(chunks.join(""), { breaks: true }), {
    containsFileLink,
    text: (text) => {
      const parts: unknown[] = [];
      let offset = 0;
      for (const match of text.matchAll(marker)) {
        const i = Number(match[1]);
        parts.push(
          text.slice(offset, match.index),
          links[i] ? renderOccurrence(links[i]!, i) : match[0],
        );
        offset = match.index + match[0].length;
      }
      return parts.length ? [...parts, text.slice(offset)] : text;
    },
  });
}

export function inertFileLinks(source: string) {
  const { links } = scanFileMarkdown(source);
  if (!links.length) return source;
  const chars = Array.from(source);
  const chunks: string[] = [];
  let cursor = 0;
  for (const { start, end, label, target } of links) {
    chunks.push(start >= cursor ? chars.slice(cursor, start).join("") : " ");
    chunks.push(
      `${spansText(parseInline(label || target, 0, true))} (${target})`,
    );
    cursor = Math.max(cursor, end);
  }
  return chunks.join("") + chars.slice(cursor).join("");
}
