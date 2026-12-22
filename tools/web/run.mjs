// A writable copy lets the scripts keep their ordinary relative paths.
import { cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";
import { spawn, spawnSync } from "node:child_process";
import { createRequire } from "node:module";

const [mode, app = "lit", output] = process.argv.slice(2);
const source = resolve("web");
const dist = process.env.NOCLIP_WEB_DIST && resolve(process.env.NOCLIP_WEB_DIST);
const litDist = process.env.NOCLIP_LIT_DIST && resolve(process.env.NOCLIP_LIT_DIST);
const chromium = process.env.NOCLIP_CHROMIUM_BIN && resolve(process.env.NOCLIP_CHROMIUM_BIN);
const hub = process.env.NOCLIP_BIN && resolve(process.env.NOCLIP_BIN);
const verifier = process.env.NOCLIP_SIGNATURE_VERIFIER && resolve(process.env.NOCLIP_SIGNATURE_VERIFIER);
const destination = output && resolve(output);
const scratch = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "web-"));
// Chromium's SingletonSocket also needs a short path, independent of its cache.
const socketTmp = chromium ? mkdtempSync("/tmp/hbw-") : undefined;
const work = join(scratch, "web");
let child;
// Materialize tree-artifact runfiles; the server rejects links outside its root.
function copyAssets(from, to) {
  mkdirSync(to, { recursive: true });
  for (const name of readdirSync(from)) {
    const input = join(from, name), output = join(to, name);
    if (statSync(input).isDirectory()) copyAssets(input, output);
    else writeFileSync(output, readFileSync(input));
  }
}
function killChild() {
  if (child?.pid) {
    try { process.kill(-child.pid, "SIGKILL"); } catch (error) {
      if (error.code !== "ESRCH") throw error;
    }
  }
}
function removeScratch() {
  rmSync(scratch, { recursive: true, force: true });
  if (socketTmp) rmSync(socketTmp, { recursive: true, force: true });
}
for (const signal of ["SIGTERM", "SIGINT"]) process.on(signal, () => {
  // Let Playwright close its detached browser processes before the forced kill.
  if (child?.pid) {
    try { process.kill(-child.pid, "SIGTERM"); } catch {}
    setTimeout(() => { killChild(); removeScratch(); process.exit(1); }, 5000).unref();
  } else {
    removeScratch();
    process.exit(1);
  }
});
async function run(script, args = []) {
  child = spawn(process.execPath, [script, ...args], { cwd: work, env: process.env, stdio: "inherit", detached: true });
  try {
    const code = await new Promise((yes, no) => {
      child.once("error", no);
      child.once("exit", (status, signal) => signal ? no(Error(`Script killed by ${signal}`)) : yes(status));
    });
    if (code !== 0) throw Error(`${script} exited ${code}`);
  } finally { killChild(); child = undefined; }
}
try {
  for (const key of Object.keys(process.env)) if (key.startsWith("HERDR_")) delete process.env[key];
  for (const key of ["HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "PLAYWRIGHT_BROWSERS_PATH"]) {
    process.env[key] = join(scratch, key.toLowerCase());
    mkdirSync(process.env[key], { recursive: true, mode: 0o700 });
  }
  process.env.TMPDIR = socketTmp ?? scratch;
  process.env.PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD = "1";
  process.env.APP_DIR = app;
  cpSync(source, work, { recursive: true, dereference: true,
    filter: path => !["node_modules", "dist", "results", "test-results"].includes(basename(path)) });
  if (mode === "acceptance" || mode === "keys" || mode === "server") {
    const policy = "internal/hub/api/csp.txt";
    mkdirSync(join(scratch, dirname(policy)), { recursive: true });
    writeFileSync(join(scratch, policy), readFileSync(policy));
  }
  // rules_js supplies a pnpm-layout graph. Link direct packages into the copy,
  // and materialize their CLI shims for scripts that use node_modules/.bin.
  const modules = join(work, "node_modules");
  mkdirSync(join(modules, ".bin"), { recursive: true });
  const bins = join(scratch, "bin");
  mkdirSync(bins);
  symlinkSync(process.execPath, join(bins, "node"));
  const quote = value => "'" + value.replaceAll("'", "'\\''") + "'";
  if (verifier) process.env.NOCLIP_SIGNATURE_VERIFIER = verifier;
  for (const entry of readdirSync(join(source, "node_modules"))) {
    if (entry === ".bin") continue;
    symlinkSync(join(source, "node_modules", entry), join(modules, entry));
    const packages = entry.startsWith("@")
      ? readdirSync(join(modules, entry)).map(name => `${entry}/${name}`) : [entry];
    for (const name of packages) {
      const manifest = join(modules, name, "package.json");
      if (!existsSync(manifest)) continue;
      const pkg = JSON.parse(readFileSync(manifest));
      const entries = typeof pkg.bin === "string" ? { [basename(name)]: pkg.bin } : pkg.bin ?? {};
      for (const [command, path] of Object.entries(entries)) {
        const shim = `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(modules, name, path))} "$@"\n`;
        writeFileSync(join(modules, ".bin", command), shim, { mode: 0o755 });
      }
    }
  }
  process.env.PATH = `${bins}:${join(modules, ".bin")}:${process.env.PATH}`;
  if (chromium) {
    const check = spawnSync("ldd", [chromium], { encoding: "utf8" });
    if (check.error) throw Error(`Browser tests require ldd to check Chromium's host libraries: ${check.error.message}`);
    const missing = (check.stdout + check.stderr).split("\n").filter(line => line.includes("not found"));
    if (missing.length || check.status !== 0)
      throw Error(`Chromium host shared libraries are missing (see docs/build.md):\n${missing.length ? missing.join("\n") : check.stdout + check.stderr}`);
    const requireTest = createRequire(realpathSync(join(modules, "@playwright/test/package.json")));
    const requirePlaywright = createRequire(requireTest.resolve("playwright/package.json"));
    const browserManifest = JSON.parse(readFileSync(join(dirname(requirePlaywright.resolve("playwright-core/package.json")), "browsers.json")));
    const expected = browserManifest.browsers.find(browser => browser.name === "chromium").browserVersion;
    const version = spawnSync(chromium, ["--version"], { encoding: "utf8" });
    if (!version.stdout?.includes(expected)) throw Error(`Update the Chromium archive pin in MODULE.bazel: Playwright expects ${expected}, got ${version.stdout || version.stderr}`);
    process.env.NOCLIP_CHROMIUM_BIN = chromium;
  }
  if (dist) copyAssets(dist, join(work, mode === "client-e2e" ? "client" : app, "dist"));
  if (litDist) copyAssets(litDist, join(work, "lit", "dist"));
  if (hub) process.env.NOCLIP_BIN = hub;
  switch (mode) {
    case "build":
      await run("scripts/build.mjs");
      copyAssets(join(work, app, "dist"), destination);
      break;
    case "typecheck": await run("scripts/typecheck.mjs"); break;
    case "unit":
    case "lit-unit":
      process.env.TEST_DIRS = mode === "unit" ? "shared:client" : app;
      await run("scripts/test.mjs");
      break;
    case "server": await run("scripts/server.test.mjs", []); break;
    case "acceptance":
    case "keys": {
      // Keep the listener until Playwright exits. PORT can reserve a workspace port, and then
      // one more for each further shard.
      const { serve } = await import(join(work, "scripts/server.mjs"));
      // The acceptance server opts in to the boxes preview, as its own server does.
      // A sharded Bazel test is several of these processes at once. Each runs its share of the
      // cases, and touches the status file to tell Bazel that it does.
      const shards = Number(process.env.TEST_TOTAL_SHARDS ?? 1), shard = Number(process.env.TEST_SHARD_INDEX ?? 0);
      if (shards > 1) writeFileSync(process.env.TEST_SHARD_STATUS_FILE, "");
      const port = process.env.PORT ? Number(process.env.PORT) + shard : 0;
      const server = await serve(join(work, app, "dist"), port, { preview: true });
      process.env.NOCLIP_WEB_URL = server.url;
      process.env.APP_DIR = `${app}/dist`;
      process.env.NOCLIP_SUITE = mode;
      try { await run("node_modules/@playwright/test/cli.js", ["test", ...(shards > 1 ? [`--shard=${shard + 1}/${shards}`] : [])]); }
      finally { await server.close(); }
      break;
    }
    case "client-e2e":
      // The fixture's Unix admin socket must stay below sockaddr_un's 108 bytes.
      process.env.NOCLIP_TEST_SOCKET_ROOT = socketTmp;
      await run("node_modules/@playwright/test/cli.js", ["test", "--config", "client/e2e.config.ts"]);
      break;
    default: throw Error(`Unknown web workflow ${mode}`);
  }
} finally {
  killChild();
  // Preserve Playwright reports/traces on failures in Bazel's declared test outputs.
  if (process.env.TEST_UNDECLARED_OUTPUTS_DIR) {
    for (const dir of ["results", "test-results"]) if (existsSync(join(work, dir)))
      cpSync(join(work, dir), join(process.env.TEST_UNDECLARED_OUTPUTS_DIR, dir), { recursive: true });
  }
  removeScratch();
}
