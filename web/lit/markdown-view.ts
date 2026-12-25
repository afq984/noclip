import { html, nothing } from "lit";
import { ifDefined } from "lit/directives/if-defined.js";
import "./copy-button.ts";
import { codeParts } from "./code-colours.ts";
import type { MdBlock, MdItem, MdSpan } from "./markdown.ts";
import { externalHref, parseMarkdown, spansText } from "./markdown.ts";

// Parser adapted from Collie (MIT), Copyright (c) 2026 Altan Sarisin.
// The parser is markdown.ts; its license ships in public/COLLIE-LICENSE.
// Agent-provided HTML is always a text value, including within code blocks.
type TextRenderer = (text: string) => unknown;
type RenderOptions = {
  text?: TextRenderer;
  literal?: (text: string) => string;
  containsFileLink?: (span: MdSpan) => boolean;
  /** A paragraph drawn as something else, or undefined for a paragraph as usual. */
  paragraph?: ((spans: readonly MdSpan[]) => unknown) | undefined;
  /** A code span drawn as something else, or undefined for code as usual. */
  code?: ((text: string) => unknown) | undefined;
  /** A part (markdown.ts, `onPart`) that lines can be picked on (line-picking.ts). */
  part?: (node: object) => Pickable | undefined;
};

export type Pickable = {
  /** Its source lines. */
  from: number;
  to: number;
  /** What's read out for its **+**. */
  label: string;
  /** The one of them that Tab reaches. */
  tabbed: boolean;
  /** A link named these lines. */
  selected: boolean;
  /** What stands under it: its comments. */
  after: readonly unknown[];
};

/** What starts a comment on a part, at a desk and by keyboard. */
const plus = (p: Pickable) =>
  html`<span
    class="md-plus"
    data-gutter
    role="button"
    tabindex=${p.tabbed ? 0 : -1}
    aria-label=${p.label}
  ></span>`;

/** A part with what picking it needs around it; itself where nothing is picked. */
function pickable(node: object, content: unknown, opts: RenderOptions) {
  const p = opts.part?.(node);
  if (!p) return content;
  return html`<div
      class=${p.selected ? "md-part md-part--selected" : "md-part"}
      id=${`L${p.from}`}
      data-from=${p.from}
      data-to=${p.to}
    >
      ${plus(p)}${content}
    </div>
    ${p.after}`;
}

export function spans(
  items: readonly MdSpan[],
  opts: RenderOptions = {},
): unknown[] {
  return items.map((s): unknown => {
    switch (s.kind) {
      case "text":
        return opts.text ? opts.text(s.text) : s.text;
      case "break":
        return html`<br />`;
      case "code":
        return (
          opts.code?.(s.text) ??
          html`<code>${opts.literal?.(s.text) ?? s.text}</code>`
        );
      case "bold":
        return html`<strong>${spans(s.spans, opts)}</strong>`;
      case "italic":
        return html`<em>${spans(s.spans, opts)}</em>`;
      case "link": {
        const href = opts.literal?.(s.href) ?? s.href;
        if (href !== s.href) return html`${spans(s.spans, opts)} (${href})`;
        return s.rel || s.spans.some((part) => opts.containsFileLink?.(part))
          ? spans(s.spans, opts)
          : html`<a href=${s.href} target="_blank" rel="noopener noreferrer"
              ><span class="words"
                >${spans(s.spans, { ...opts, code: undefined })}</span
              ></a
            >`;
      }
      case "image": {
        // Nothing is loaded from the web, which would tell it when this is read: a web
        // picture is a link to it. Any other is its words.
        const href = externalHref(s.src),
          alt = opts.literal?.(s.alt) ?? s.alt;
        return href
          ? html`<a href=${href} target="_blank" rel="noopener noreferrer"
              ><span class="words">${alt || href}</span></a
            >`
          : alt;
      }
      case "tint":
      case "stretch":
        return spans(s.spans, opts);
      case "stretch-close":
        return nothing;
    }
  });
}
const item = (it: MdItem, opts: RenderOptions) => {
  const words = html`${
    it.done === undefined
      ? nothing
      : html`<input
          type="checkbox"
          disabled
          .checked=${it.done}
          aria-label=${spansText(it.spans)}
        />`
  }${spans(it.spans, opts)}`;
  return html`<li>
    ${pickable(it, words, opts)}${it.blocks ? markdownBlocks(it.blocks, opts) : nothing}
  </li>`;
};

