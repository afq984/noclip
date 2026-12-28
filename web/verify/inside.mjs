// The end to end test: the hub and web app of this checkout, the pinned Claude Code, Codex, Antigravity
// and Chromium, a stand-in for their APIs, and the steps of .claude/skills/verify/steps.mjs and of
// steps/ in the browser, against a long made-up conversation. A stand-in for systemctl runs the host agents
// (systemctl.sh). jail.mjs starts this where nothing of the user's can be reached; screenshots
// and the logs are in the test's outputs.
// Not shown by it: real systemd units, linger, setup, update and going back, and the real APIs.
// Steps of your own (`--step`) run through verify.mjs, on the test account.
import { execFileSync, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { parseArgs } from "node:util";
import { chromium } from "@playwright/test";
import { standin } from "../../.claude/skills/verify/standin.mjs";
import { continueHere, send, steps, until } from "../../.claude/skills/verify/steps.mjs";

const here = import.meta.dirname;
const { NOCLIP_ROOT: root, NOCLIP_OUT: out, NOCLIP_REAL_HOME: realHome, NOCLIP_REAL_UID: uid, NOCLIP_BIN: noclip,
  NOCLIP_CLAUDE: claude, NOCLIP_AGY: agy, NOCLIP_CODEX: codexBin, NOCLIP_CHROMIUM_BIN: chrome, NOCLIP_WEB_DIST: dist } = process.env;

// Before anything is started: nothing of the user's may be in reach.
async function reached() {
  const wrong = [];
  for (const name of ["HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR", "TMPDIR"])
    if (!root || !process.env[name]?.startsWith(root)) wrong.push(`${name} isn't in the run's folder`);
  const connects = (socket) => new Promise((done) => {
    const c = net.connect(socket, () => { c.destroy(); done(true); });
    c.on("error", (error) => done(error.code !== "ENOENT"));
  });
  for (const socket of [`/run/user/${uid}/bus`, `/run/user/${uid}/systemd/private`, "/run/dbus/system_bus_socket", "/run/systemd/private"])
    if (await connects(socket)) wrong.push(`${socket} can be reached`);
  for (const folder of [`/run/user/${uid}`, `${realHome}/.config`, `${realHome}/.local`, `${realHome}/.claude`, `${realHome}/.codex`, `${realHome}/.gemini`, `${realHome}/.ssh`])
    if (fs.existsSync(folder)) wrong.push(`${folder} is there`);
  const ours = fs.readFileSync(path.join(here, "systemctl.sh"), "utf8");
  for (const folder of ["/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"]) {
    const found = `${folder}/systemctl`;
    if (fs.existsSync(found) && fs.readFileSync(found, "utf8") !== ours) wrong.push(`${found} is not the stand-in`);
  }
  const links = Object.keys(os.networkInterfaces()).filter((name) => name !== "lo" && name !== "verify0");
  if (links.length) wrong.push(`the network is in reach: ${links.join(", ")}`);
  if (!fs.readFileSync("/proc/1/cmdline", "utf8").includes("bwrap")) wrong.push("the processes aren't in a namespace of their own");
  // The path noclip starts (internal/box/harness).
  const [there, pinned] = ["/usr/bin/codex", codexBin].map((file) => fs.statSync(file, { throwIfNoEntry: false }));
  if (!pinned || there?.ino !== pinned.ino || there?.dev !== pinned.dev) wrong.push("/usr/bin/codex isn't the pinned Codex");
  return wrong;
}
const wrong = await reached();
if (wrong.length) {
  console.log(`FAIL  the test's sandbox isn't as it should be, so it starts nothing:\n      ${wrong.join("\n      ")}`);
  process.exit(1);
}

// Every step: the built-in ones, and one for each file of steps/, by the file's name. `fresh` asks
// for a hub where no agent has run, and `minutes` is how long it may take where that isn't two.
const all = new Map(steps.map(([name, run]) => [name, { name, run }]));
async function load(file) {
  const { default: run, fresh, minutes, boxes } = await import(pathToFileURL(file));
  const name = path.basename(file, ".mjs");
  if (boxes) throw Error(`${name} needs boxes, which only the trial on a test account has`);
  return { name, run, fresh, minutes };
}
for (const file of fs.readdirSync(path.join(here, "steps")).sort()) {
  const step = await load(path.join(here, "steps", file));
  all.set(step.name, step);
}
// What each shard runs, after pairing. A step stands in one of them: a new one that doesn't
// fails the test. Only the first makes the long conversation; the others' is short. `goOn`: the
// steps begin after an agent has been in the "work" folder, as New agent offers it only then.
const parts = [
  { mib: 190, steps: ["continue the long conversation", "send in it", "load earlier, five pages", "reload",
    "Reload, in the app: draft and page back, without the hub, and into a newer build", "phone width, in the long conversation"] },
  { mib: 1, steps: ["back to the first message, while the agent writes", "a new agent runs a command",
    "subagents and a command are listed until they end, and a subagent's conversation opens"] },
  { mib: 1, goOn: true, steps: ["a Codex agent and a Claude Code agent start each other, and hear the last message",
    "an Antigravity agent starts another, asks, is answered and interrupted, and goes on"] },
  { mib: 1, goOn: true, steps: ["first-message", "quote", "comments"] },
  { mib: 1, goOn: true, steps: ["reports", "pictures"] },
  { mib: 1, goOn: true, steps: ["new-agent-picker", "model-start", "commands", "file-links", "interrupted"] },
  { mib: 1, goOn: true, steps: ["clear"] },
];
const placed = parts.flatMap((p) => p.steps);
const unplaced = [...all.keys()].filter((name) => name !== "pair" && !placed.includes(name));
const unknown = placed.filter((name) => !all.has(name));
if (unplaced.length || unknown.length) throw Error(`no shard runs ${unplaced.join(", ")}; there is no step ${unknown.join(", ")}`);
const shards = Number(process.env.TEST_TOTAL_SHARDS), shard = Number(process.env.TEST_SHARD_INDEX);
if (shards > 1 && shards !== parts.length) throw Error(`shard_count is ${shards}, and there are ${parts.length} parts`);
// `--step NAME` or `--step FILE`, any number of them: those alone, in that order, after pairing.
const { values: args } = parseArgs({ options: { step: { type: "string", multiple: true, default: [] }, mib: { type: "string" } } });
if (args.step.length && shard > 0) process.exit(0);
const chosen = [];
for (const step of args.step) {
  if (step.endsWith(".mjs")) {
    const own = await load(step);
    all.set(own.name, own);
    chosen.push(own.name);
  } else if (all.has(step)) chosen.push(step);
  else throw Error(`there is no step ${step}; there are: ${[...all.keys()].join(", ")}`);
}
// The long conversation is made for the steps that are about it.
const mine = chosen.length ? [{ mib: Number(args.mib ?? (chosen.some((name) => parts[0].steps.includes(name)) ? parts[0].mib : 1)), goOn: true, steps: chosen }]
  : shards > 1 ? [parts[shard]] : parts;
const goOn = { name: "go on with the short conversation", run: ({ page, url, sessions }) => continueHere(page, url, sessions.small) };
// Fresh steps go before anything runs an agent: before every other part, where one hub runs several.
const fresh = mine.flatMap((p) => p.steps).map((name) => all.get(name)).filter((s) => s.fresh);
const todo = [all.get("pair"), ...fresh, ...mine.flatMap((p) => {
  const own = p.steps.map((name) => all.get(name)).filter((s) => !s.fresh);
  return [...(p.goOn ? [goOn] : []), ...own];
})];
const mib = Math.max(...mine.map((p) => p.mib));

const home = process.env.HOME, stage = path.join(root, "stage"), units = process.env.NOCLIP_UNITS;
for (const dir of [stage, units, `${root}/tools`, process.env.XDG_RUNTIME_DIR]) fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
// Writable, and no links: a step makes a newer build of it.
const copy = (from, to) => {
  fs.mkdirSync(to, { recursive: true });
  for (const name of fs.readdirSync(from)) {
    const input = path.join(from, name), output = path.join(to, name);
    if (fs.statSync(input).isDirectory()) copy(input, output);
    else fs.writeFileSync(output, fs.readFileSync(input));
  }
};
copy(dist, path.join(stage, "web"));
// For a host without a systemctl to put the stand-in over.
fs.copyFileSync(path.join(here, "systemctl.sh"), `${root}/tools/systemctl`);
fs.chmodSync(`${root}/tools/systemctl`, 0o700);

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
  const reach = (reachable) => { down = !reachable; if (down) for (const socket of open) socket.destroy(); };
  return { port: server.address().port, reach };
}

