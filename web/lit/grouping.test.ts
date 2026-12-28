import { test } from "node:test";
import assert from "node:assert/strict";
import type { TranscriptEvent } from "../shared/protocol.ts";
import { groupEvents } from "./grouping.ts";

const call = (callId: `${number}`): TranscriptEvent => ({
  id: `${callId}:0`,
  kind: "call",
  callId,
  name: "Bash",
  tool: "exec",
  title: callId,
});
const result = (callId: `${number}`, presented = false): TranscriptEvent => ({
  id: `${callId}:1`,
  kind: "result",
  callId,
  status: "ok",
  lines: 0,
  text: "",
  ...(presented
    ? {
        presented: {
          change: "c1",
          revision: 1,
          title: "",
          at: 0,
          files: 1,
          added: 0,
          removed: 0,
        },
      }
    : {}),
});
const ids = (events: TranscriptEvent[]) =>
  groupEvents(events).map((chunk) => chunk.map((e) => e.id));

test("a step that presented a change ends its group", () => {
  assert.deepEqual(
    ids([
      call("1"),
      result("1"),
      call("2"),
      result("2", true),
      call("3"),
      result("3"),
    ]),
    [
      ["1:0", "1:1", "2:0", "2:1"],
      ["3:0", "3:1"],
    ],
  );
});

test("a call still running as another presents keeps its result", () => {
  assert.deepEqual(
    ids([
      call("1"),
      call("2"),
      result("1", true),
      call("3"),
      result("2"),
      result("3"),
    ]),
    [
      ["1:0", "2:0", "1:1", "2:1"],
      ["3:0", "3:1"],
    ],
  );
});
