import { test } from "node:test";
import assert from "node:assert/strict";
import type { TranscriptEvent } from "../shared/protocol.ts";
import { folds, foldView, lasted, type FoldView } from "./fold.ts";

let next = 1;
const id = () => `${next++}:0` as const;
/** `s` seconds into an hour. */
const ts = (s: number) => new Date(Date.UTC(2026, 0, 1, 0, 0, s)).toISOString();
const asked = (s: number, mid = false): TranscriptEvent => ({
  id: id(),
  kind: "user",
  source: "prompt",
  text: "Do it.",
  ts: ts(s),
  ...(mid ? { mid: true } : {}),
});
const said = (s: number, text = "On it."): TranscriptEvent => ({
  id: id(),
  kind: "text",
  text,
  ts: ts(s),
});
const call = (
  s: number,
  callId: string,
  tool: "exec" | "question" = "exec",
): TranscriptEvent => ({
  id: id(),
  kind: "call",
  callId,
  name: tool === "question" ? "AskUserQuestion" : "Bash",
  tool,
  title: "ls",
  ts: ts(s),
});
const result = (
  s: number,
  callId: string,
  status: "ok" | "error" | "stopped" | "interrupted" | "running" = "ok",
): TranscriptEvent => ({
  id: id(),
  kind: "result",
  callId,
  status,
  text: "",
  lines: 0,
  ts: ts(s),
});
/** A call and its result. */
const ran = (
  s: number,
  c: string,
  status?: "error" | "stopped" | "interrupted",
) => [call(s, c), result(s + 1, c, status)];

const read = (
  events: TranscriptEvent[],
  now: Partial<Parameters<typeof folds>[2]> = {},
  view: FoldView = foldView(),
) =>
  folds(events, view, {
    running: false,
    runs: () => false,
    thinkingHidden: false,
    earlier: false,
    timed: true,
    ...now,
  });
const lines = (found: ReturnType<typeof read>) => [
  ...(found.top ? [found.top.words] : []),
  ...[...found.below.values()].map((l) => l.words),
];
/** What stays, by ID. */
const stays = (events: TranscriptEvent[], found: ReturnType<typeof read>) =>
  events.filter((e) => !found.hidden.has(e.id)).map((e) => e.id);

test("a finished turn keeps its message and answer, and longer texts on the way", () => {
  const prompt = asked(0),
    report = said(3, "## Found\n\n- one"),
    remark = said(4),
    answer = said(252, "Done.");
  const events = [
    prompt,
    ...ran(1, "a"),
    report,
    remark,
    ...ran(5, "b", "error"),
    answer,
  ];
  const found = read(events);
  assert.deepEqual(lines(found), ["Worked for 4m 12s · 2 steps · 1 failed"]);
  assert.deepEqual(stays(events, found), [prompt.id, report.id, answer.id]);
  assert.equal(found.below.get(prompt.id)!.open, false);
});

test("a turn that would hide fewer than three rows isn't folded", () => {
  assert.deepEqual(
    lines(read([asked(0), said(1), ...ran(2, "a"), said(4)])),
    [],
  );
  // A group of steps is one row, however many are in it.
  assert.deepEqual(
    lines(
      read([asked(0), ...ran(1, "a"), ...ran(2, "b"), ...ran(3, "c"), said(5)]),
    ),
    [],
  );
});

const long = (...between: TranscriptEvent[]) => [
  asked(0),
  said(1),
  ...ran(2, "x"),
  said(4),
  ...ran(5, "y"),
  ...between,
  said(9, "Done."),
];

test("a turn that ended with an error, by Stop, cut off or without text stays whole", () => {
  assert.equal(lines(read(long())).length, 1);
  for (const events of [
    long(...ran(5, "a", "stopped")),
    long(...ran(5, "a", "interrupted")),
    long({ id: id(), kind: "notice", code: "interrupted", text: "" }),
    long({ id: id(), kind: "notice", code: "failed", text: "" }),
    long(call(5, "unanswered")),
    [asked(0), ...ran(1, "a"), ...ran(2, "b"), call(3, "c"), result(4, "c")],
  ])
    assert.deepEqual(lines(read(events)), []);
});

test("what still runs stays in sight, and the turn that runs isn't folded", () => {
  const running = call(5, "bg");
  const events = long(running);
  const found = read(events, { runs: (c) => c === "bg" });
  assert.equal(lines(found).length, 1);
  assert.equal(found.hidden.has(running.id), false);
  assert.deepEqual(lines(read(long(), { running: true })), []);
});

