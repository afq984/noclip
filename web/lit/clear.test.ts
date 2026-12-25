import assert from "node:assert/strict";
import { test } from "node:test";
import { clears } from "./clear.ts";

test("a /clear by any of its names, with a name for the old conversation", () => {
  // As the hub has them (Clears in internal/hub/boxes).
  for (const text of ["/clear", "/reset", "/new", "/clear login", "/new\nx"])
    assert.equal(clears(text), true, text);
  for (const text of ["clear", " /clear", "/clearly", "/clear-x", "/news", ""])
    assert.equal(clears(text), false, text);
});
