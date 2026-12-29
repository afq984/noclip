import test from "node:test";
import assert from "node:assert/strict";
import type { TranscriptEvent } from "../shared/protocol.ts";
import { recallStep, spoken } from "./recall.ts";

const user = (
  n: number,
  text: string,
  more: Partial<TranscriptEvent> = {},
): TranscriptEvent =>
  ({
    id: `${n}:0`,
    kind: "user",
    source: "prompt",
    text,
    ...more,
  }) as TranscriptEvent;

test("what was said is the user's own messages, then those on their way", () => {
  const events = [
    user(1, "first"),
    user(2, "continue"),
    user(3, "continue"),
    user(4, "/compact", { source: "command" }),
    user(5, "from another", { from: { agent: "a" } }),
    { id: "6:0", kind: "text", text: "an answer" } as const,
    user(7, ""),
  ];
  assert.deepEqual(
    spoken(events, ["on its way"]).map((c) => c.text),
    ["first", "continue", "on its way"],
  );
});

test("Up and Down step through, only while the field stands as brought back", () => {
  const field = (value: string, at = value.length) => ({
    value,
    selectionStart: at,
    selectionEnd: at,
  });
  const was = { draft: "d", back: 0, text: "two" };
  assert.equal(recallStep(true, field(""), undefined, "d", 2), 0);
  assert.equal(recallStep(true, field(""), undefined, "d", 0), undefined);
  assert.equal(recallStep(false, field(""), undefined, "d", 2), undefined);
  assert.equal(recallStep(true, field("two"), was, "d", 2), 1);
  assert.equal(recallStep(false, field("two"), was, "d", 2), -1);
  // At the empty field Down stays, and Up is at the newest again.
  const empty = { ...was, back: -1, text: "" };
  assert.equal(recallStep(false, field(""), empty, "d", 2), -1);
  assert.equal(recallStep(true, field(""), empty, "d", 2), 0);
  // At the oldest it stays.
  assert.equal(recallStep(true, field("two"), { ...was, back: 1 }, "d", 2), 1);
  // Edited, the cursor moved, another conversation, or words of its own.
  assert.equal(recallStep(true, field("two!"), was, "d", 2), undefined);
  assert.equal(recallStep(true, field("two", 1), was, "d", 2), undefined);
  assert.equal(recallStep(true, field("two"), was, "other", 2), undefined);
  assert.equal(recallStep(true, field("mine"), undefined, "d", 2), undefined);
});
