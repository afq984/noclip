import { quoteLines } from "./own-words.ts";

// Text of the conversation quoted into the message field (tasks/conversation-comments.md).

/** A selection's text as quoted lines: what Copy gives, without trailing spaces, several blank
 * lines as one and none at either end. Empty for blank text. */
export function asQuote(text: string) {
  const lines = text.split("\n").map((line) => line.trimEnd());
  const kept = lines.filter((line, i) => line || lines[i - 1]);
  if (kept.at(-1) === "") kept.pop();
  return kept.map((line) => (line ? `> ${line}` : ">")).join("\n");
}

/** How `quote` goes into a field that holds `value` with the cursor at `cursor`: what's between
 * `from` and `to` gives way to `insert`, and the cursor goes to `caret`, the line under the
 * quote. */
export function putQuote(value: string, cursor: number, quote: string) {
  const lines = value.split("\n"),
    quoted = quoteLines(lines);
  let at = cursor,
    line = 0,
    start = 0;
  while (at > start + lines[line]!.length) start += lines[line++]!.length + 1;
  // A quote isn't broken up: this one goes after it. Before its first character is before it.
  if (quoted[line] && (at > start || quoted[line - 1])) {
    at = start + lines[line]!.length;
    while (quoted[++line]) at += lines[line]!.length + 1;
  }
  const before = value.slice(0, at).trimEnd();
  let rest = value.slice(at);
  // Blank lines go, and the spaces where a line is parted; a whole line keeps its indentation.
  if (at && value[at - 1] !== "\n") rest = rest.replace(/^[ \t]+/, "");
  rest = rest.replace(/^(?:[ \t]*\n)+/, "");
  if (!rest.trim()) rest = "";
  const head = before ? "\n\n" : "";
  return {
    from: before.length,
    to: value.length - rest.length,
    insert: `${head}${quote}\n${rest ? "\n\n" : ""}`,
    caret: before.length + head.length + quote.length + 1,
  };
}
