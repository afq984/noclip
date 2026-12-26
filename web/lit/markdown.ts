// A deliberately small Markdown parser for transcript prose.
//
// Adapted from Collie web/src/lib/markdown.ts (MIT), Copyright (c) 2026 Altan Sarisin.
// See public/COLLIE-LICENSE.
//
// Agent prose renders through text bindings to avoid HTML injection. This parser
// produces an AST that markdown-view.ts maps to Lit templates. The parser has no dependencies.
//
// SCOPE. The subset agents actually emit: headings, fenced code, lists, blockquotes, rules,
// paragraphs, GFM tables; inline bold/italic/code/links. Not HTML passthrough. An image is never
// loaded here: it reads as its alt text (a badge is a link whose label is the alt text), unless the
// caller asks for image spans. The renderer then decides how to display them.
//
// NESTING. A list item holds the blocks indented under it: lists, code, paragraphs, tables. Quotes stay
// flat: a table or a list inside one is read as its text.
//
// TWO DELIBERATE OMISSIONS, both because this content is code-heavy:
//  - `_underscore_` emphasis is NOT supported. It would mangle `snake_case_identifiers`, which
//    appear constantly in agent output, and Claude writes emphasis with asterisks anyway.
//  - `*emphasis*` requires non-space just inside both delimiters, so a shell glob like
//    "rename *.ts to *.tsx" isn't silently swallowed into an italic run.

/**
 * An inline run within a paragraph/heading/list item.
 *
 * Emphasis and links carry CHILD SPANS, not a flat string, because agents nest them constantly —
 * ``**`c6fe96`**`` (bold wrapping code) is routine in agent prose, and a flat model rendered those
 * backticks literally. `code` is the one leaf: its content is verbatim by definition.
 */
import { closesFileFence, codeEnds, readFileFence } from "./file-links.ts";

export type MdSpan =
  | { kind: "text"; text: string }
  | { kind: "break" }
  | { kind: "code"; text: string }
  | { kind: "bold"; spans: MdSpan[] }
  | { kind: "italic"; spans: MdSpan[] }
  /**
   * `href` is already scheme-checked; anything unsafe never becomes a link (see `classifyHref`).
   * `rel` marks a link that is NOT a web address: a relative path (`./other.md`, `docs/x.md`), a
   * root-absolute one (`/x`) or a fragment (`#top`). The parser cannot say where those lead, only
   * the screen that shows the text can, so the renderer asks a resolver and, with none, shows the
   * label as plain text.
   */
  | { kind: "link"; href: string; spans: MdSpan[]; rel?: true }
  /**
   * `![alt](src)`, kept as an image only when the caller asked for images (`parseMarkdown`'s
   * `images`). The parser leaves `src` as written for the renderer to validate.
   */
  | { kind: "image"; alt: string; src: string }
  /**
   * A closed stretchtext stretch: `spans` is its short form, `key` names it for opening, `hue` is its
   * colour (0 to 3). Reserved for callers. The parser never emits it.
   */
  | { kind: "stretch"; key: string; hue: number; spans: MdSpan[] }
  /** The closer after an open stretch's long form, in its stretch's hue. Reserved for callers. The parser never emits it. */
  | { kind: "stretch-close"; key: string; hue: number }
  /**
   * Words an open stretch's long form added, in its stretch's hue, `faded` unless that stretch was
   * opened last. Reserved for callers. The parser never emits it.
   */
  | { kind: "tint"; hue: number; faded: boolean; spans: MdSpan[] };

/** `spans` is the item's first paragraph, `blocks` what's indented under it, `done` a task's box. */
export type MdItem = { spans: MdSpan[]; blocks?: MdBlock[]; done?: boolean };

export type MdBlock =
  | { kind: "heading"; level: number; spans: MdSpan[] }
  | { kind: "paragraph"; spans: MdSpan[] }
  /** Fenced code. `text` is verbatim — never inline-parsed. */
  | { kind: "code"; lang: string; text: string }
  | { kind: "list"; ordered: true; start: number; items: MdItem[] }
  | { kind: "list"; ordered: false; items: MdItem[] }
  | { kind: "quote"; spans: MdSpan[] }
  /**
   * GFM table. `align` is one entry per column (null = unaligned), and every row is padded or
   * truncated to that width so the renderer never has to reason about ragged input.
   */
  | {
      kind: "table";
      source: string;
      align: MdAlign[];
      header: MdSpan[][];
      rows: MdSpan[][][];
      clipped?: true;
    }
  | { kind: "rule" };

export type MdAlign = "left" | "center" | "right" | null;

/** A part of a document that can be pointed at by itself: a quote counts as a paragraph, and a
 * list item is its own words, without what's nested under it. */
export type MdPart =
  "Paragraph" | "Heading" | "List item" | "Table row" | "Code block";

/** Told of each part: what stands for it in the result (the block, the item, or the table row's
 * cells) and its source lines, the first being 1. */
export type OnPart = (
  node: object,
  from: number,
  to: number,
  part: MdPart,
) => void;

