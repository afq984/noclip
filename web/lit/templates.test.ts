import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

const here = new URL(".", import.meta.url);

/** The attributes written on each tag of a source's templates, without what stands in `${}`. */
function* tags(source: string) {
  for (const open of source.matchAll(/<([a-z][\w-]*)(?=\s)/g)) {
    let written = "",
      depth = 0,
      quote = "";
    for (let i = open.index + open[0].length; i < source.length; i++) {
      const c = source[i]!;
      if (depth) depth += c === "{" ? 1 : c === "}" ? -1 : 0;
      else if (source.startsWith("${", i)) {
        depth = 1;
        i++;
        written += "$ ";
      } else if (quote) quote = c === quote ? "" : quote;
      else if (c === '"' || c === "'") quote = c;
      else if (c === ">") break;
      // Not a tag after all: a comparison, or the template's end.
      else if (c === "<" || c === "`") {
        written = "";
        break;
      } else written += c;
    }
    const names = [...written.matchAll(/(?<!\S)([.?@]?[A-Za-z][\w-]*)=/g)];
    yield { tag: open[1]!, names: names.map((name) => name[1]!) };
  }
}

// The browser drops the second of two attributes of one name, and Lit then binds each later
// value of that tag to the wrong one. Neither the types nor a merge tell.
test("no tag in a template has an attribute twice", () => {
  const twice = readdirSync(here)
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".test.ts"))
    .flatMap((file) =>
      [...tags(readFileSync(new URL(file, here), "utf8"))].flatMap(
        ({ tag, names }) =>
          names
            .filter((name, i) => names.indexOf(name) !== i)
            .map((name) => `${file} <${tag}> ${name}`),
      ),
    );
  assert.deepEqual(twice, []);
});
