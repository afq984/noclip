import type { Agent, LineComment } from "../shared/protocol.ts";
import { attachmentName, displayText } from "../shared/files.ts";
import { boxMachine, isBoxTarget } from "../shared/box-address.ts";
import { boxText } from "./box-send.ts";
import { boxOf } from "./boxes.ts";
import { goesAlone } from "./commands.ts";
import { identity, type HubStore } from "./model.ts";
import { subagentOf } from "./subagent.ts";

// The user's comments on lines of files, until a message takes them (api.md, "Comments on
// lines"). Nothing here knows the file view: Changes is to use the same comments.

/** A comment as it's kept: what goes on the wire, and what finds its lines again. */
export type Comment = LineComment & {
  id: string;
  /** A hash of every line of the range: `lines` holds only the first of them. */
  hash: number;
  /** A hash of the whole file as it was. In that same file the comment stands at its numbers. */
  of: number;
  /** Its field is open. */
  open?: true;
  /** Of a change's comment: the change's title, to head it as it's opened again. */
  title?: string;
};

/** How much of a range is quoted: in lines, and in characters of one of them. */
export const quoted = { lines: 10, chars: 500 };

/** FNV-1a: enough to tell whether lines are still the same ones. */
export function hashLines(lines: readonly string[]) {
  let hash = 0x811c9dc5;
  for (const line of lines) {
    for (let i = 0; i <= line.length; i++) {
      hash ^= i < line.length ? line.charCodeAt(i) : 10;
      hash = Math.imul(hash, 0x01000193);
    }
  }
  return hash >>> 0;
}

/** What's been worked out of a file's text. Every letter of a comment draws its view again, and a
 * large file takes long to go through. An array of lines is one text: it isn't changed. */
const read = new WeakMap<
  readonly string[],
  { hash: number; places: Map<string, ReturnType<typeof search>> }
>();
function reading(file: readonly string[]) {
  let known = read.get(file);
  if (!known)
    read.set(file, (known = { hash: hashLines(file), places: new Map() }));
  return known;
}

/** As the wire takes a line: a tab is its only control character. */
export function cutLine(line: string) {
  const plain = line.replace(/(?!\t)\p{Cc}/gu, "");
  if (plain.length <= quoted.chars) return plain;
  // Not between the two halves of a character.
  const end = /[\ud800-\udbff]/.test(plain[quoted.chars - 2]!)
    ? quoted.chars - 2
    : quoted.chars - 1;
  return `${plain.slice(0, end)}…`;
}

/** What a comment holds of the lines `from` to `to` of a file, the first being 1. */
export function quote(file: readonly string[], from: number, to: number) {
  const range = file.slice(from - 1, to);
  const more = range.length - quoted.lines;
  return {
    line: from,
    ...(to > from ? { endLine: to } : {}),
    lines: range.slice(0, quoted.lines).map(cutLine),
    ...(more > 0 ? { more } : {}),
    hash: hashLines(range),
    of: reading(file).hash,
  };
}

export const lastLine = (c: LineComment) => c.endLine ?? c.line;

/** Where a comment's lines stand in a file now: where they were, if the file is the same, else
 * the one place that has them. Nothing where there's none, or more than one. */
export function placeOf(file: readonly string[], c: Comment) {
  const { hash, places } = reading(file);
  if (hash === c.of) return { from: c.line, to: lastLine(c) };
  const key = `${c.line} ${lastLine(c)} ${c.hash}`;
  if (!places.has(key)) places.set(key, search(file, c));
  return places.get(key);
}

function search(file: readonly string[], c: Comment) {
  const count = lastLine(c) - c.line + 1;
  let found: number | undefined;
  for (let at = 0; at + count <= file.length; at++) {
    if (cutLine(file[at]!) !== c.lines[0]) continue;
    if (hashLines(file.slice(at, at + count)) !== c.hash) continue;
    if (found !== undefined) return;
    found = at;
  }
  if (found === undefined) return;
  return { from: found + 1, to: found + count };
}

/** A comment under the numbers its lines have now, in the file as read at `seenAt`: the list, the
 * message and the agent say what its card does. Nothing where it's so already, or its lines
 * aren't to be found. */
export function followed(
  file: readonly string[],
  c: Comment,
  seenAt: number,
): Comment | undefined {
  const of = reading(file).hash;
  const at = of === c.of ? undefined : placeOf(file, c);
  if (!at) return;
  const { endLine, ...rest } = c;
  return {
    ...rest,
    line: at.from,
    ...(at.to > at.from ? { endLine: at.to } : {}),
    of,
    seenAt,
  };
}

