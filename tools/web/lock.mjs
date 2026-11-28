// Keep npm authoritative; pnpm is only the rules_js dependency graph.
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { spawnSync } from "node:child_process";
import assert from "node:assert/strict";

const update = process.argv[2] === "update";
const root = update ? process.env.BUILD_WORKSPACE_DIRECTORY : process.cwd();
assert(root, "Run updates with bazel run //tools/web:sync_deps");
const files = ["web/package-lock.json", "web/pnpm-lock.yaml", "web/pnpm-workspace.yaml"];
if (update) {
  const [, , , pnpm, ...args] = process.argv;
  if (args.length === 0) args.push("install");
  assert(["install", "uninstall"].includes(args[0]), "Use install or uninstall with sync_deps");
  const web = resolve(root, "web");
  const scratch = mkdtempSync(resolve(tmpdir(), "hub-web-deps-"));
  try {
    const options = {
      stdio: "inherit",
      env: { ...process.env, HOME: scratch, XDG_DATA_HOME: scratch, XDG_CACHE_HOME: scratch,
        PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD: "1", npm_config_ignore_scripts: "true" },
    };
    const install = spawnSync("npm", ["--prefix", web, "--package-lock-only", ...args], options);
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
