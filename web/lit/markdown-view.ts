import { html, nothing } from "lit";
import type { MdSpan } from "./markdown.ts";
import { parseMarkdown } from "./markdown.ts";

// Parser adapted from Collie (MIT), Copyright (c) 2026 Altan Sarisin.
// The parser is markdown.ts; its license ships in public/COLLIE-LICENSE.
// Agent-provided HTML is always a text value, including within code blocks.
export function spans(items: readonly MdSpan[]): unknown[] {
  return items.map((s): unknown => {
    switch (s.kind) {
      case "text":
        return s.text;
      case "break":
        return html`<br />`;
      case "code":
        return html`<code>${s.text}</code>`;
      case "bold":
        return html`<strong>${spans(s.spans)}</strong>`;
      case "italic":
        return html`<em>${spans(s.spans)}</em>`;
      case "link":
        return s.rel
          ? spans(s.spans)
          : html`<a href=${s.href} target="_blank" rel="noopener noreferrer"
              >${spans(s.spans)}</a
            >`;
      case "image":
        return html`<span class="image-stub">Image · ${s.alt}</span>`;
      case "tint":
      case "stretch":
        return spans(s.spans);
      case "stretch-close":
        return nothing;
    }
  });
}
export function markdown(text: string, opts?: { breaks?: boolean }) {
  return parseMarkdown(text, opts).map((b) => {
    switch (b.kind) {
      case "paragraph":
        return html`<p>${spans(b.spans)}</p>`;
      case "heading":
        return html`<div
          role="heading"
          aria-level=${b.level}
          class="md-heading"
        >
          ${spans(b.spans)}
        </div>`;
      case "code":
        return html`<div class="code-wrap">
          <div class="code-caption">
            <span>${b.lang || "Code"}</span
            ><button
              class="tiny"
              @click=${() => navigator.clipboard?.writeText(b.text)}
            >
              Copy
            </button>
          </div>
          <pre><code>${b.text}</code></pre>
        </div>`;
      case "quote":
        return html`<blockquote>${spans(b.spans)}</blockquote>`;
      case "rule":
        return html`<hr />`;
      case "list":
        return b.ordered
          ? html`<ol start=${b.start === 1 ? nothing : b.start}>
              ${b.items.map((s) => html`<li>${spans(s)}</li>`)}
            </ol>`
          : html`<ul>
              ${b.items.map((s) => html`<li>${spans(s)}</li>`)}
            </ul>`;
      case "table":
        return html`<div class="table-wrap">
          <table>
            <thead>
              <tr>
                ${b.header.map((s, i) => html`<th class=${`align-${b.align[i] ?? "left"}`}>${spans(s)}</th>`)}
              </tr>
            </thead>
            <tbody>
              ${b.rows.map(
                (row) =>
                  html`<tr>
                    ${row.map((s, i) => html`<td class=${`align-${b.align[i] ?? "left"}`}>${spans(s)}</td>`)}
                  </tr>`,
              )}
            </tbody>
          </table>
        </div>`;
    }
  });
}
