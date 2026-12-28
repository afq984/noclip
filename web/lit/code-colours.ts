/** Comments, strings and keywords in a code block or a file: enough to find one's way, with no
 * library. */

type Kind = "comment" | "string" | "keyword";
export type CodePart = { kind?: Kind; text: string };

const words = (list: string) =>
  `(?<![\\w$.-])(?:${list.replaceAll(" ", "|")})(?![\\w$-])`;
const quoted = String.raw`"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'`;
const rule = (comment: string, string: string, keyword: string, flags = "g") =>
  new RegExp(`(${comment})|(${string})|(${keyword})`, flags);

// A "//" in an address isn't a comment, nor is a "#" inside a word. A "/*" after a backslash is
// part of a pattern.
const slashes = String.raw`(?<!:)\/\/.*|(?<!\\)\/\*[\s\S]*?(?:\*\/|$)`;
// A string that may run over lines and isn't closed goes to the end: looking for its end again
// from each quote after it would take very long in a big file.
const hash = String.raw`(?<!\S)#.*`;

const rules: [RegExp, RegExp][] = [
  [
    /^(?:[cm]?[jt]sx?|javascript|typescript|go|golang|java|kotlin|kt|swift|php|c|h|cpp|cs)$/,
    rule(
      slashes,
      quoted + "|`(?:\\\\[\\s\\S]|[^`\\\\])*(?:`|$)",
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
      String.raw`"(?:\\[\s\S]|[^"\\])*(?:"|$)|'(?:\\.|[^'\\\n])'`,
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
      String.raw`(?<!\\)(?:"(?:\\[\s\S]|[^"\\])*(?:"|$)|'[^']*')`,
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

/** A file's lines in parts, by their index: only those with something to colour. The file's name
 * says its language. A comment or a string is followed from line to line. */
export function codeLines(
  lines: readonly string[],
  name: string,
): (CodePart[] | undefined)[] {
  const rule = ruleFor(name.slice(name.lastIndexOf(".") + 1));
  const found: (CodePart[] | undefined)[] = [];
  if (!rule) return found;
  const text = lines
    .map((line) => (line.length > MAX_COLOURED_LINE ? "" : line))
    .join("\n");
  let at = 0,
    parts: CodePart[] = [],
    coloured = false;
  const end = () => {
    if (coloured) found[at] = parts;
    at++;
    parts = [];
    coloured = false;
  };
  for (const { kind, text: run } of split(text, rule))
    run.split("\n").forEach((piece, i) => {
      if (i) end();
      if (!piece) return;
      parts.push(kind ? { kind, text: piece } : { text: piece });
      coloured ||= !!kind;
    });
  end();
  return found;
}