// Only these schemes may become a real link. Everything else (javascript:, data:, file:, vbscript:,
// or a made-up one) renders as its label, never as an anchor and never as its raw source: a link is
// the one place this view could otherwise hand a URL straight to the browser.
const SAFE_SCHEME = /^(https?:|mailto:)/i;
// Any scheme at all: letters first, then letters, digits, `+`, `-`, `.`, then the colon.
const ANY_SCHEME = /^[a-z][a-z0-9+.-]*:/i;
// A C0 control or DEL anywhere in a target. Browsers strip some of these before they read a scheme
// (`java\x01script:`), so a target holding one is refused outright rather than reasoned about.
// eslint-disable-next-line no-control-regex
const CONTROL_CHAR = /[\x00-\x1f\x7f]/;

/**
 * What a link target is: `external` for http(s) and mailto, `rel` for a scheme-less target (a
 * relative path, a root-absolute one or a fragment, kept as written), and null for everything else,
 * which must not become a link at all. A protocol-relative `//host` is null: it inherits the page
 * scheme and is a real navigation to a stranger's host, so it is as unsafe as a scheme.
 */
export function classifyHref(
  raw: string,
): { href: string; rel: boolean } | null {
  const href = raw.trim();
  if (href === "" || CONTROL_CHAR.test(href)) return null;
  if (SAFE_SCHEME.test(href)) return { href, rel: false };
  if (ANY_SCHEME.test(href)) return null;
  if (href.startsWith("//") || href.startsWith("/\\") || href.startsWith("\\"))
    return null;
  return { href, rel: true };
}

/** The href of an EXTERNAL link (http, https, mailto), or null for anything else. */
export function externalHref(raw: string): string | null {
  const target = classifyHref(raw);
  return target !== null && !target.rel ? target.href : null;
}

// Bare URLs become links readers can tap. This pattern comes last so the earlier alternatives take precedence: `[text](url)`
// starts at its `[`, a code span at its backtick, and both sit left of the `h`, so the leftmost-match
// rule hands those to their own branch and a URL inside them never reaches this one.
//
// The lookbehind keeps it to a URL that STARTS somewhere: no `xhttp://`, and no second match inside
// a URL this alternative already took. The tail class is what stops "see http://x." from swallowing
// the full stop, and "(http://x)" from swallowing the bracket — a URL may not END on sentence
// punctuation, though it may contain it. Both classes exclude reserved stretch markers (U+E000 to U+E006) so the URL stops at its boundary.
const BARE_URL =
  "(?<![\\w@/.-])((?:https?://|mailto:)[^\\s<>`\"'\\uE000-\\uE006]*[^\\s<>`\"'.,:;!?)\\]}\\uE000-\\uE006])";

/** One bare web address found inside a longer string: `[start, end)` and the href. */
export interface BareUrl {
  start: number;
  end: number;
  href: string;
}

/**
 * Every bare `http://`, `https://` or `mailto:` address in `text`, by the SAME rule the prose
 * autolinker uses ({@link BARE_URL}) and through the same scheme gate, so a code span and a sentence
 * agree on what an address is. A host with no dot (`http://devbox:8788`) counts. Claude Code prints
 * most addresses inside backticks, which the inline parser reads as a code span, so the renderer asks
 * this for the code span's own text.
 */
export function findBareUrls(text: string): BareUrl[] {
  const found: BareUrl[] = [];
  const re = new RegExp(BARE_URL, "g");
  let m: RegExpExecArray | null;
  while ((m = re.exec(text)) !== null) {
    const href = externalHref(m[1]!);
    if (href !== null)
      found.push({ start: m.index, end: m.index + m[1]!.length, href });
  }
  return found;
}

// The pieces of a link, each bounded, each with a branch that cannot match what the other can:
//  - LABEL holds anything but a bracket, or ONE image (`![alt](src)`), which is how a badge is
//    written: `[![build](badge.svg)](https://ci)`. An image always opens with `![`, and a plain
//    character can never be `[`, so the two branches never match the same text.
//  - URL_BODY holds anything but a paren or a space, or one level of balanced parens, which is how
//    a wiki address is written: `https://en.wikipedia.org/wiki/Foo_(bar)`.
//  - TITLE is the optional `"title"` or `'title'` after the address. It is dropped.
// Excluding `[` from a label also makes a run of `[` fail in one step each instead of 500.
const LABEL = String.raw`(?:[^\[\]]|!\[[^\[\]]{0,500}\]\([^)\s]{0,500}\)){0,500}`;
const URL_BODY = String.raw`(?:[^()\s]|\([^()\s]{0,200}\)){1,500}`;
const TITLE = String.raw`(?:\s{1,20}(?:"[^"]{0,300}"|'[^']{0,300}'))?`;
const DEST = String.raw`\(\s{0,20}(${URL_BODY})${TITLE}\s{0,20}\)`;

