import { test } from "node:test";
import assert from "node:assert/strict";
import type { TranscriptEvent } from "../shared/protocol.ts";
import { answers, textAbove, type Answer } from "./answers.ts";

let next = 0;
const id = () => `${next++}:0` as const;
const asked = (mid = false): TranscriptEvent => ({
  id: id(),
  kind: "user",
  source: "prompt",
  text: "Do it.",
  ...(mid ? { mid: true } : {}),
});
const said = (text: string, writing = false): TranscriptEvent => ({
  id: id(),
  kind: "text",
  text,
  ts: "2026-01-02T03:04:05Z",
  ...(writing ? { more: { bytes: 9, lines: 1, h: text, writing } } : {}),
});
const step = (): TranscriptEvent => ({ id: id(), kind: "thinking", text: "" });
const texts = (a: Answer) => a.parts.map((p) => p.text).join("+");
const found = (events: TranscriptEvent[]) =>
  [...answers(events).byID.values()].map(texts);

test("a turn's answer is its last run of text, also when steps follow it", () => {
  assert.deepEqual(
    found([
      asked(),
      said("first"),
      step(),
      said("one"),
      said("two"),
      step(),
      asked(),
      step(),
      said("last"),
    ]),
    ["one+two", "last"],
  );
  assert.deepEqual(found([asked(), step()]), []);
});

test("a message taken mid-turn starts no turn", () => {
  assert.deepEqual(
    found([asked(), said("remark"), asked(true), step(), said("answer")]),
    ["answer"],
  );
});

test("the last turn's answer is told apart, as that turn may still run", () => {
  const two = answers([asked(), said("one"), asked(), said("two")]);
  assert.equal(texts(two.tail!), "two");
  // A turn with no text yet has none, and the one before is not the last one's.
  assert.equal(
    answers([asked(), said("one"), asked(), step()]).tail,
    undefined,
  );
  assert.deepEqual(found([asked(), said("half", true)]), []);
});

test("Copy takes the agent's text that stands directly above, whatever is between out of sight", () => {
  const events = [
    asked(),
    said("on it"),
    step(),
    said("report"),
    said("remark"),
    step(),
    said("done"),
  ];
  const taken = (hidden: number[]) => {
    const found = textAbove(events, 6, (e) =>
      hidden.includes(events.indexOf(e))
        ? "none"
        : e.kind === "text"
          ? "text"
          : "other",
    );
    return [found.parts.map((p) => p.text).join("+"), found.open];
  };
  // Open, its last run; folded, with the remarks and steps gone, the report too.
  assert.deepEqual(taken([]), ["done", false]);
  assert.deepEqual(taken([1, 2, 4, 5]), ["report+done", false]);
  // Nothing but what's out of sight back to where the loaded messages begin.
  assert.deepEqual(taken([0, 1, 2, 4, 5]), ["report+done", true]);
});

test("what was sent to the user while the turn went on is not its answer", () => {
  const toUser = (text: string): TranscriptEvent => ({
    ...(said(text) as Extract<TranscriptEvent, { kind: "text" }>),
    toUser: true,
  });
  assert.deepEqual(
    found([asked(), said("answer"), step(), toUser("by the way")]),
    ["answer"],
  );
  assert.deepEqual(found([asked(), toUser("by the way"), said("answer")]), [
    "answer",
  ]);
  assert.deepEqual(found([asked(), step(), toUser("only this"), step()]), []);
});
