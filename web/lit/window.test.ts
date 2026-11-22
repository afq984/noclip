import { test } from "node:test";
import assert from "node:assert/strict";
import { indexAt, offsets, turns } from "./window.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";

test("turn windows keep tool records with their prompt and measure cumulative scroll positions", () => {
  const events: TranscriptEvent[] = [
    { id: "0:0", kind: "user", source: "prompt", text: "first" },
    {
      id: "1:0",
      kind: "call",
      callId: "read",
      name: "Read",
      title: "file",
      tool: "read",
    },
    { id: "2:0", kind: "user", source: "command", text: "/help" },
    { id: "3:0", kind: "user", source: "prompt", text: "second" },
    { id: "4:0", kind: "text", text: "response" },
  ];
  const grouped = turns(events);
  assert.deepEqual(
    grouped.map((t) => t.events.length),
    [3, 2],
  );
  const positions = offsets(
    grouped,
    new Map([
      ["0:0", 200],
      ["3:0", 100],
    ]),
  );
  assert.deepEqual(positions, [0, 200, 300]);
  assert.equal(indexAt(positions, 199), 0);
  assert.equal(indexAt(positions, 200), 1);
  assert.equal(indexAt(positions, 1000), 1);
});

test("unmeasured heights count folded groups and paired results as rendered rows", () => {
  const prompt: TranscriptEvent = {
    id: "0:0",
    kind: "user",
    source: "prompt",
    text: "review",
  };
  const calls = (count: number): TranscriptEvent[] =>
    Array.from({ length: count }, (_, n) => [
      {
        id: `${n * 2 + 1}:0`,
        kind: "call",
        callId: `${n}`,
        name: "Read",
        title: "file",
        tool: "read",
      } as TranscriptEvent,
      {
        id: `${n * 2 + 2}:0`,
        kind: "result",
        callId: `${n}`,
        status: "ok",
        text: "output".repeat(1000),
        lines: 1000,
      } as TranscriptEvent,
    ]).flat();
  const estimate = (events: TranscriptEvent[]) =>
    turns([prompt, ...events])[0]!.estimate;
  assert.equal(estimate(calls(100)), estimate(calls(300)));
  assert.ok(estimate(calls(300)) < 200);
  assert.equal(estimate(calls(2)) - estimate([]), 92);
  const thought: TranscriptEvent = {
    id: "1000:0",
    kind: "thinking",
    text: "reasoning",
  };
  assert.equal(estimate([thought, ...calls(2)]), estimate(calls(300)));
  const text: TranscriptEvent = { id: "1001:0", kind: "text", text: "answer" };
  assert.ok(
    estimate([...calls(100), text, ...calls(100)]) > estimate(calls(100)) + 56,
  );
  assert.ok(estimate([{ ...text, text: "long answer ".repeat(1000) }]) > 3000);
});