// Ordered so the greedier delimiters win: ``code`` before **bold** before *italic*.
// Emphasis can span a newline, but still forbids leading/trailing whitespace (see the glob note).
const INLINE_TAIL = [
  "\\*\\*(\\S(?:[\\s\\S]{0,500}?\\S)?)\\*\\*", // 3     bold
  "\\*(\\S(?:[^*]*?\\S)?)\\*", // 4     italic
  String.raw`!\[([^\[\]]{0,500})\]\(\s{0,20}(?:${URL_BODY})${TITLE}\s{0,20}\)`, // 5     an image, read as its alt text
  String.raw`\[(${LABEL})\]${DEST}`, // 6,7   [label](url "title")
  String.raw`\[(${LABEL})\]\[([^\[\]]{0,200})\]`, // 8,9   [label][ref] and [label][]
  String.raw`\[([^\[\]]{1,200})\]`, // 10    [ref], when a definition names it
  "<((?:https?://|mailto:)[^\\s<>]{1,500})>", // 11    <https://x>
  BARE_URL, // 12    a bare URL
].join("|");
const INLINE_RE = "(`+)([^`]+?)\\1|" + INLINE_TAIL;
const CHAT_INLINE_RE = "(`+)()|" + INLINE_TAIL;

// Emphasis nests, so parsing recurses into each body. Every level strips at least one delimiter pair,
// so it always terminates — this bound is belt-and-braces against pathological input, past which the
// remaining text is simply left as text.
const MAX_INLINE_DEPTH = 6;

/** Link reference definitions of one document: normalised label to the address it names, and
 * whether a link has used it. */
export type RefDefs = ReadonlyMap<string, { address: string; used: boolean }>;

/**
 * How many more `![alt](src)` of one document may become image spans. Shared by every inline parse
 * of the document and spent in reading order, so a file of a thousand pictures asks for the first
 * few and reads the rest as their alt text.
 */
export interface ImageBudget {
  left: number;
}

/** The most images one document asks the screen to draw, when it asks for any. */
export const MAX_DOCUMENT_IMAGES = 20;

/** What every inline parse of one document shares: its definitions, and its image budget if any. */
interface DocContext {
  defs: RefDefs;
  images?: ImageBudget;
  chat: boolean;
  file: boolean;
  remainingTableCells?: number;
}

// The parts of an image, re-read off the whole match: the alternation's own group holds only the alt.
const IMAGE_PARTS = new RegExp(
  String.raw`^!\[([^\[\]]{0,500})\]\(\s{0,20}(${URL_BODY})${TITLE}\s{0,20}\)$`,
);

/** `[Foo  Bar]` and `[foo bar]` name the same definition. */
const refKey = (label: string) =>
  label.trim().replace(/\s+/g, " ").toLowerCase();

/** Keep source line breaks in plain text, including text inside inline markup. */
function appendText(spans: MdSpan[], text: string): void {
  for (const [i, line] of text.split("\n").entries()) {
    if (i > 0) spans.push({ kind: "break" });
    if (line === "") continue;
    // Adjacent text can come from separate matches, such as a bracket that was prose.
    const prev = spans.at(-1);
    if (prev?.kind === "text") prev.text += line;
    else spans.push({ kind: "text", text: line });
  }
}

/**
 * Parse one line/paragraph of inline Markdown. Pure, and recursive through emphasis/link bodies.
 *
 * `inLink` is off everywhere but inside a link's own body, where it turns the bare-URL branch back
 * into plain text. `[the docs](https://a)` recurses into its label, and a label that is itself a URL
 * (or holds one) would otherwise nest an anchor inside an anchor, which is not a thing the DOM has.
 *
 * `defs` are the document's `[ref]: url` definitions, from `parseMarkdown`'s first pass. Without
 * them `[a][ref]` and `[ref]` stay text, which is also what they are when no definition names them.
 */
