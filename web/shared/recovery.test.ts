import { test } from "node:test";
import assert from "node:assert/strict";
import { recoveryText, readRecoveryText } from "./recovery.ts";

test("read errors explain too_large separately from sending and retain unknown codes in a sentence", () => {
  assert.equal(readRecoveryText("too_large"), "This part of the conversation is too large to load.");
  assert.equal(readRecoveryText("new_failure"), "Something went wrong (new_failure).");
  assert.match(recoveryText({t: "box.send.state", rid: "text", version: 1, at: 0, state: "done", outcome: "refused", reason: "too_large"}), /16 KB/);
});

test("a model refusal may be temporary", () => {
  assert.match(recoveryText({t: "box.send.state", rid: "text", version: 1, at: 0, state: "done", outcome: "refused", reason: "model_gone"}), /Try again or pick another/);
});