console.log(execFileSync("/usr/bin/codex", ["--version"], { encoding: "utf8" }).trim());
const api = await standin();
const port = await freePort();
const front = await relay(port);
const sessions = { big: randomUUID(), small: randomUUID() };
const env = process.env;
const [big, small] = execFileSync("bash", [path.join(here, "home.sh"), home, path.join(stage, "web"), claude, agy, process.execPath,
  path.join(here, "../../.claude/skills/verify/conversation.mjs"), String(api.address().port), `127.0.0.1:${port}`,
  String(front.port), String(mib), sessions.big, sessions.small], { encoding: "utf8" }).trim().split(" ").map(Number);

const log = fs.openSync(path.join(out, "hub.log"), "w");
const hub = spawn(noclip, ["serve"], { cwd: home, env, stdio: ["ignore", log, log] });
let browser, failed = 1, stuck = false;
try {
  const code = await until("the hub didn't start", () => {
    if (hub.exitCode !== null) throw Error(`the hub ended with ${hub.exitCode}`);
    try {
      return JSON.parse(execFileSync(noclip, ["pair"], { env, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] }).split("\n")[0]).code;
    } catch {
      return false;
    }
  }, 30_000);
  browser = await chromium.launch({ executablePath: chrome, chromiumSandbox: false,
    // As at a desk: scroll bars take their room.
    ignoreDefaultArgs: ["--hide-scrollbars"], proxy: { server: `http://127.0.0.1:${api.address().port}`, bypass: "127.0.0.1" } });
  const desk = { width: 1106, height: 723 };
  // A step opens another tab with `page.context().newPage()`.
  const page = await (await browser.newContext({ viewport: desk, deviceScaleFactor: 1.5, serviceWorkers: "allow" })).newPage();
  page.setDefaultTimeout(15_000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  /** What every step gets. `questions` is the number of each made-up conversation's last one. */
  const context = { page, url: `http://127.0.0.1:${front.port}`, sessions, out, questions: { big, small }, send, until, continueHere,
    reach: front.reach, asked: api.asked, codex: api.codex, stage,
    // Steps that ask for a `fresh` hub get one.
    freshHub: true };
  /** The page of another paired device: a tab of this one would share what the hub allows a device. */
  context.device = async () => {
    const other = await (await browser.newContext({ viewport: desk, deviceScaleFactor: 1.5, serviceWorkers: "allow" })).newPage();
    other.setDefaultTimeout(15_000);
    other.on("pageerror", (error) => errors.push(String(error)));
    const code = JSON.parse(execFileSync(noclip, ["pair"], { env, encoding: "utf8" }).split("\n")[0]).code;
    await all.get("pair").run({ page: other, url: context.url, code });
    return other;
  };
  failed = 0;
  for (const { name, run, minutes = 2 } of todo) {
    const from = Date.now();
    const shot = path.join(out, `${name.replace(/\W+/g, "-")}.png`);
    let timer;
    // A step on a page that froze would never end.
    const late = new Promise((_, fail) => { timer = setTimeout(() => { stuck = true; fail(Error(`not done after ${minutes * 60}s`)); }, minutes * 60_000); });
    try {
      errors.length = 0;
      front.reach(true);
      // Every step begins at a desk's size, whatever the last one left.
      await Promise.race([page.setViewportSize(desk).then(() => run({ ...context, code })), late]);
      if (errors.length) throw Error(`page error: ${errors[0]}`);
      console.log(`ok    ${name} (${((Date.now() - from) / 1000).toFixed(1)}s)`);
    } catch (error) {
      failed++;
      console.log(`FAIL  ${name} (${((Date.now() - from) / 1000).toFixed(1)}s): ${String(error.message ?? error).split("\n")[0]}\n      ${shot}`);
    } finally {
      clearTimeout(timer);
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
}
if (fs.existsSync(`${units}/refused`)) {
  failed++;
  console.log(`FAIL  the stand-in for systemctl was asked for what it doesn't do: ${fs.readFileSync(`${units}/refused`, "utf8")}`);
}
if (fs.existsSync(`${units}/host.log`)) fs.copyFileSync(`${units}/host.log`, path.join(out, "host.log"));
if (failed) console.log(`FAILED: ${failed}. Screenshots and the logs are in the test's outputs.`);
// The hub, the agents and /tmp go with the namespace.
process.exit(failed ? 1 : 0);
