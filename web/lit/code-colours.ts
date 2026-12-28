/** Comments, strings and keywords in a code block or a file: enough to find one's way, with no
 * library. */

type Kind = "comment" | "string" | "keyword";
export type CodePart = { kind?: Kind; text: string };

const words = (list: string) =>
  `(?<![\\w$.-])(?:${list.replaceAll(" ", "|")})(?![\\w$-])`;
// A quote after a backslash opens nothing: tried from each escaped one, a line that closes none
// would take very long.
const quoted = String.raw`(?<!\\)(?:"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*')`;
const rule = (comment: string, string: string, keyword: string, flags = "g") =>
  new RegExp(`(${comment})|(${string})|(${keyword})`, flags);

// A "//" in an address isn't a comment, nor is a "#" inside a word. A "/*" after a backslash is
// part of a pattern.
const slashes = String.raw`(?<!:)\/\/.*|(?<!\\)\/\*[\s\S]*?(?:\*\/|$)`;
// A string that may run over lines and isn't closed goes to the end, also past a last "\":
// looking for its end again from each quote after it would take very long in a big file.
const hash = String.raw`(?<!\S)#.*`;

const rules: [RegExp, RegExp][] = [
  [
    /^(?:[cm]?[jt]sx?|javascript|typescript|go|golang|java|kotlin|kt|swift|php|c|h|cpp|cs)$/,
    rule(
      slashes,
      quoted + "|`(?:\\\\[\\s\\S]|[^`\\\\])*(?:`|\\\\?$)",
      words(
        "abstract as async await break case catch chan class const continue debugger declare default defer delete do else enum export extends false final finally for from fun func function go goto guard if implements import in instanceof interface let map namespace new nil null of override package private protected public range readonly return satisfies select static struct super switch this throw true try type typeof undefined val var void while yield",
      ),
    ),
  ],
  [
    // An apostrophe also marks a lifetime here, so only a single character is one's string.
    /^(?:rs|rust)$/,
    rule(
      slashes,
      String.raw`"(?:\\[\s\S]|[^"\\])*(?:"|\\?$)|'(?:\\.|[^'\\\n])'`,
      words(
        "as async await break const continue crate dyn else enum false fn for if impl in let loop match mod move mut pub ref return self static struct super trait true type unsafe use where while",
      ),
    ),
  ],
  [
    /^(?:py|python|rb|ruby)$/,
    rule(
      hash,
      `"""[\\s\\S]*?(?:"""|$)|${quoted}`,
      words(
        "and as assert async await begin break class continue def del do elif else elsif end ensure except False finally for from global if import in is lambda module nil None nonlocal not or pass raise require rescue return self then True try unless until while with yield",
      ),
    ),
  ],
  [
    /^(?:sh|bash|zsh|fish|shell|console)$/,
    rule(
      hash,
      // A quote after a backslash opens nothing.
      String.raw`(?<!\\)(?:"(?:\\[\s\S]|[^"\\])*(?:"|\\?$)|'[^']*')`,
      words(
        "case do done elif else esac export fi for function if in local return set then until while",
      ),
    ),
  ],
  [
    /^(?:json[5c]?|ya?ml|toml|ini|dockerfile|make|makefile|nix)$/,
    rule(`${hash}|(?<!\\S)//.*`, quoted, words("true false null")),
  ],
  [
    /^(?:sql|postgres|postgresql|sqlite)$/,
    rule(
      String.raw`--.*|\/\*[\s\S]*?(?:\*\/|$)`,
      String.raw`'[^']*'|"[^"\n]*"`,
      `(?<!\\w)(?:${"add all alter and as asc begin between by case commit create cross default delete desc distinct drop else end exists for from full group having in index inner insert into is join key left like limit not null offset on or order outer primary references returning right rollback select set table then union unique update using values view when where with".replaceAll(" ", "|")})(?!\\w)`,
      "gi",
    ),
  ],
];

// Longer code is mostly output or a whole file, and isn't worth its many elements.
const MAX_COLOURED = 20_000;
/** A longer line of a file is minified code or data: it stays plain. */
const MAX_COLOURED_LINE = 2_000;

const ruleFor = (lang: string) =>
  rules.find(([names]) => names.test(lang.toLowerCase()))?.[1];

