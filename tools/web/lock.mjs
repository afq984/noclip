// Keep npm authoritative; pnpm is only the rules_js dependency graph.
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, resolve } from "node:path";
import { spawnSync } from "node:child_process";
import assert from "node:assert/strict";

const update = process.argv[2] === "update";
const root = update ? process.env.BUILD_WORKSPACE_DIRECTORY : process.cwd();
assert(root, "Run updates with bazel run //tools/web:sync_deps");
const files = ["web/package-lock.json", "web/pnpm-lock.yaml", "web/pnpm-workspace.yaml"];
if (update) {
  const [, , , pnpm, operation = "install", ...packages] = process.argv;
  assert(["install", "uninstall"].includes(operation), "Use install or uninstall with sync_deps");
  if (packages.length) {
    const node = process.env.JS_BINARY__NODE_BINARY;
    assert(node, "Run dependency updates with the Bazel Node toolchain");
    const npmManifest = resolve(dirname(node), "../lib/node_modules/npm/package.json");
    const parseSpec = createRequire(npmManifest)("npm-package-arg");
    for (const spec of packages) {
      assert(spec && !spec.startsWith("-") && spec.trim() === spec,
        "sync_deps accepts npm package names and specs only");
      parseSpec(spec);
    }
  }
  const web = resolve(root, "web");
  const scratch = mkdtempSync(resolve(tmpdir(), "hub-web-deps-"));
  try {
    const env = Object.fromEntries(Object.entries(process.env).filter(([key]) =>
      !key.toLowerCase().startsWith("npm_config_")));
    const options = {
      stdio: "inherit",
      env: { ...env, HOME: scratch, XDG_DATA_HOME: scratch, XDG_CACHE_HOME: scratch,
        PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD: "1", npm_config_ignore_scripts: "true" },
    };
    const install = spawnSync("npm", [operation, ...packages, "--prefix", web, "--package-lock-only", "--ignore-scripts"], options);
    if (install.error) throw install.error;
    assert.equal(install.status, 0, "npm lockfile update failed");
    const imported = spawnSync(resolve(pnpm), ["--dir", web, "import"], options);
    if (imported.error) throw imported.error;
    assert.equal(imported.status, 0, "pnpm import failed");
  } finally { rmSync(scratch, { recursive: true, force: true }); }
}
const packageJSON = JSON.parse(readFileSync(resolve(root, "web/package.json")));
const packageLock = JSON.parse(readFileSync(resolve(root, files[0])));
for (const field of ["dependencies", "devDependencies", "optionalDependencies", "engines"]) {
  assert.deepEqual(packageJSON[field], packageLock.packages[""][field],
    `package.json ${field} differs from package-lock.json; run bazel run //tools/web:sync_deps`);
}
const hashes = Object.fromEntries(files.map(file => [file,
  createHash("sha256").update(readFileSync(resolve(root, file))).digest("hex"),
]));
const stamp = resolve(root, "tools/web/deps.json");
if (update) writeFileSync(stamp, JSON.stringify(hashes, null, 2) + "\n");
else assert.deepEqual(hashes, JSON.parse(readFileSync(stamp)),
  "npm and Bazel lockfiles drifted; run bazel run //tools/web:sync_deps");