export function parseInline(
  text: string,
  depth = 0,
  inLink = false,
  defs?: RefDefs,
  images?: ImageBudget,
  chat = false,
): MdSpan[] {
  const spans: MdSpan[] = [];
  const push = (span: MdSpan) => {
    if (span.kind === "text") appendText(spans, span.text);
    else spans.push(span);
  };
  if (depth >= MAX_INLINE_DEPTH) {
    push({ kind: "text", text });
    return spans;
  }

  /**
   * One link to `rawHref` with `label` read as Markdown. A target that may not become a link leaves
   * its LABEL (never the `[a](javascript:...)` source, which would show the address it refused);
   * a label with nothing in it falls back to the address.
   */
  const pushLink = (label: string, rawHref: string) => {
    const target = classifyHref(rawHref);
    const body = parseInline(label, depth + 1, true, defs, undefined, chat);
    if (target === null) {
      for (const span of body) push(span);
      return;
    }
    const labelSpans =
      body.length > 0 ? body : [{ kind: "text" as const, text: target.href }];
    push(
      target.rel
        ? { kind: "link", href: target.href, spans: labelSpans, rel: true }
        : { kind: "link", href: target.href, spans: labelSpans },
    );
  };

  // A fresh regex per call: INLINE_RE is stateful (`g`), and recursion would otherwise clobber the
  // parent's lastIndex mid-scan.
  const re = new RegExp(chat ? CHAT_INLINE_RE : INLINE_RE, "g");
  const code = chat ? codeEnds(text) : undefined;
  let last = 0;
  let m: RegExpExecArray | null;

  while ((m = re.exec(text)) !== null) {
    push({ kind: "text", text: text.slice(last, m.index) });
    last = m.index + m[0].length;
    if (m[2] !== undefined) {
      if (!code) push({ kind: "code", text: m[2].replaceAll("\n", " ") });
      else {
        const end = code.get(m.index);
        if (end === undefined) push({ kind: "text", text: m[0] });
        else {
          push({
            kind: "code",
            text: text.slice(last, end - m[0].length).replaceAll("\n", " "),
          });
          last = re.lastIndex = end;
        }
      }
    } else if (m[3] !== undefined)
      push({
        kind: "bold",
        spans: parseInline(m[3], depth + 1, inLink, defs, images, chat),
      });
    else if (m[4] !== undefined)
      push({
        kind: "italic",
        spans: parseInline(m[4], depth + 1, inLink, defs, images, chat),
      });
    else if (m[5] !== undefined) {
      // An image is its alt text, unless the caller asked for images and the budget lasts. Inside a
      // link's label it stays text, so a badge is still one link and never a picture inside one.
      const src =
        images !== undefined && images.left > 0 && !inLink
          ? IMAGE_PARTS.exec(m[0])?.[2]
          : undefined;
      if (src !== undefined && images !== undefined) {
        images.left--;
        push({ kind: "image", alt: m[5], src });
      } else push({ kind: "text", text: m[5] });
    } else if (m[6] !== undefined && m[7] !== undefined) pushLink(m[6], m[7]);
    else if (m[8] !== undefined || m[10] !== undefined) {
      // `[label][ref]`, `[label][]` and `[ref]`: the address is a definition's, found by its key.
      const label = m[8] ?? m[10]!;
      const key = refKey(
        m[9] === undefined || m[9].trim() === "" ? label : m[9],
      );
      const def = defs?.get(key);
      if (def) {
        // Brackets alone may be prose, as in "2 [FAIL] lines": only a web address makes them a link.
        if (m[8] !== undefined || externalHref(def.address) !== null)
          def.used = true;
        if (inLink) push({ kind: "text", text: label });
        else pushLink(label, def.address);
      } else {
        // No such definition: it is a bracket in prose. Take the `[` as text and rescan after it, so
        // `[**a**]` keeps its bold and a link further along the line still links.
        push({ kind: "text", text: "[" });
        last = re.lastIndex = m.index + 1;
      }
    } else if (m[11] !== undefined) {
      // `<https://x>` reads as the address itself, without the angle brackets.
      const href = inLink ? null : externalHref(m[11]);
      if (href)
        push({ kind: "link", href, spans: [{ kind: "text", text: m[11] }] });
      else push({ kind: "text", text: m[11] });
    } else if (m[12] !== undefined) {
      // Its own text is its label, so the reader sees the address they would tap. Through the same
      // gate as every other link, even though the pattern already limited the scheme: one gate.
      const href = inLink ? null : externalHref(m[12]);
      if (href)
        push({ kind: "link", href, spans: [{ kind: "text", text: m[12] }] });
      else push({ kind: "text", text: m[12] });
    }
  }
  push({ kind: "text", text: text.slice(last) });
  return spans;
}

// A SOURCE LINE this long is a minified file or a data dump, not prose, and every inline branch is
// superlinear in the worst case. Long lines render as plain text. The paragraph
// bound also catches many short lines joined into one run.
export const MAX_MARKDOWN_TABLE_CELLS = 20_000;
const MAX_LINE_CHARS = 2000;
const MAX_JOINED_CHARS = 50_000;

/** Inline-parse `text`, unless any of the source `lines` it came from is too long to try. */
function parseBounded(
  text: string,
  lines: readonly string[],
  doc: DocContext,
): MdSpan[] {
  if (
    text.length > MAX_JOINED_CHARS ||
    lines.some((l) => l.length > MAX_LINE_CHARS)
  ) {
    const spans: MdSpan[] = [];
    appendText(spans, text);
    return spans;
  }
  return parseInline(text, 0, false, doc.defs, doc.images, doc.chat);
}

