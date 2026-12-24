/** Comments, strings and keywords in a code block: enough to find one's way, with no library. */

type Kind = "comment" | "string" | "keyword";
export type CodePart = { kind?: Kind; text: string };

const words = (list: string) =>
  `(?<![\\w$.-])(?:${list.replaceAll(" ", "|")})(?![\\w$-])`;
const quoted = String.raw`"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'`;
const rule = (comment: string, string: string, keyword: string, flags = "g") =>
  new RegExp(`(${comment})|(${string})|(${keyword})`, flags);

// A "//" in an address isn't a comment, nor is a "#" inside a word.
const slashes = String.raw`(?<!:)\/\/.*|\/\*[\s\S]*?(?:\*\/|$)`;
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
      String.raw`"(?:\\[\s\S]|[^"\\])*"|'(?:\\.|[^'\\\n])'`,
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
      String.raw`"(?:\\[\s\S]|[^"\\])*"|'[^']*'`,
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

export function codeParts(text: string, lang: string): CodePart[] {
  const known = rules.find(([names]) => names.test(lang.toLowerCase()));
  if (!known || text.length > MAX_COLOURED) return [{ text }];
  const parts: CodePart[] = [];
  let last = 0;
  for (const m of text.matchAll(known[1])) {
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
