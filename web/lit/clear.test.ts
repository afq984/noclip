import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page, TranscriptEvent } from "../shared/protocol.ts";
import { beginsCleared, clears, earlierPath } from "./clear.ts";

test("a /clear by any of its names, with a name for the old conversation", () => {
  // As the hub has them (Clears in internal/hub/boxes).
  for (const text of ["/clear", "/reset", "/new", "/clear login", "/new\nx"])
    assert.equal(clears(text), true, text);
  for (const text of ["clear", " /clear", "/clearly", "/clear-x", "/news", ""])
    assert.equal(clears(text), false, text);
});

test("only a conversation's first message is the /clear that emptied it", () => {
  const said = (text: string, source?: "command") =>
    ({ id: text, kind: "user", text, source }) as TranscriptEvent;
  const begins = (fromStart: boolean, ...events: TranscriptEvent[]) =>
    beginsCleared({ fromStart, events } as Page);
  const clear = said("/clear", "command");
  assert.equal(begins(true, clear, said("hello")), true);
  assert.equal(begins(true, said("hello"), clear), false);
  assert.equal(begins(false, clear), false);
  assert.equal(begins(true, said("/clear")), false);
  assert.equal(begins(true), false);
  assert.equal(beginsCleared(undefined), false);
});

test("the conversation before is read where the files are", () => {
  assert.equal(earlierPath("box:b-1", "claude/s"), "/c/box:b-1/claude/s");
  assert.equal(earlierPath("box:host", "claude/s"), "/c/local/claude/s");
  assert.equal(earlierPath("local", "claude/s"), "/c/local/claude/s");
});
