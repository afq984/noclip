import { html } from "lit";

/** What the user typed, with the text between single backticks, on one line. */
export type OwnPart = { code: boolean; text: string };

const FENCE = /^\s*```/;
// A lone pair: no other backtick touches either, and there is something to see between them.
const CODE = /(?<!`)`(?!`)(\s*[^\s`][^`]*)`(?!`)/g;

export function ownParts(text: string): OwnPart[] {
  const parts: OwnPart[] = [];
  const say = (words: string) => {
    const last = parts.at(-1);
    if (last && !last.code) last.text += words;
    else if (words) parts.push({ code: false, text: words });
  };
  let fenced = false;
  for (const [i, line] of text.split("\n").entries()) {
    if (i) say("\n");
    const fence = FENCE.test(line);
    if (fence) fenced = !fenced;
    if (fence || fenced) {
      say(line);
      continue;
    }
    let last = 0;
    for (const m of line.matchAll(CODE)) {
      say(line.slice(last, m.index));
      parts.push({ code: true, text: m[1]! });
      last = m.index + m[0].length;
    }
    say(line.slice(last));
  }
  return parts;
}

// The backticks stay in the text with no width: what's copied is what was typed.
const tick = html`<span class="tick" aria-hidden="true">\`</span>`;

/** The user's own message. Nothing but code is read into it. */
export const ownWords = (text: string) =>
  html`<span class="message-text"
    >${ownParts(text).map((part) =>
      part.code ? html`<code>${tick}${part.text}${tick}</code>` : part.text,
    )}</span
  >`;
