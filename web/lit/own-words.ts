import { html } from "lit";

/** What the user typed, with the text between single backticks, on one line. */
export type OwnPart = { code: boolean; text: string };

const FENCE = /^\s*```/;
// A lone pair: no other backtick touches either, and there is something to see between them.
const CODE = /(?<!`)`(?!`)(\s*[^\s`][^`]*)`(?!`)/g;
// As email and Markdown quote: `> ` before a line, or `>` alone. `>file` is no quote.
const QUOTE = /^>(?: |$)/;
const blank = (line: string) => !line.trim();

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

/** Which lines are quoted ones: not those between ``` lines. */
export function quoteLines(lines: readonly string[]) {
  let fenced = false;
  return lines.map((line) => {
    if (FENCE.test(line)) fenced = !fenced;
    return !fenced && QUOTE.test(line);
  });
}

/** Quoted lines, the words between them, and a blank line that isn't drawn. */
export type OwnBlock = { quote: boolean; text: string } | "gap";

/** A text with quotes in its blocks, or undefined for one without. One blank line next to a
 * quote isn't drawn, as the space between them stands for it. */
export function ownBlocks(text: string): OwnBlock[] | undefined {
  const lines = text.split("\n"),
    quoted = quoteLines(lines);
  if (!quoted.includes(true)) return;
  const blocks: OwnBlock[] = [];
  for (let from = 0, to = 0; from < lines.length; from = to) {
    const quote = quoted[from]!;
    while (to < lines.length && quoted[to] === quote) to++;
    const some = lines.slice(from, to);
    let after = false;
    if (!quote) {
      // What's here is between quotes, or a quote and an end.
      if (from && blank(some[0]!)) {
        some.shift();
        blocks.push("gap");
      }
      // Blank lines alone between two quotes are one run: only one of it goes.
      if (
        to < lines.length &&
        blank(some.at(-1) ?? "x") &&
        (blocks.at(-1) !== "gap" || !some.every(blank))
      ) {
        some.pop();
        after = true;
      }
    }
    // An empty last line shows only with a line break after it.
    if (some.length)
      blocks.push({
        quote,
        text: some.join("\n") + (some.at(-1) === "" ? "\n" : ""),
      });
    if (after) blocks.push("gap");
  }
  return blocks;
}

// The backticks, and the marks of a quote, stay in the text with no width: what's copied is
// what was typed.
const tick = html`<span class="tick" aria-hidden="true">\`</span>`;
const words = (text: string) =>
  ownParts(text).map((part) =>
    part.code ? html`<code>${tick}${part.text}${tick}</code>` : part.text,
  );
const quoteLine = (line: string, i: number) => {
  const mark = QUOTE.exec(line)![0];
  return html`${i ? "\n" : ""}<span class="tick" aria-hidden="true"
      >${mark}</span
    >${words(line.slice(mark.length))}`;
};
const block = (b: OwnBlock) =>
  b === "gap"
    ? html`<span class="own-gap"><br /></span>`
    : b.quote
      ? html`<span class="own-quote"
          >${b.text.split("\n").map(quoteLine)}</span
        >`
      : html`<span class="own-said">${words(b.text)}</span>`;

/** The user's own message. Nothing but code and quoted lines is read into it. */
export const ownWords = (text: string) =>
  html`<span class="message-text"
    >${ownBlocks(text)?.map(block) ?? words(text)}</span
  >`;
