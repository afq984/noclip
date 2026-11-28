import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("sync_deps validates package operands and fixes npm configuration", (t) => {
  const root = mkdtempSync(join(tmpdir(), "web-sync-test-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const bin = join(root, "bin");
  const web = join(root, "web");
  const calls = join(root, "calls.jsonl");
  const driver = join(root, "driver.mjs");
  mkdirSync(bin);
  mkdirSync(web);
  mkdirSync(join(root, "tools/web"), { recursive: true });
  writeFileSync(join(web, "package.json"), "{}");
  writeFileSync(join(web, "package-lock.json"), '{"packages":{"":{}}}');
  for (const file of ["pnpm-lock.yaml", "pnpm-workspace.yaml"])
    writeFileSync(join(web, file), "{}");
  writeFileSync(driver, `
import { appendFileSync } from "node:fs";
const env = Object.fromEntries(Object.entries(process.env).filter(([key]) =>
  key.toLowerCase().startsWith("npm_config_")));
appendFileSync(process.env.TEST_SYNC_CALLS, JSON.stringify({ args: process.argv.slice(2), env }) + "\\n");
`);
  for (const command of ["npm", "pnpm"]) {
    writeFileSync(join(bin, command),
      `#!/bin/sh\nexec "$TEST_SYNC_NODE" "$TEST_SYNC_DRIVER" ${command} "$@"\n`,
      { mode: 0o700 });
  }
  const lock = fileURLToPath(new URL("./lock.mjs", import.meta.url));
  const run = (...args) => spawnSync(process.execPath, [lock, "update", join(bin, "pnpm"), ...args], {
    encoding: "utf8",
    env: {
      ...process.env,
      BUILD_WORKSPACE_DIRECTORY: root,
      PATH: `${bin}:${process.env.PATH}`,
      TEST_SYNC_CALLS: calls,
      TEST_SYNC_DRIVER: driver,
      TEST_SYNC_NODE: process.execPath,
      NPM_CONFIG_IGNORE_SCRIPTS: "false",
      npm_config_registry: "https://invalid.example",
      Npm_Config_Userconfig: join(root, "host-npmrc"),
    },
  });

  for (const operand of ["--prefix", "--ignore-scripts=false", "--", "two words"]) {
    const result = run("install", operand);
    assert.notEqual(result.status, 0, operand);
    assert.throws(() => readFileSync(calls), { code: "ENOENT" });
  }
  const result = run("install", "@scope/example@^1.2.0", "alias@npm:example@2");
  assert.equal(result.status, 0, result.stderr);
  const actual = readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse);
  assert.deepEqual(actual, [
    {
      args: ["npm", "install", "@scope/example@^1.2.0", "alias@npm:example@2",
        "--prefix", web, "--package-lock-only", "--ignore-scripts"],
      env: { npm_config_ignore_scripts: "true" },
    },
    {
      args: ["pnpm", "--dir", web, "import"],
      env: { npm_config_ignore_scripts: "true" },
    },
  ]);
});
