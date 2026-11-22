import { test } from "node:test";
import assert from "node:assert/strict";
import type { SendState, Verification } from "./protocol.ts";
import { canSendAgain, checkingDelivery, recoveryText, readRecoveryText } from "./recovery.ts";
const unknown = (verification?: Verification): SendState => ({ t: "send.state", rid: "original", version: 1, at: 0, state: "done", outcome: "unknown", ...(verification ? { verification } : {}) });
test("unknown delivery stays gated until a completed negative probe", () => {
  for (const phase of [undefined, "pending", "exhausted", "failed"] as const) {
    const s = unknown(phase); assert.equal(canSendAgain(s), false);
    assert.equal(checkingDelivery(s), phase === undefined || phase === "pending");
    assert.match(recoveryText(s), /No proof/); assert.doesNotMatch(recoveryText(s), /^Not sent/);
  }
  assert.equal(canSendAgain(unknown("not_found")), true);
  assert.match(recoveryText(unknown("not_found")), /may already be typed/);
});
test("after-typing results and occupied fields retain correct wording", () => {
  const s: SendState = { t: "send.state", rid: "text", version: 1, at: 0, state: "done", outcome: "unconfirmed", reason: "not_submitted" };
  assert.match(recoveryText(s), /^Typed/); assert.doesNotMatch(recoveryText(s), /^Not sent/);
  assert.match(recoveryText({ ...s, outcome: "refused", reason: "input_busy" }), /Screen and Keys/);
});

test("read errors explain too_large separately from sending and retain unknown codes in a sentence", () => {
  assert.equal(readRecoveryText("too_large"), "This part of the conversation is too large to load.");
  assert.equal(readRecoveryText("new_failure"), "Something went wrong (new_failure).");
  assert.match(recoveryText({t: "send.state", rid: "text", version: 1, at: 0, state: "done", outcome: "refused", reason: "too_large"}), /16 KB/);
});
