import test from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

const read = (file: string) =>
  readFileSync(new URL(file, import.meta.url), "utf8");

test("the style sheets use no custom property that nothing defines", () => {
  const css = read("style.css") + read("tokens.css");
  // Defined by a sheet, or set by a component, which names it in quotes.
  const code = readdirSync(new URL(".", import.meta.url))
    .filter((file) => file.endsWith(".ts"))
    .map(read)
    .join("\n");
  const defined = new Set(
    [
      ...css.matchAll(/(--[\w-]+)\s*:/g),
      ...code.matchAll(/["'`](--[\w-]+)/g),
    ].map((found) => found[1]),
  );
  // One with a fallback may well be set from elsewhere.
  const used = [...css.matchAll(/var\(\s*(--[\w-]+)\s*\)/g)].map((f) => f[1]);
  assert.deepEqual(
    [...new Set(used)].filter((name) => !defined.has(name)),
    [],
  );
});

// Such a rule is gone through again, the whole of what it's anchored on, at every change in it:
// at the root or around a long file's lines that's tens of thousands of elements.
test("no `:has` rule looks through the root or a viewer", () => {
  const css = read("style.css") + read("tokens.css");
  assert.deepEqual(css.match(/(:root|\bhtml|\bbody)[\w[\]="-]*:has\(/g), null);
  // A child or a sibling is found without going further in.
  assert.deepEqual(
    css.match(/\.(app-shell|viewer)[\w[\]="-]*:has\((?![>~+])/g),
    null,
  );
});