// A LINK REFERENCE DEFINITION: `[ref]: https://x "Title"` on a line of its own. More than three
// spaces in, as under a list's point, only a web address counts: a path would be lost from sight.
// It names an address for `[text][ref]` and `[ref]`, and is not itself drawn. `[^1]:` is a footnote,
// not a definition, and stays a paragraph. Every part is bounded.
const REF_DEF =
  /^[ \t]{0,40}\[([^[\]\n^][^[\]\n]{0,199})\]:[ \t]{1,20}(<[^<>\s]{1,500}>|\S{1,500})(?:[ \t]{1,20}(?:"[^"\n]{0,300}"|'[^'\n]{0,300}'|\([^()\n]{0,300}\)))?[ \t]{0,20}$/;
// More definitions than any README holds is a hostile file; the rest are left as paragraphs.
const MAX_REF_DEFS = 1000;

/** The definition on `line`, as `[key, address]`, or null. */
function readRefDef(line: string): [string, string] | null {
  if (line.length > MAX_LINE_CHARS) return null;
  const m = REF_DEF.exec(line);
  if (!m) return null;
  const target = m[2]!.startsWith("<") ? m[2]!.slice(1, -1) : m[2]!;
  if (indentOf(line) > 3 && externalHref(target) === null) return null;
  return [refKey(m[1]!), target];
}

/** First pass: every definition outside a fenced block. The first definition of a label wins. */
export function collectRefDefs(
  lines: readonly string[],
  chat = false,
): RefDefs {
  const defs = new Map<string, { address: string; used: boolean }>();
  let fence: string | undefined;
  for (const line of lines) {
    if (fence !== undefined) {
      if (closesFence(line, fence, chat)) fence = undefined;
      continue;
    }
    const next = readFence(line.replace(MARKER, ""), chat);
    if (next) {
      fence = next.mark;
      continue;
    }
    if (defs.size >= MAX_REF_DEFS) continue;
    const def = readRefDef(line);
    if (def !== null && !defs.has(def[0]))
      defs.set(def[0], { address: def[1], used: false });
  }
  return defs;
}

/** Whether `line` is a definition that isn't drawn. In a file that is every one. Elsewhere it's the
 * one its links use: a second for the same label is text, unless it says the same. */
function hidesLine(line: string, { defs, file }: DocContext): boolean {
  const def = readRefDef(line);
  const known = def && defs.get(def[0]);
  return !!known && (file || known.address === def[1]);
}

const HEADING = /^(#{1,6})\s+(.*)$/;
const FENCE = /^\s*(?:```|~~~)\s*(\S*)/;
const MARKER = /^\s*(?:\d{1,9}[.)]|[-*+])\s+/;
/** Whether a fence opens here, also on a list item's own line. */
const opensFence = (line: string) => FENCE.test(line.replace(MARKER, ""));
function readFence(line: string, chat: boolean) {
  if (chat) return readFileFence(line);
  const fence = FENCE.exec(line);
  return fence ? { mark: "", lang: fence[1] ?? "" } : undefined;
}

function closesFence(line: string, fence: string, chat: boolean) {
  return chat ? closesFileFence(fence, readFileFence(line)) : FENCE.test(line);
}

const RULE = /^\s*(?:-{3,}|\*{3,}|_{3,})\s*$/;
const LIST_ITEM = /^\s*(?:(\d{1,9})[.)]|[-*+])\s+(.*)$/;
const TASK = /^\[([ xX])\]\s+(?=\S)/;
// An item's own blocks are indented by at least this much more than its marker. Agents write two
// spaces under "1." too, where the specification wants three.
const ITEM_INDENT = 2;
// Lists nested deeper than this read as one level.
const MAX_LIST_DEPTH = 8;
const QUOTE = /^\s*>\s?(.*)$/;

// A table is recognised by its DELIMITER row, never by the header alone: a line of prose containing
// a pipe is common, `| --- | :-: |` under it is not. Both spellings agents emit are accepted —
// with outer pipes and without — but the row must carry at least one pipe, so a bare `---` stays a
// horizontal rule, and every cell must be dashes (optionally colon-flanked), so `|---|:` is not one.
const TABLE_DELIM = /^\s*\|?(?:\s*:?-+:?\s*\|)+(?:\s*:?-+:?)?\s*\|?\s*$/;

/** The columns of white space before a line's text, a tab counting up to the next multiple of 4. */
function indentOf(line: string): number {
  let width = 0;
  for (const ch of line) {
    if (ch === " ") width++;
    else if (ch === "\t") width += 4 - (width % 4);
    else break;
  }
  return width;
}

/** `line` without up to `width` columns of leading white space. */
function dedent(line: string, width: number): string {
  let at = 0;
  let column = 0;
  while (column < width && (line[at] === " " || line[at] === "\t"))
    column += line[at++] === " " ? 1 : 4 - (column % 4);
  // A tab that reaches past the edge leaves the rest of its columns.
  return " ".repeat(Math.max(0, column - width)) + line.slice(at);
}

/** Code without the indentation of its fence, up to `width` columns, and only what every line has:
 * agents also write code flush left under an indented fence, and its own levels must stay. */
function dedentCode(body: readonly string[], width: number): string[] {
  let common: string | undefined;
  for (const line of body) {
    if (line.trim() === "") continue;
    const space = /^[ \t]*/.exec(line)![0];
    if (common === undefined) common = space;
    else {
      let same = 0;
      while (same < common.length && common[same] === space[same]) same++;
      common = common.slice(0, same);
    }
  }
  let cut = 0;
  let column = 0;
  for (const ch of common ?? "") {
    column += ch === "\t" ? 4 - (column % 4) : 1;
    if (column > width) break;
    cut++;
  }
  return body.map((line) => line.slice(cut));
}

/** The lines under an item without its indentation. */
function dedentItem(lines: readonly string[], chat: boolean): string[] {
  const edge = indentOf(lines.find((l) => l.trim() !== "")!);
  const out: string[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i++]!;
    out.push(dedent(line, edge));
    const fence = readFence(line, chat);
    if (!fence) continue;
    const start = i;
    while (i < lines.length && !closesFence(lines[i]!, fence.mark, chat)) i++;
    const own = Math.min(edge, indentOf(line));
    for (const code of dedentCode(lines.slice(start, i), own)) out.push(code);
    if (i < lines.length) out.push(dedent(lines[i++]!, edge));
  }
  return out;
}

/** Split one table row into raw cell strings. `\|` is an escaped pipe, not a column break. */
function splitRow(line: string): string[] {
  const cells: string[] = [];
  let cur = "";
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]!;
    if (ch === "\\" && line[i + 1] === "|") {
      cur += "|";
      i++;
    } else if (ch === "|") {
      cells.push(cur);
      cur = "";
    } else cur += ch;
  }
  cells.push(cur);
  // Outer pipes produce empty edge cells; they are punctuation, not columns.
  if (cells.length > 1 && cells[0]!.trim() === "") cells.shift();
  if (cells.length > 1 && cells[cells.length - 1]!.trim() === "") cells.pop();
  return cells.map((c) => c.trim());
}

function parseAlign(line: string): MdAlign[] {
  return splitRow(line).map((cell) => {
    const left = cell.startsWith(":");
    const right = cell.endsWith(":");
    if (left && right) return "center";
    if (right) return "right";
    if (left) return "left";
    return null;
  });
}

/**
 * Pad/truncate a BODY row to the header's width, so the renderer can assume a rectangle. Ragged body
 * rows are legal GFM and agents emit them; a ragged delimiter row is not — see `startsTable`.
 */
function fitRow(line: string, width: number, doc: DocContext): MdSpan[][] {
  const cells = splitRow(line)
    .slice(0, width)
    .map((cell) => parseBounded(cell, [line], doc));
  while (cells.length < width) cells.push([]);
  return cells;
}

/**
 * True when `line` opens a table — i.e. the line under it is a delimiter row of the SAME width.
 *
 * The width check is what GFM requires, and it is load-bearing here rather than pedantic: without
 * it, any prose line containing a pipe that happens to sit above a dashed line becomes a table split
 * at that pipe. Matching the spec keeps the false positives out.
 *
 * Two side doors remain, both rare enough to leave: a header that also parses as a list item
 * (`1. Name | Value`) is claimed by the list branch, which runs first, and the body loop below takes
 * any pipe-bearing line — so two tables with no blank line between them merge into one.
 */
const startsTable = (line: string, next: string | undefined) =>
  line.includes("|") &&
  next !== undefined &&
  // A line this long is a data dump, not a table, and the delimiter test is superlinear on spaces.
  line.length <= MAX_LINE_CHARS &&
  next.length <= MAX_LINE_CHARS &&
  TABLE_DELIM.test(next) &&
  splitRow(next).length === splitRow(line).length;

const endsParagraph = (
  line: string,
  next: string | undefined,
  doc: DocContext,
) =>
  line.trim() === "" ||
  HEADING.test(line) ||
  readFence(line, doc.chat) !== undefined ||
  RULE.test(line) ||
  QUOTE.test(line) ||
  LIST_ITEM.test(line) ||
  hidesLine(line, doc) ||
  startsTable(line, next);

/** Where the blocks indented by `indent` from line `from` on end: they belong to the item before.
 * `first` stands in for that line, where the item starts with a block. */
function itemEnd(
  lines: readonly string[],
  from: number,
  indent: number,
  doc: DocContext,
  first?: string,
): number {
  const { chat } = doc;
  let end = from;
  let i = from;
  // An unindented line may go on with the paragraph before it, but with nothing else.
  let text = false;
  while (i < lines.length) {
    const line = i === from && first !== undefined ? first : lines[i]!;
    if (line.trim() === "") {
      text = false;
      i++;
      continue;
    }
    const inside = indentOf(line) >= indent;
    if (!inside && !(text && !endsParagraph(line, lines[i + 1], doc))) break;
    const fence = inside ? readFence(line, chat) : undefined;
    i++;
    if (fence) {
      while (i < lines.length && !closesFence(lines[i]!, fence.mark, chat)) i++;
      i = Math.min(i + 1, lines.length);
    }
    text = !fence && !line.includes("|");
    end = i;
  }
  return end;
}

/** Locate a heading without constructing the blocks for an entire file. */
export function locateHeading(
  lines: readonly string[],
  fragment: string,
  defs = collectRefDefs(lines),
) {
  const alternate = headingSlug(fragment);
  const seen = new Map<string, number>();
  let fenced = false;
  let fallback: number | undefined;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]!;
    if (fenced ? FENCE.test(line) : opensFence(line)) {
      fenced = !fenced;
      continue;
    }
    if (fenced) continue;
    const heading = HEADING.exec(line)?.[2];
    if (!heading) continue;
    const text =
      line.length <= MAX_LINE_CHARS && /[`*\[<>]/.test(heading)
        ? spansText(parseInline(heading, 0, false, defs))
        : heading;
    const slug = headingSlug(text);
    if (!slug) continue;
    const duplicates = seen.get(slug) ?? 0;
    seen.set(slug, duplicates + 1);
    const anchor = duplicates ? `${slug}-${duplicates}` : slug;
    if (anchor === fragment) return i;
    if (anchor === alternate && fallback === undefined) fallback = i;
  }
  return fallback;
}

/** Avoid treating the closer of a fence spanning the window boundary as an opener. */
export function markdownWindowStart(lines: readonly string[], start: number) {
  let fenced = false;
  for (let i = 0; i < start; i++) {
    if (fenced ? FENCE.test(lines[i]!) : opensFence(lines[i]!))
      fenced = !fenced;
  }
  if (!fenced) return start;
  while (start < lines.length && !FENCE.test(lines[start]!)) start++;
  return start + 1;
}

/**
 * Parse Markdown into blocks. The pure parser is independent of Lit and the DOM,
 * so the grammar can be tested directly.
 *
 * `images` asks for `![alt](src)` as image spans, the first {@link MAX_DOCUMENT_IMAGES} of the
 * document in reading order; without it every image is its alt text, as the transcript wants.
 * `breaks` keeps single source line breaks in prose. By default prose reflows.
 * `file` is for a Markdown file, whose link definitions never show: authors keep notes in them. In
 * what an agent writes, one that no link uses is text, such as "[FAIL]: TestFoo".
 */
export function parseMarkdown(
  source: string,
  opts: {
    images?: boolean;
    breaks?: boolean;
    chat?: boolean;
    file?: boolean;
    maxTableCells?: number;
    refs?: RefDefs;
    onHeading?: (line: number, block: number) => void;
    onPart?: OnPart;
  } = {},
): MdBlock[] {
  const lines = source.split("\n");
  const chat = opts.chat === true;
  const file = opts.file === true;
  const parse = (
    defs: RefDefs,
    onHeading = opts.onHeading,
    onPart = opts.onPart,
  ) =>
    parseBlocks(
      lines,
      {
        defs,
        chat,
        file,
        ...(opts.images ? { images: { left: MAX_DOCUMENT_IMAGES } } : {}),
        ...(opts.maxTableCells !== undefined
          ? { remainingTableCells: opts.maxTableCells }
          : {}),
      },
      opts.breaks ? "\n" : " ",
      0,
      onHeading,
      onPart,
    );
  const defs = opts.refs ?? collectRefDefs(lines, chat);
  if (file || !defs.size) return parse(defs);
  // What a link uses is known once all is read; then it's read again without the rest.
  const quiet = () => {};
  const blocks = parse(defs, quiet, quiet);
  const used = new Map([...defs].filter(([, def]) => def.used));
  return used.size < defs.size || opts.onHeading || opts.onPart
    ? parse(used)
    : blocks;
}

function parseBlocks(
  lines: readonly string[],
  doc: DocContext,
  separator: string,
  depth: number,
  onHeading?: (line: number, block: number) => void,
  onPart?: OnPart,
): MdBlock[] {
  const { chat } = doc;
  const blocks: MdBlock[] = [];
  let i = 0;
  /** Adds a block that began at line `start` and ends before line `i`. */
  const part = (block: MdBlock, start: number, kind: MdPart) => {
    blocks.push(block);
    onPart?.(block, start + 1, Math.min(i, lines.length), kind);
  };

  while (i < lines.length) {
    const line = lines[i]!;

    if (line.trim() === "") {
      i++;
      continue;
    }

    // Fenced code first: its body is literal, so nothing inside is parsed as Markdown.
    const fence = readFence(line, chat);
    if (fence) {
      const { lang } = fence;
      const indent = indentOf(line);
      const body: string[] = [];
      const start = i++;
      while (i < lines.length && !closesFence(lines[i]!, fence.mark, chat))
        body.push(lines[i++]!);
      i++; // consume the closing fence (or run off the end on an unterminated block)
      const text = dedentCode(body, indent).join("\n");
      part({ kind: "code", lang, text }, start, "Code block");
      continue;
    }

    // A definition names an address for the links that use it and draws nothing itself.
    if (hidesLine(line, doc)) {
      i++;
      continue;
    }

    // A rule must be checked before list items, or "---" reads as a bullet.
    if (RULE.test(line)) {
      blocks.push({ kind: "rule" });
      i++;
      continue;
    }

    const heading = HEADING.exec(line);
    if (heading) {
      onHeading?.(i, blocks.length);
      const spans = parseBounded(heading[2] ?? "", [line], doc);
      const start = i++;
      part(
        { kind: "heading", level: heading[1]!.length, spans },
        start,
        "Heading",
      );
      continue;
    }

    if (QUOTE.test(line)) {
      const body: string[] = [];
      const start = i;
      while (i < lines.length) {
        const q = QUOTE.exec(lines[i]!);
        if (!q) break;
        body.push(q[1] ?? "");
        i++;
      }
      const spans = parseBounded(body.join(separator).trim(), body, doc);
      part({ kind: "quote", spans }, start, "Paragraph");
      continue;
    }

    let item = LIST_ITEM.exec(line);
    if (item) {
      const firstNumber = item[1];
      const ordered = firstNumber !== undefined;
      const items: MdItem[] = [];
      // A switch between bullets and numbers starts a new list.
      while (item && (item[1] !== undefined) === ordered) {
        const start = i++;
        const indent = indentOf(lines[start]!) + ITEM_INDENT;
        const words = item[2]!;
        const nests = depth < MAX_LIST_DEPTH;
        const md: MdItem = { spans: [] };
        // Code can start on the marker's own line.
        let first: string | undefined;
        if (nests && readFence(words, chat)) {
          first = " ".repeat(indent) + words;
          i = start;
        } else {
          const task = TASK.exec(words);
          if (task) md.done = task[1] !== " ";
          const body = [task ? words.slice(task[0].length) : words];
          while (
            i < lines.length &&
            !endsParagraph(lines[i]!, lines[i + 1], doc)
          )
            body.push(lines[i++]!.trim());
          md.spans = parseBounded(
            body.join(separator),
            lines.slice(start, i),
            doc,
          );
          if (md.spans.length) onPart?.(md, start + 1, i, "List item");
        }
        const end = nests ? itemEnd(lines, i, indent, doc, first) : i;
        if (end > i) {
          const inner = lines.slice(i, end);
          if (first !== undefined) inner[0] = first;
          // Its lines are counted from here.
          const above = i;
          md.blocks = parseBlocks(
            dedentItem(inner, chat),
            doc,
            separator,
            depth + 1,
            undefined,
            onPart &&
              ((node, from, to, kind) =>
                onPart(node, above + from, above + to, kind)),
          );
          i = end;
        }
        items.push(md);
        item = i < lines.length ? LIST_ITEM.exec(lines[i]!) : null;
      }
      blocks.push(
        firstNumber === undefined
          ? { kind: "list", ordered: false, items }
          : { kind: "list", ordered: true, start: Number(firstNumber), items },
      );
      continue;
    }

    // Tables come last of the recognised blocks: every other construct wins a line that could be
    // read as either, and a table is the only one that needs to look ahead.
    if (startsTable(line, lines[i + 1])) {
      const start = i;
      const columns = splitRow(line);
      const width = columns.length;
      const header = columns
        .slice(0, doc.remainingTableCells)
        .map((cell) => parseBounded(cell, [line], doc));
      // Widths already match — `startsTable` refused the row otherwise — so the columns line up
      // without padding either side.
      const align = parseAlign(lines[i + 1]!).slice(0, header.length);
      if (doc.remainingTableCells !== undefined)
        doc.remainingTableCells -= header.length;
      let clipped = header.length < width;
      i += 2;
      const rows: MdSpan[][][] = [];
      // The body runs until a blank line or anything that isn't a pipe row — a table that bumps
      // into a heading or a fence ends there rather than swallowing it.
      while (
        i < lines.length &&
        lines[i]!.trim() !== "" &&
        lines[i]!.includes("|")
      ) {
        if (
          !clipped &&
          (doc.remainingTableCells === undefined ||
            doc.remainingTableCells >= width)
        ) {
          rows.push(fitRow(lines[i]!, width, doc));
          if (doc.remainingTableCells !== undefined)
            doc.remainingTableCells -= width;
        } else clipped = true;
        i++;
      }
      blocks.push({
        kind: "table",
        source: lines.slice(start, i).join("\n"),
        align,
        header,
        rows,
        ...(clipped ? { clipped: true } : {}),
      });
      // The delimiter row draws nothing; a body row is its own line, until the table is cut.
      onPart?.(header, start + 1, start + 1, "Table row");
      rows.forEach((row, k) =>
        onPart?.(row, start + 3 + k, start + 3 + k, "Table row"),
      );
      continue;
    }

    // Paragraph: consecutive lines until a blank or the start of another block.
    const start = i;
    const para = [lines[i++]!.trim()];
    while (i < lines.length && !endsParagraph(lines[i]!, lines[i + 1], doc)) {
      para.push(lines[i]!.trim());
      i++;
    }
    const spans = parseBounded(para.join(separator), para, doc);
    part({ kind: "paragraph", spans }, start, "Paragraph");
  }

  return blocks;
}

/** What a run of spans reads as, flattened: the text a heading slug or a length check is made of. */
export function spansText(spans: readonly MdSpan[]): string {
  return spans.map((s) => spanText(s)).join("");
}

function spanText(span: MdSpan): string {
  switch (span.kind) {
    case "text":
    case "code":
      return span.text;
    case "break":
      return "\n";
    case "image":
      return span.alt;
    case "stretch-close":
      return "";
    default:
      return spansText(span.spans);
  }
}

/**
 * The anchor name GitHub gives a heading: lowercase, spaces to `-`, and every character that is not
 * a letter, a digit, `_` or `-` dropped. Bounded: a heading is one source line, already capped.
 */
export function headingSlug(text: string): string {
  return text
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\p{M}_\- ]/gu, "")
    .replace(/ /g, "-");
}

/**
 * One anchor per block, in document order: the slug for a heading, null for any other block. A slug
 * that was already taken gets `-1`, then `-2`, as GitHub does, and a heading that slugs to nothing
 * gets no anchor.
 */
export function headingAnchors(blocks: readonly MdBlock[]): (string | null)[] {
  const taken = new Map<string, number>();
  return blocks.map((block) => {
    if (block.kind !== "heading") return null;
    const slug = headingSlug(spansText(block.spans));
    if (slug === "") return null;
    const seen = taken.get(slug) ?? 0;
    taken.set(slug, seen + 1);
    return seen === 0 ? slug : `${slug}-${seen}`;
  });
}