type Table = Extract<MdBlock, { kind: "table" }>;

function tableRow(
  cells: MdSpan[][],
  header: boolean,
  table: Table,
  opts: RenderOptions,
) {
  const p = opts.part?.(cells);
  const cell = (s: MdSpan[], i: number) => {
    const align = `align-${table.align[i] ?? "left"}`,
      inside = html`${p && !i ? plus(p) : nothing}${spans(s, opts)}`;
    return header
      ? html`<th class=${align}>${inside}</th>`
      : html`<td class=${align}>${inside}</td>`;
  };
  return html`<tr
      class=${ifDefined(p?.selected ? "md-part--selected" : undefined)}
      id=${ifDefined(p && `L${p.from}`)}
      data-from=${ifDefined(p?.from)}
      data-to=${ifDefined(p?.to)}
    >
      ${cells.map(cell)}
    </tr>
    ${
      p?.after.length
        ? html`<tr class="md-after">
            <td colspan=${table.header.length}>${p.after}</td>
          </tr>`
        : nothing
    }`;
}

export function markdown(
  text: string,
  opts?: { breaks?: boolean; images?: boolean },
) {
  return markdownBlocks(parseMarkdown(text, opts));
}

export function markdownBlocks(
  blocks: readonly MdBlock[],
  opts: RenderOptions & { anchors?: (string | null)[] } = {},
): unknown[] {
  // Anchors go by a block's place in the document, which an item's own blocks have none of.
  const { anchors, ...inner } = opts;
  return blocks.map((b, i) => {
    switch (b.kind) {
      case "paragraph":
        return pickable(
          b,
          opts.paragraph?.(b.spans) ?? html`<p>${spans(b.spans, opts)}</p>`,
          opts,
        );
      case "heading":
        return pickable(
          b,
          html`<div
            id=${ifDefined(anchors?.[i] ?? undefined)}
            role="heading"
            aria-level=${b.level}
            class="md-heading"
          >
            ${spans(b.spans, opts)}
          </div>`,
          opts,
        );
      case "code": {
        const text = opts.literal?.(b.text) ?? b.text;
        const lang = opts.literal?.(b.lang) ?? b.lang;
        return pickable(
          b,
          html`<div class="code-wrap">
            <div class="code-caption">
              <span>${lang || "Code"}</span
              ><hub-copy
                .text=${text}
                within=".code-wrap"
                look="tiny"
              ></hub-copy>
            </div>
            <pre><code>${codeParts(text, lang).map((part) =>
              part.kind
                ? html`<span class=${`code-${part.kind}`}>${part.text}</span>`
                : part.text,
            )}</code></pre>
          </div>`,
          opts,
        );
      }
      case "quote":
        return pickable(
          b,
          html`<blockquote>${spans(b.spans, opts)}</blockquote>`,
          opts,
        );
      case "rule":
        return html`<hr />`;
      case "list":
        return b.ordered
          ? // The class says how many digits the longest number has, for a list that must
            // keep its numbers inside (the plan's card).
            html`<ol
              class=${`digits-${String(b.start + b.items.length - 1).length}`}
              start=${b.start === 1 ? nothing : b.start}
            >
              ${b.items.map((s) => item(s, inner))}
            </ol>`
          : html`<ul>
              ${b.items.map((s) => item(s, inner))}
            </ul>`;
      case "table":
        return html`<div class="table-wrap">
          <table>
            <thead>
              ${tableRow(b.header, true, b, opts)}
            </thead>
            <tbody>
              ${b.rows.map((row) => tableRow(row, false, b, opts))}
            </tbody>
          </table>
        </div>`;
    }
  });
}
