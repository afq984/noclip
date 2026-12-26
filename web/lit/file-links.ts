import type { FilePosition } from "../shared/chat.ts";

export interface FileOccurrence {
  start: number;
  end: number;
  label: string;
  target: string;
}

const scheme = /^[a-z][a-z0-9+.-]*:/i;
const nonFileScheme = /^(?:https?|mailto|data|javascript|vbscript):/i;
const suffix = /:([0-9]+)(?::([0-9]+))?$/;
const hashLine = /^L([0-9]+)(?:-L([0-9]+))?$/;

function isFile(target: string) {
  if (
    !target ||
    /^(?:#|\/\/|\\|\/\\)/.test(target) ||
    nonFileScheme.test(target)
  )
    return false;
  if (/^file:/i.test(target)) return true;
  if (!scheme.test(target)) return true;
  const path = target.split(/[?#]/, 1)[0]!;
  const position = suffix.exec(path);
  return !!position && !scheme.test(path.slice(0, position.index));
}

function number(raw: string) {
  const n = Number(raw);
  if (n < 1 || n > 0x7fffffff) throw new Error("Invalid line or column");
  return n;
}

function unescapeTarget(s: string) {
  const text = decodeURIComponent(s);
  if (/[\u0000-\u001f\u007f-\u009f]/.test(text))
    throw new Error("Control character in file link");
  return text;
}

// Whether the written destination can have a record. The coordinator's record
// supplies the actual absolute path and position to the viewer.
export function parseFileTarget(
  target: string,
): { path: string; position: FilePosition } | undefined {
  try {
    if (!isFile(target) || target.includes("?")) return undefined;
    const hash = target.indexOf("#");
    let path = hash < 0 ? target : target.slice(0, hash);
    const position: FilePosition = {};
    if (/^file:/i.test(path)) {
      path = path.slice(5);
      if (!path.startsWith("/")) return undefined;
      if (path.startsWith("//")) {
        const slash = path.indexOf("/", 2);
        if (slash < 0 || !/^(?:localhost)?$/i.test(path.slice(2, slash)))
          return undefined;
        path = path.slice(slash);
      }
    }
    if (hash < 0) {
      const match = suffix.exec(path);
      if (match) {
        position.line = number(match[1]!);
        if (match[2]) position.column = number(match[2]);
        path = path.slice(0, match.index);
      }
    } else {
      const fragment = target.slice(hash + 1);
      const match = hashLine.exec(fragment);
      if (match) {
        position.line = number(match[1]!);
        if (match[2]) {
          position.endLine = number(match[2]);
          if (position.endLine < position.line) return undefined;
        }
      } else {
        position.heading = unescapeTarget(fragment);
        if (!position.heading) return undefined;
      }
    }
    return path ? { path: unescapeTarget(path), position } : undefined;
  } catch {
    return undefined;
  }
}

const space = (ch: string) => /\s/.test(ch);
const punctuation = (ch: string) => /[!-/:-@[-`{-~]/.test(ch);

function unquote(text: string[]) {
  return text.join("").replace(/\\([!-/:-@[-`{-~])/g, "$1");
}
function refKey(label: string) {
  // Go lowercases one Unicode scalar at a time. JavaScript otherwise applies
  // context-sensitive sigma rules and expands capital I with dot.
  return Array.from(label.trim().replace(/\s+/g, " "), (ch) =>
    ch === "İ" ? "i" : ch.toLowerCase(),
  ).join("");
}

function skipSpace(text: string[], from: number) {
  let i = from;
  while (i < text.length && i - from < 20 && space(text[i]!)) i++;
  return i;
}

function labelEnd(text: string[], start: number, limit: number) {
  let image = false;
  for (let i = start + 1; i < text.length && i - start <= limit + 1; i++) {
    switch (text[i]) {
      case "\\":
        if (i + 1 < text.length && punctuation(text[i + 1]!)) i++;
        break;
      case "[":
        if (text[i - 1] !== "!" || image) return -1;
        image = true;
        break;
      case "]":
        if (!image) return i;
        image = false;
        break;
    }
  }
  return -1;
}

function destination(
  text: string[],
  start: number,
  inline: boolean,
): [string, number] | undefined {
  if (start >= text.length) return undefined;
  if (text[start] === "<") {
    for (let i = start + 1; i < text.length && i - start <= 501; i++) {
      if (text[i] === "<" || text[i] === "\n") return undefined;
      if (text[i] === ">") return [unquote(text.slice(start + 1, i)), i + 1];
    }
    return undefined;
  }
  let balanced = true;
  let i = start;
  for (; i < text.length && i - start <= 500 && !space(text[i]!); i++) {
    switch (text[i]) {
      case "\\":
        if (i + 1 < text.length && punctuation(text[i + 1]!)) i++;
        break;
      case "(":
        if (!balanced) return undefined;
        balanced = false;
        break;
      case ")":
        if (balanced)
          return inline ? [unquote(text.slice(start, i)), i] : undefined;
        balanced = true;
        break;
    }
  }
  if (balanced && i > start && i - start <= 500)
    return [unquote(text.slice(start, i)), i];
  return undefined;
}

function finish(text: string[], next: number, closer?: string) {
  let i = skipSpace(text, next);
  const quote = text[i];
  if (i > next && (quote === "'" || quote === '"' || quote === "(")) {
    const end = quote === "(" ? ")" : quote;
    const start = ++i;
    while (
      i < text.length &&
      i - start <= 300 &&
      text[i] !== end &&
      text[i] !== "\n"
    )
      i++;
    if (text[i] !== end) return -1;
    i = skipSpace(text, i + 1);
  }
  if (closer === undefined && i === text.length) return i;
  return i < text.length && text[i] === closer ? i + 1 : -1;
}

function definition(line: string[]): [string, string] | undefined {
  let i = 0;
  while (i < 3 && line[i] === " ") i++;
  if (line[i] !== "[" || line[i + 1] === "^") return undefined;
  const end = labelEnd(line, i, 200);
  if (
    end < 0 ||
    end + 2 >= line.length ||
    line[end + 1] !== ":" ||
    !space(line[end + 2]!)
  )
    return undefined;
  const dest = destination(line, skipSpace(line, end + 2), false);
  if (!dest || finish(line, dest[1]) !== line.length) return undefined;
  const key = refKey(unquote(line.slice(i + 1, end)));
  return key ? [key, dest[0]] : undefined;
}

/** The first definition of each label, and whether a link has used it. */
type FileDefs = Map<string, { target: string; used: boolean }>;

function useTarget(
  text: string[],
  next: number,
  label: string[],
  defs: FileDefs,
): [string, number] | undefined {
  if (text[next] === "(") {
    const dest = destination(text, skipSpace(text, next + 1), true);
    if (!dest) return undefined;
    const end = finish(text, dest[1], ")");
    return end < 0 ? undefined : [dest[0], end];
  }
  if (text[next] === "[") {
    const end = labelEnd(text, next, 200);
    if (end < 0) return undefined;
    const key =
      refKey(unquote(text.slice(next + 1, end))) || refKey(unquote(label));
    const def = defs.get(key);
    if (!def) return undefined;
    def.used = true;
    return [def.target, end + 1];
  }
  const def =
    label.length <= 200 ? defs.get(refKey(unquote(label))) : undefined;
  if (!def) return undefined;
  def.used = true;
  return [def.target, next];
}

export function codeEnds(text: ArrayLike<string>) {
  const ends = new Map<number, number>();
  const byWidth = new Map<number, number>();
  for (let i = text.length - 1; i >= 0;) {
    if (text[i] !== "`") {
      i--;
      continue;
    }
    const end = i + 1;
    while (i >= 0 && text[i] === "`") i--;
    const width = end - i - 1;
    const closeEnd = byWidth.get(width);
    if (closeEnd !== undefined) ends.set(i + 1, closeEnd);
    byWidth.set(width, end);
  }
  return ends;
}

function scanLinks(
  text: string[],
  base: number,
  defs: FileDefs,
  found: FileOccurrence[],
) {
  const code = codeEnds(text);
  for (let i = 0; i < text.length;) {
    const start = i;
    const ch = text[i];
    if (ch === "\\" && i + 1 < text.length && punctuation(text[i + 1]!)) {
      i += 2;
      continue;
    }
    if (ch === "`") {
      const end = code.get(i);
      if (end !== undefined) i = end;
      else while (text[i] === "`") i++;
      continue;
    }
    if (ch === "<") {
      let end = i + 1;
      while (
        end < text.length &&
        end - i <= 501 &&
        text[end] !== ">" &&
        text[end] !== "<" &&
        !space(text[end]!)
      )
        end++;
      if (text[end] === ">") {
        const target = text.slice(i + 1, end).join("");
        if (/^file:\/\//i.test(target)) {
          found.push({
            start: base + i,
            end: base + end + 1,
            label: target,
            target,
          });
          i = end + 1;
          continue;
        }
      }
    }
    if (ch === "!" && text[i + 1] === "[") i++;
    if (text[i] === "[") {
      const end = labelEnd(text, i, 500);
      if (end >= 0) {
        const label = text.slice(i + 1, end);
        const dest = useTarget(text, end + 1, label, defs);
        if (dest) {
          const [target, next] = dest;
          if (isFile(target))
            found.push({
              start: base + start,
              end: base + next,
              label: label.join(""),
              target,
            });
          if (i === start && label.includes("["))
            scanLinks(label, base + i + 1, defs, found);
          i = next;
          continue;
        }
      }
    }
    i = start + 1;
  }
}

export function readFileFence(line: string) {
  const indent = line.search(/[^ \t]/);
  const char = line[indent];
  let edge = indent;
  if (char === "`" || char === "~") while (line[edge] === char) edge++;
  if (edge - indent < 3) return undefined;
  const mark = line.slice(indent, edge);
  const rest = line.slice(edge);
  if (char === "`" && rest.includes("`")) return undefined;
  return { mark, rest, lang: rest.trim().split(/\s+/, 1)[0] ?? "" };
}

export function closesFileFence(
  fence: string,
  next: ReturnType<typeof readFileFence>,
) {
  return next?.mark.startsWith(fence) && !next.rest.trim();
}

export async function fileOccurrenceDigest({
  start,
  end,
  target,
}: FileOccurrence) {
  const bytes = new TextEncoder().encode(`${start}:${end}:${target}`);
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
}

// Keep this bounded scanner in step with internal/filelink/markdown.go. Code
// points (not UTF-16 offsets) make the two implementations agree on boundaries.
export function scanFileMarkdown(source: string) {
  let start = 0;
  let fence: string | undefined;
  const defs: FileDefs = new Map();
  const definitions: {
    start: number;
    end: number;
    key: string;
    target: string;
  }[] = [];
  const lines = source.split("\n").map((line) => {
    const text = Array.from(line);
    const entry = { text, start, skip: true };
    start += text.length + 1;
    const next = readFileFence(line);
    if (fence) {
      if (closesFileFence(fence, next)) fence = undefined;
    } else if (next) {
      fence = next.mark;
    } else if (line.length <= 2000 && line.trim()) {
      const def = definition(text);
      if (def) {
        if (defs.size < 1000 && !defs.has(def[0]))
          defs.set(def[0], { target: def[1], used: false });
        if (isFile(def[1]))
          definitions.push({
            key: def[0],
            target: def[1],
            start: entry.start,
            end: entry.start + text.length,
          });
      } else entry.skip = false;
    }
    return entry;
  });
  const found: FileOccurrence[] = [];
  const full = Array.from(source);
  for (let i = 0; i < lines.length;) {
    if (lines[i]!.skip) {
      i++;
      continue;
    }
    const start = lines[i]!.start;
    while (i < lines.length && !lines[i]!.skip) i++;
    const last = lines[i - 1]!;
    scanLinks(
      full.slice(start, last.start + last.text.length),
      start,
      defs,
      found,
    );
  }
  return {
    links: found,
    // Those that links use. Any other is text, such as "[FAIL]: TestFoo".
    definitions: definitions.filter(({ key, target }) => {
      const def = defs.get(key);
      return def?.used && def.target === target;
    }),
  };
}
