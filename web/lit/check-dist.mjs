import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { isAbsolute, join, normalize } from "node:path";

const meta = JSON.parse(readFileSync(join(process.argv[2], "meta.json")));
// esbuild uses these paths for [hash] too. Following Bazel's node_modules
// links would take inputs outside the web tree and encode the output base.
for (const path of [...Object.keys(meta.inputs), ...Object.keys(meta.outputs)]) {
  assert(!isAbsolute(path) && !normalize(path).startsWith("../"), path);
}
