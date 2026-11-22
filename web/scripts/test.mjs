import { readdir } from "node:fs/promises";
import { resolve, delimiter } from "node:path";
import { spawnSync } from "node:child_process";
import { appPath, webRoot } from "./paths.mjs";
async function collect(dir) {
  const out = [];
  for (const d of await readdir(dir, { withFileTypes: true })) {
    if (["node_modules", "dist", "results", "test-results"].includes(d.name))
      continue;
    const path = resolve(dir, d.name);
    if (d.isDirectory()) out.push(...(await collect(path)));
    else if (/\.test\.(ts|js|mjs)$/.test(d.name)) out.push(path);
  }
  return out;
}
// Bazel splits the existing runner into shared/client and app targets.
const paths = process.env.TEST_DIRS ? (await Promise.all(
  process.env.TEST_DIRS.split(delimiter).map(dir => collect(resolve(webRoot, dir))),
)).flat() : [
  ...(await collect(resolve(webRoot, "shared"))),
  ...(await collect(resolve(webRoot, "client"))),
  ...(await collect(resolve(webRoot, "scripts"))),
  ...(await collect(
    appPath(process.env.APP_DIR ?? process.argv[2] ?? "lit"),
  )),
];
const r = spawnSync(process.execPath, ["--test", ...new Set(paths)], {
  stdio: "inherit",
});
process.exitCode = r.status ?? 1;
