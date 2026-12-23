import test from "node:test";
import assert from "node:assert/strict";
import { enterToSend } from "./enter.ts";

test("Enter sends at a desk, and Ctrl or Cmd+Enter everywhere", (t) => {
  let desk = true;
  Object.assign(globalThis, {
    matchMedia: (query: string) => {
      assert.equal(query, "(pointer: fine)");
      return { matches: desk };
    },
  });
  t.after(() => Reflect.deleteProperty(globalThis, "matchMedia"));
  // What becomes of a key: whether it sent, and whether the field still gets it.
  const press = (key: Partial<KeyboardEvent>) => {
    let sent = false,
      taken = false;
    enterToSend(
      {
        key: "Enter",
        keyCode: 13,
        preventDefault: () => (taken = true),
        ...key,
      } as KeyboardEvent,
      () => (sent = true),
    );
    return [sent, taken];
  };
  const sends = [true, true],
    left = [false, false];
  for (desk of [true, false]) {
    assert.deepEqual(press({}), desk ? sends : left);
    assert.deepEqual(press({ ctrlKey: true }), sends);
    assert.deepEqual(press({ metaKey: true }), sends);
    assert.deepEqual(press({ shiftKey: true }), left);
    assert.deepEqual(press({ altKey: true }), left);
    // It finishes a composed character: as most browsers say it, and as Safari does.
    for (const composed of [{ isComposing: true }, { keyCode: 229 }]) {
      assert.deepEqual(press(composed), left);
      assert.deepEqual(press({ ...composed, ctrlKey: true }), left);
    }
    assert.deepEqual(press({ key: "a" }), left);
  }
  // A held Enter sends once, and adds no lines meanwhile.
  desk = true;
  assert.deepEqual(press({ repeat: true }), [false, true]);
});
