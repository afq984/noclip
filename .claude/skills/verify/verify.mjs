// End to end: the hub and web app built from this checkout, the pinned Claude Code, the installed
// Codex, a stand-in for their APIs, and a real browser, against a long made-up conversation. See SKILL.md.
// Usage: node .claude/skills/verify/verify.mjs [--mib N] [--step FILE]... [--out DIR]
import { execFileSync, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import readline from "node:readline";
import { pathToFileURL } from "node:url";
import { parseArgs } from "node:util";
import { standin } from "./standin.mjs";
import { continueHere, send, steps, until } from "./steps.mjs";

const { values: args } = parseArgs({ options: { mib: { type: "string", default: "190" }, step: { type: "string", multiple: true, default: [] },
  out: { type: "string" } } });
const account = process.env.NOCLIP_VERIFY_ACCOUNT ?? "wh-test-linger@localhost";
const here = import.meta.dirname;
const root = path.resolve(here, "../../..");
const out = path.resolve(args.out ?? fs.mkdtempSync(path.join(os.tmpdir(), "noclip-verify-out.")));
fs.mkdirSync(out, { recursive: true });
const started = Date.now();
const seconds = () => ((Date.now() - started) / 1000).toFixed(1);

// Before the long part: a step that can't be loaded ends the run here.
const own = [];
let withBoxes = false;
for (const file of args.step) {
  const { default: step, minutes, boxes } = await import(pathToFileURL(path.resolve(file)));
  withBoxes ||= Boolean(boxes);
  own.push([path.basename(file), step, minutes]);
}
console.log(`building (${root})`);
function bazel(...a) {
  try {
    return execFileSync("bazel", a, { cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 1 << 26 }).trim();
  } catch (error) {
    console.log(`FAIL  bazel ${a.join(" ")}\n${error.stderr}`);
    process.exit(1);
  }
}
const targets = ["//cmd/noclip", "//web/lit:dist", "//web:node_modules/@playwright/test", "@claude_code_newer_linux_amd64//:claude", "@chromium_linux_amd64//:files"];
bazel("build", ...targets);
const execroot = bazel("info", "execution_root");
const output = (target) => path.resolve(execroot, bazel("cquery", "--output=files", target).split("\n")[0]);
const bin = bazel("info", "bazel-bin");

// What the test account runs is copied where it can read it.
// It's 350 MiB of /tmp, which is memory here: removed however the run ends, and what a run that
// was killed left is removed by the next.
const alive = (pid) => {
  try { return process.kill(pid, 0); } catch (error) { return error.code !== "ESRCH"; }
};
for (const name of fs.readdirSync("/tmp")) {
  const pid = /^noclip-verify-stage\.(\d+)\.\w{6}$/.exec(name)?.[1];
  if (pid && !alive(Number(pid)) && fs.lstatSync(`/tmp/${name}`).uid === process.getuid())
    fs.rmSync(`/tmp/${name}`, { recursive: true, force: true });
}
const stage = fs.mkdtempSync(`/tmp/noclip-verify-stage.${process.pid}.`);
fs.chmodSync(stage, 0o755);
process.on("exit", () => fs.rmSync(stage, { recursive: true, force: true }));
for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"]) process.on(signal, () => process.exit(1));
const copy = (from, name, mode = 0o644) => {
  fs.cpSync(from, path.join(stage, name), { recursive: true, dereference: true });
  if (fs.statSync(path.join(stage, name)).isFile()) fs.chmodSync(path.join(stage, name), mode);
};
copy(path.join(bin, "cmd/noclip/noclip_/noclip"), "noclip", 0o755);
copy(output("@claude_code_newer_linux_amd64//:claude"), "claude", 0o755);
copy(path.join(bin, "web/lit/dist"), "web");
execFileSync("chmod", ["-R", "u+w,a+rX", stage]);
copy(path.join(root, "internal/box/launch/noclip-host.service"), "noclip-host.service");
copy(path.join(root, "internal/box/launch/noclip-box@.service"), "noclip-box@.service");
for (const name of ["account.sh", "conversation.mjs"]) copy(path.join(here, name), name);

const freePort = () => new Promise((done) => {
  const server = net.createServer().listen(0, "127.0.0.1", () => { const { port } = server.address(); server.close(() => done(port)); });
});
/** The way from the browser to the hub, as a reverse proxy would be, so that a step can take the
 * hub out of reach: the browser's own "offline" leaves a service worker's requests alone. */
async function relay(to) {
  const open = new Set();
  let down = false;
  const server = net.createServer((near) => {
    if (down) return void near.destroy();
    const far = net.connect(to, "127.0.0.1");
    for (const socket of [near, far]) {
      open.add(socket);
      socket.on("error", () => {});
      // The hub's side closing ends the browser's, which still gets what hasn't been passed on: a
      // destroy would cut it off.
      socket.on("close", () => { open.delete(socket); if (socket === near) far.destroy(); else near.end(); });
    }
    near.pipe(far).pipe(near);
  });
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  const cut = () => { for (const socket of open) socket.destroy(); };
  return { port: server.address().port, reach: (reachable) => { down = !reachable; if (down) cut(); }, close: () => { cut(); server.close(); } };
}

const api = await standin();
const port = await freePort();
const front = await relay(port);
const sessions = { big: randomUUID(), small: randomUUID() };
let remote, browser, failed = 0, stuck = false, saidNo = false;
/** A step on a page that froze would never end. */
function limited(step, minutes = 2) {
  const ms = minutes * 60_000;
  let timer;
  const late = new Promise((_, fail) => {
    timer = setTimeout(() => { stuck = true; fail(Error(`not done after ${ms / 1000}s`)); }, ms);
  });
  return Promise.race([step, late]).finally(() => clearTimeout(timer));
}
try {
  console.log(`${seconds()}s using ${account}; making a ${args.mib} MiB conversation there`);
  remote = spawn("ssh", ["-o", "BatchMode=yes", "-o", "ServerAliveInterval=10", account,
    `bash ${stage}/account.sh ${stage} ${port} ${api.address().port} ${Number(args.mib)} ${sessions.big} ${sessions.small} ${front.port}${withBoxes ? " boxes" : ""}`]);
  const log = fs.createWriteStream(path.join(out, "account.log"));
  remote.stderr.pipe(log);
  const ready = await new Promise((done, fail) => {
    readline.createInterface({ input: remote.stdout }).on("line", (line) => {
      if (line.startsWith("READY ")) {
        try {
          const said = JSON.parse(line.slice(6));
          if (!said.pair.code) throw Error("no code");
          done(said);
        } catch {
          fail(Error(`the account's script said what can't be read: ${line}`));
        }
      } else if (line.startsWith("FAIL ")) {
        saidNo = true;
        fail(Error(line.slice(5)));
      }
    });
    // Not "exit": what it said last may still be on its way.
    remote.on("close", (status) => fail(Error(`the account's script ended (${status}); see ${out}/account.log`)));
  });

  const { chromium } = await import(pathToFileURL(path.join(bin, "web/node_modules/@playwright/test/index.mjs")));
  browser = await chromium.launch({ executablePath: output("@chromium_linux_amd64//:chrome"), chromiumSandbox: false,
    // As at a desk: scroll bars take their room.
    ignoreDefaultArgs: ["--hide-scrollbars"], proxy: { server: `http://127.0.0.1:${api.address().port}`, bypass: "127.0.0.1" } });
  const desk = { width: 1106, height: 723 };
  // A step opens another tab with `page.context().newPage()`.
  const page = await (await browser.newContext({ viewport: desk, deviceScaleFactor: 1.5, serviceWorkers: "allow" })).newPage();
  page.setDefaultTimeout(15_000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  const url = `http://127.0.0.1:${front.port}`;
  /** What every step gets. `questions` is the number of each made-up conversation's last one. */
  const context = { page, url, sessions, out, questions: { big: ready.big, small: ready.small }, send, until, continueHere, reach: front.reach, asked: api.asked, codex: api.codex, stage, account };
  const all = [...steps.map(([name, step]) => [name, (given) => step({ ...given, code: ready.pair.code })]), ...own];
  for (const [name, step, minutes] of all) {
    const from = Date.now();
    const shot = path.join(out, `${name.replace(/\W+/g, "-")}.png`);
    try {
      errors.length = 0;
      front.reach(true);
      // Every step begins at a desk's size, whatever the last one left.
      await limited(page.setViewportSize(desk).then(() => step(context)), minutes);
      if (errors.length) throw Error(`page error: ${errors[0]}`);
      console.log(`ok    ${name} (${((Date.now() - from) / 1000).toFixed(1)}s)`);
    } catch (error) {
      failed++;
      console.log(`FAIL  ${name} (${((Date.now() - from) / 1000).toFixed(1)}s): ${String(error.message ?? error).split("\n")[0]}\n      ${shot}`);
    }
    await page.screenshot({ path: shot }).catch(() => {});
    // Unpaired, nothing after it can work, and a step that never ended is still at the page.
    if (failed && (name === "pair" || stuck)) break;
  }
} catch (error) {
  failed++;
  console.log(`FAIL  ${error.message}`);
} finally {
  await browser?.close().catch(() => {});
  if (remote && remote.exitCode === null && remote.signalCode === null) {
    const ended = new Promise((done) => remote.once("close", done));
    remote.stdin.end();
    await ended;
  }
  // Killed or broken off, it hasn't tidied: the run doesn't count as one that left nothing.
  // One that said why it stopped has tidied itself, or touched nothing.
  if (remote && remote.exitCode !== 0 && !saidNo) {
    failed++;
    console.log(`FAIL  the account's script ended with ${remote.exitCode ?? remote.signalCode}: the next run removes what it left; see ${out}/account.log`);
  }
  api.closeAllConnections();
  api.close();
  front.close();
}
console.log(`${failed ? `FAILED: ${failed}` : "PASSED"} in ${seconds()}s. Screenshots and the hub's log: ${out}`);
process.exit(failed ? 1 : 0);