function split(text: string, rule: RegExp): CodePart[] {
  const parts: CodePart[] = [];
  let last = 0;
  for (const m of text.matchAll(rule)) {
    if (!m[0]) continue;
    if (m.index > last) parts.push({ text: text.slice(last, m.index) });
    parts.push({
      kind: m[1] ? "comment" : m[2] ? "string" : "keyword",
      text: m[0],
    });
    last = m.index + m[0].length;
  }
  if (last < text.length) parts.push({ text: text.slice(last) });
  return parts;
}

export function codeParts(text: string, lang: string): CodePart[] {
  const rule = ruleFor(lang);
  return rule && text.length <= MAX_COLOURED ? split(text, rule) : [{ text }];
}

/** Whether a part that a text ends with was still open there. */
function open(text: string) {
  if (text.startsWith("/*")) return !text.endsWith("*/");
  if (!/^["'`]/.test(text)) return false;
  const quote = text.startsWith('"""') ? '"""' : text[0]!;
  if (text.length < 2 * quote.length || !text.endsWith(quote)) return true;
  // A quote after an odd number of "\" is one of the string's own.
  let before = text.length - quote.length;
  while (text[before - 1] === "\\") before--;
  return (text.length - quote.length - before) % 2 === 1;
}

/** A file's lines in parts, by their index: only those with something to colour. The file's name
 * says its language. A comment or a string is followed from line to line. Of a piece of a file,
 * `piece`, one still open at its end stays plain: it may as well be the end of one that began
 * above the piece. */
export function codeLines(
  lines: readonly string[],
  name: string,
  piece = false,
): (CodePart[] | undefined)[] {
  const rule = ruleFor(name.slice(name.lastIndexOf(".") + 1));
  const found: (CodePart[] | undefined)[] = [];
  if (!rule) return found;
  // A long line is read with the rest, for what it opens and closes, and left plain.
  const text = lines.join("\n");
  let at = 0,
    parts: CodePart[] = [],
    coloured = false;
  const end = () => {
    if (coloured && lines[at]!.length <= MAX_COLOURED_LINE) found[at] = parts;
    at++;
    parts = [];
    coloured = false;
  };
  const runs = split(text, rule);
  const last = runs.at(-1);
  if (piece && last?.kind && open(last.text)) delete last.kind;
  for (const { kind, text: run } of runs)
    run.split("\n").forEach((line, i) => {
      if (i) end();
      if (!line) return;
      parts.push(kind ? { kind, text: line } : { text: line });
      coloured ||= !!kind;
    });
  end();
  return found;
}

/** The languages whose comments can run from "/*" over lines. */
const blocks = /\.(?:[cm]?[jt]sx?|go|java|kt|swift|php|c|h|cpp|cs|rs|sql)$/i;

/** How many lines at the top of a piece of a file are the end of a comment that began above it,
 * as far as they tell: each begins with the "*" of one, or a "*\/" comes with no "/*" before. */
function begun(lines: readonly string[]) {
  let starred = 0;
  while (/^\s*\*(?:\s|\/|$)/.test(lines[starred] ?? "")) starred++;
  const end = lines.findIndex((line) => line.includes("*/"));
  if (end < 0) return starred;
  const before = [
    ...lines.slice(0, end),
    lines[end]!.slice(0, lines[end]!.indexOf("*/")),
  ];
  return before.some((line) => line.includes("/*"))
    ? starred
    : Math.max(starred, end + 1);
}

/** A hunk's lines in parts, as `codeLines`: the lines as they were and as they are now are each
 * followed by themselves. `mark` is a line's "-", "+" or " ", or "\\" where it's none of the
 * file's. */
export function hunkLines(
  rows: readonly { mark: string; text: string }[],
  name: string,
): (CodePart[] | undefined)[] {
  const found: (CodePart[] | undefined)[] = rows.map(() => undefined);
  // A tool's patch can hold two lines in one entry: the lines read would no longer be the rows'.
  if (rows.some(({ text }) => text.includes("\n"))) return found;
  // The old side first: an unchanged line stands as the new file has it.
  for (const other of ["+", "-"]) {
    const at = rows.flatMap(({ mark }, i) =>
      mark === other || mark === "\\" ? [] : [i],
    );
    const lines = at.map((i) => rows[i]!.text),
      plain = blocks.test(name) ? begun(lines) : 0;
    const parts = codeLines(lines.slice(plain), name, true);
    at.forEach((i, n) => (found[i] = parts[n - plain]));
  }
  return found;
}