/** A comment as `box.send` takes it. A hub that takes no selected text would drop it without a
 * word: there the words go at the head of the comment. */
export function toWire(
  { id, hash, of, open, title, selection, ...c }: Comment,
  takesSelection: boolean,
): LineComment {
  const text = boxText(c.text);
  if (!selection) return { ...c, text };
  return takesSelection
    ? { ...c, text, selection }
    : { ...c, text: `On "${displayText(selection.text)}": ${text}` };
}

/** The box whose changes the cards and comments of a conversation on `machine` are of. One that
 * isn't a box's is on this computer, as Host's agents are. */
export const changeBox = (machine: string) =>
  isBoxTarget(machine) ? machine.slice("box:".length) : "host";

/** Whether the hub does changes for the agents of `box`: an older one does Host's alone. */
export const takesChanges = (model: HubStore, box: string) =>
  !!(box === "host" ? model.boxSupport?.changes : model.boxSupport?.boxChanges);

/** Whether any of these comments is on a change that the hub wouldn't take for `box`. */
export const changeRefused = (
  model: HubStore,
  box: string,
  comments: readonly { change?: unknown }[],
) => !takesChanges(model, box) && comments.some((c) => c.change);

/** Older hubs only take comments on Host. */
export function takesComments(model: HubStore, a: Agent | undefined) {
  const box = boxOf(model, a);
  return (
    !!box &&
    !!model.boxSupport?.comments &&
    (box.kind === "host" || !!model.boxSupport.filesOut)
  );
}

const keyOf = (agent: string) => `comments:${agent}`;

/** The agent whose comments a file of `machine`, opened from the screen there is, takes: the
 * conversation's, or the one a subagent belongs to. */
export function commentsOwner(model: HubStore, machine: string) {
  const a = model.agent ?? subagentOf(model)?.agent;
  return a?.m === machine && takesComments(model, a) ? a : undefined;
}

/** An agent, as far as its comments go: they're its, whatever conversation it's in. */
type Owner = { m: string; term: string };

/** An agent's comments, oldest first. They're kept like the half-written message: from the first
 * letter, over a reload too. */
export function commentsOf(model: HubStore, a: Owner | undefined): Comment[] {
  const saved = a && model.drafts[keyOf(identity(a))];
  return saved ? (JSON.parse(saved) as Comment[]) : [];
}

function save(model: HubStore, a: Owner, comments: Comment[]) {
  model.putDraft(
    keyOf(identity(a)),
    comments.length ? JSON.stringify(comments) : "",
  );
}

/** The comments that wait on a change of a box, whichever agent's message they wait for. */
export function waitingOn(model: HubStore, box: string, change: string) {
  const m = boxMachine(box),
    prefix = keyOf(identity({ m, term: "" }));
  return Object.keys(model.drafts)
    .filter((key) => key.startsWith(prefix))
    .flatMap((key) => {
      const owner = { m, term: key.slice(prefix.length) };
      return commentsOf(model, owner)
        .filter((c) => c.change?.id === change)
        .map(({ id }) => ({ owner, id }));
    });
}

/** Keeps a comment, a new one or in the place of the one with its ID. One with no words is let
 * go: there's nothing to send. */
export function keepComment(model: HubStore, a: Owner, comment: Comment) {
  const all = commentsOf(model, a);
  if (!boxText(comment.text).trim()) return dropComment(model, a, comment.id);
  save(
    model,
    a,
    all.some((c) => c.id === comment.id)
      ? all.map((c) => (c.id === comment.id ? comment : c))
      : [...all, comment],
  );
}

export function dropComment(model: HubStore, a: Owner, id: string) {
  const all = commentsOf(model, a);
  if (all.some((c) => c.id === id))
    save(
      model,
      a,
      all.filter((c) => c.id !== id),
    );
}

export function dropComments(model: HubStore, a: Owner) {
  save(model, a, []);
}

/** The comments for the message that takes them. */
export function takeComments(model: HubStore, a: Owner) {
  const all = commentsOf(model, a).map(({ open, ...c }) => c);
  // Not written yet: they're the draft's on the device until the message is saved there.
  if (all.length) model.holdDraft(keyOf(identity(a)), "");
  return all;
}

/** A message's comments back to wait, ahead of what has been written since. */
export function putBackComments(
  model: HubStore,
  a: Owner,
  comments: Comment[],
) {
  const there = commentsOf(model, a);
  save(model, a, [
    ...comments.filter((c) => !there.some((t) => t.id === c.id)),
    ...there,
  ]);
}