test("a turn that ends on screen gets no line until the conversation is opened again", () => {
  const events = long();
  const view = foldView();
  read(events, { running: true }, view);
  assert.deepEqual(lines(read(events, {}, view)), []);
  assert.equal(read(events, {}, view).hidden.size, 0);
  // One that ended before the conversation was opened, or since.
  const later = foldView();
  later.since = Date.parse(ts(9));
  assert.ok(read(events, {}, later).hidden.size > 0);
  later.since = Date.parse(ts(8));
  assert.deepEqual(lines(read(events, {}, later)), []);
  assert.equal(read(events, {}, later).hidden.size, 0);
  // Chosen by hand, it stays as chosen.
  const [line] = read(events).below.values();
  const chosen = foldView();
  for (const key of line!.keys) chosen.chosen.set(key, true);
  assert.equal(read(events, {}, chosen).hidden.size, 0);
});

test("a message during a turn starts a stretch with its own line", () => {
  const events = [
    asked(0),
    said(1),
    ...ran(2, "a"),
    said(4),
    asked(10, true),
    said(11),
    ...ran(12, "b"),
    said(14),
    ...ran(15, "c"),
    said(40, "Done."),
  ];
  assert.deepEqual(lines(read(events)), [
    "Worked for 4s · 1 step",
    "Worked for 30s · 2 steps",
  ]);
});

test("a wait for the user isn't counted, and local History shows no time", () => {
  const events = [
    asked(0),
    said(1),
    ...ran(2, "a"),
    call(10, "q", "question"),
    result(70, "q"),
    said(71),
    ...ran(72, "b"),
    said(90, "Done."),
  ];
  assert.deepEqual(lines(read(events)), ["Worked for 30s · 2 steps"]);
  assert.deepEqual(lines(read(events, { timed: false })), ["Worked · 2 steps"]);
});

test("a turn whose beginning isn't loaded says no numbers", () => {
  const whole = long(),
    found = read(whole.slice(1), { earlier: true });
  assert.equal(found.top?.words, "Worked");
  // Its line is found by its last record, which stays when the beginning arrives.
  assert.equal(found.top!.id, read(whole).below.get(whole[0]!.id)!.id);
});

test("a length of time", () => {
  assert.deepEqual([400, 42_000, 252_000, 3_900_000].map(lasted), [
    "1s",
    "42s",
    "4m 12s",
    "1h 5m",
  ]);
});

test("a turn that ended badly stays as a whole, also before a message sent during it", () => {
  const notice = (n: number, code: string): TranscriptEvent =>
    ({ id: `${n}:0`, kind: "notice", code, text: "" }) as TranscriptEvent;
  const halves = [
    asked(0),
    said(1),
    ...ran(2, "a"),
    said(4),
    ...ran(5, "b"),
    asked(10, true),
    said(11),
    ...ran(12, "c"),
    said(14),
    ...ran(15, "d"),
    said(17),
  ];
  assert.equal(lines(read(halves)).length, 2);
  for (const code of ["failed", "interrupted", "cut-off", "cut", "error"])
    assert.deepEqual(lines(read([...halves, notice(18, code)])), [], code);
  // An error of one step, which the agent went on from, is a failed step's.
  const went = [...halves.slice(0, 4), notice(30, "error"), ...halves.slice(4)];
  assert.equal(lines(read(went)).length, 2);
});

test("a remark that names a file which opens stays in sight", () => {
  const linked = {
    ...said(1, "Read [report](report.pdf)"),
    links: [{}],
  } as TranscriptEvent;
  const events = [asked(0), linked, ...ran(2, "a"), ...ran(4, "b"), said(9)];
  events.push(...ran(10, "c"), said(12));
  assert.equal(read(events).hidden.has(linked.id), false);
});

test("what was sent to the user while the turn went on stays in sight, however short", () => {
  const sent: TranscriptEvent = {
    id: id(),
    kind: "text",
    text: "Tests pass so far.",
    ts: ts(6),
    toUser: true,
  };
  // Between two steps, where a remark would go out of sight.
  const events = long(sent, ...ran(7, "z"));
  const found = read(events);
  assert.equal(lines(found).length, 1);
  assert.equal(found.hidden.has(sent.id), false);
});