const bytes = (text: string) => new TextEncoder().encode(text).length;

/** Whether they're more than one message takes, counted as the hub counts them. */
export function tooManyComments(
  model: HubStore,
  text: string,
  comments: LineComment[],
) {
  const limits = model.boxSupport?.comments;
  if (!limits || !comments.length) return false;
  if (comments.length > limits.count) return true;
  let total = bytes(text);
  for (const c of comments) {
    total += bytes(c.path + c.lines.join("") + c.text);
    if (c.selection)
      total += limits.selection
        ? bytes(c.selection.text)
        : bytes(`On "${displayText(c.selection.text)}": `);
  }
  return total > limits.bytes;
}

/** What stands under the field about the comments that wait, if anything. `asked` is what's open:
 * the message waits behind it, as a comment can't be part of an answer. */
export function commentsHint(
  model: HubStore,
  a: Agent,
  asked: "question" | "plan" | undefined,
) {
  const comments = commentsOf(model, a);
  if (
    !comments.length ||
    goesAlone(model.draft, model.commands.taken(model, a))
  )
    return;
  if (
    !takesComments(model, a) ||
    changeRefused(model, changeBox(a.m), comments)
  )
    return "Delete the comments: they can't be sent now";
  if (tooManyComments(model, model.draft, comments))
    return "Too many comments for one message";
  if (asked) return `With comments, it goes in once the ${asked} is answered`;
}

/** "1 comment", "3 comments". */
export const commentCount = (n: number) => `${n} comment${n === 1 ? "" : "s"}`;

/** Selected words as a comment's place names them, on one line. A mark in them that turns text
 * is named, not obeyed: the words may be code, and must read as they run. */
export const inQuotes = (text: string) =>
  `“${attachmentName(text.replace(/\s+/g, " "))}”`;

const ordinal = (n: number) =>
  `${n}${(n % 100 > 10 && n % 100 < 14 ? "" : ["", "st", "nd", "rd"][n % 10]) || "th"}`;

/** What a comment's place and words are called, in its box, a list and a message alike. Selected
 * text has its column too, counted from 1 as editors count; in Markdown only where that's certain
 * of its place in the source. Where there's no column and the words repeat, which of them it is
 * stands behind them: `words` behind the place, `alone` where no numbers are on screen. */
export function commentName(c: LineComment) {
  const s = c.selection;
  let place = c.endLine ? `${c.line}–${c.endLine}` : `${c.line}`,
    plural = !!c.endLine,
    column = false;
  if (s && !s.shown) {
    column = true;
    place = c.endLine
      ? `${c.line}:${s.from + 1}–${c.endLine}:${s.to}`
      : `${c.line}:${s.from + 1}`;
  } else if (s?.source) {
    const { from, to } = s.source;
    column = true;
    plural = !!to && to[0] !== from[0];
    place = `${c.line + from[0]}:${from[1] + 1}`;
    if (plural) place += `–${c.line + to![0]}:${to![1]}`;
  }
  const words = s && inQuotes(s.text),
    which = s?.of ? ` (${ordinal(s.nth!)} of ${s.of})` : "";
  return {
    place,
    plural,
    words: words && words + (column ? "" : which),
    alone: words && words + which,
  };
}

/** What a change's comment with removed lines in it is on, which its numbers alone don't say:
 * "Removed line 37", "Removed line 32:21", "Line 36 to removed line 38". */
export function removedRange(c: LineComment) {
  const at = c.change;
  if (!at || !(at.old || at.endOld)) return;
  // Selected text has its columns too, as `commentName` gives them elsewhere.
  const s = c.selection && !c.selection.shown ? c.selection : undefined;
  const from = s ? `${c.line}:${s.from + 1}` : `${c.line}`;
  if (c.endLine === undefined) return `Removed line ${from}`;
  const to = s ? `${c.endLine}:${s.to}` : `${c.endLine}`;
  if (at.old && at.endOld) return `Removed lines ${from}–${to}`;
  return at.old
    ? `Removed line ${from} to line ${to}`
    : `Line ${from} to removed line ${to}`;
}

/** `serve.go:42`, `serve.go:42–43`, `serve.go:42:5`, `serve.go, removed line 42`. */
export function commentPlace(c: LineComment) {
  const name = c.path.slice(c.path.lastIndexOf("/") + 1),
    removed = removedRange(c);
  return removed
    ? `${name}, ${removed.toLowerCase()}`
    : `${name}:${commentName(c).place}`;
}
