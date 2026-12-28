// Starts the end to end test (inside.mjs) where nothing of whoever runs it can be reached. The
// test runs as the user's own account, where their noclip may run: in here there is no /run (so
// no user manager, no bus and no runtime folder), no home but Bazel's cache, a /tmp of its own,
// no network but loopback, and `systemctl` is the stand-in wherever it stood. The processes are
// in a namespace of their own: when this one ends, however it ends, all of them do. The pinned
// Codex stands where noclip starts it from, whether or not this computer has one.
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { parseArgs } from "node:util";

const here = import.meta.dirname;
const { homedir, uid } = os.userInfo();
// What Bazel brings. Without one the test fails: no step is skipped for it.
const file = (name) => {
  if (process.env[name] && fs.existsSync(process.env[name])) return path.resolve(process.env[name]);
  console.log(`FAIL  the test needs ${name}: there is no ${process.env[name] ?? "such setting"}`);
  process.exit(1);
};
const standin = path.join(here, "systemctl.sh");
// Where a run's things are, in the test's own /tmp. Short: sockets are below it, and a socket's
// path has 107 bytes.
const root = "/tmp/nv";
const shards = Number(process.env.TEST_TOTAL_SHARDS ?? 1);
if (shards > 1) fs.writeFileSync(process.env.TEST_SHARD_STATUS_FILE, "");
const out = path.resolve(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? fs.mkdtempSync(path.join(os.tmpdir(), "noclip-verify-out.")));
fs.mkdirSync(out, { recursive: true });

const args = ["--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
  "--uid", String(uid), "--gid", String(os.userInfo().gid),
  "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/run", "--tmpfs", "/tmp", "--tmpfs", "/var/tmp",
  "--tmpfs", homedir];
// Back in sight: what the test is made of, which Bazel keeps in its cache, and where it writes.
const cache = path.join(homedir, ".cache/bazel");
if (fs.existsSync(cache)) args.push("--ro-bind", cache, cache);
args.push("--bind", out, out);
// Steps to try by themselves, `--step` with a name or a file of one's own: the file comes along.
const { values: asked } = parseArgs({ options: { step: { type: "string", multiple: true, default: [] }, mib: { type: "string" } } });
const chosen = asked.step.map((step) => {
  if (!step.endsWith(".mjs")) return step;
  const found = path.resolve(process.env.BUILD_WORKING_DIRECTORY ?? ".", step);
  if (!fs.existsSync(found)) {
    console.log(`FAIL  there is no step file ${found}`);
    process.exit(1);
  }
  args.push("--ro-bind", found, found);
  return found;
});
// The stand-in in the real one's place, and nothing in the place of what else talks to systemd.
for (const [name, instead] of [["systemctl", standin], ["systemd-run", "/usr/bin/false"], ["busctl", "/usr/bin/false"],
  ["loginctl", "/usr/bin/false"], ["journalctl", "/usr/bin/false"]]) {
  if (fs.existsSync(`/usr/bin/${name}`)) args.push("--ro-bind", instead, fs.realpathSync(`/usr/bin/${name}`));
}
const home = `${root}/home`, run = `${root}/run`, tools = `${root}/tools`;
const env = {
  HOME: home, XDG_CONFIG_HOME: `${home}/.config`, XDG_DATA_HOME: `${home}/.local/share`, XDG_STATE_HOME: `${home}/.local/state`,
  XDG_CACHE_HOME: `${home}/.cache`, XDG_RUNTIME_DIR: run, DBUS_SESSION_BUS_ADDRESS: `unix:path=${run}/no-bus`, TMPDIR: root,
  PATH: `${tools}:${home}/.local/bin:/usr/local/bin:/usr/bin:/bin`, NOCLIP_UNITS: `${root}/units`,
  NOCLIP_REAL_HOME: homedir, NOCLIP_REAL_UID: String(uid), NOCLIP_OUT: out, NOCLIP_ROOT: root,
  NOCLIP_BIN: file("NOCLIP_BIN"), NOCLIP_CLAUDE: file("NOCLIP_CLAUDE"), NOCLIP_CODEX: file("NOCLIP_CODEX"), NOCLIP_AGY: file("NOCLIP_AGY"),
  NOCLIP_CHROMIUM_BIN: file("NOCLIP_CHROMIUM_BIN"), NOCLIP_WEB_DIST: file("NOCLIP_WEB_DIST"),
  TEST_TOTAL_SHARDS: String(shards), TEST_SHARD_INDEX: process.env.TEST_SHARD_INDEX ?? "0",
  // rules_js's `node` is a script, which these lead to the pinned one.
  ...Object.fromEntries(Object.entries(process.env).filter(([name]) => name.startsWith("JS_BINARY__"))),
};
args.push("--clearenv", ...Object.entries(env).flatMap(([name, value]) => ["--setenv", name, value]),
  process.execPath, path.join(here, "inside.mjs"), ...chosen.flatMap((step) => ["--step", step]),
  ...(asked.mib ? ["--mib", asked.mib] : []));
// A level above the sandbox, which the test can't change:
// The network, its own, with loopback and one interface that leads nowhere, as with loopback
// alone Chromium holds itself offline.
// Codex, at /usr/bin/codex and /usr/lib/openai-codex as its package installs it: noclip starts
// that path only. Overlays put the two names there where the computer has none.
const above = `set -e
ip link set lo up
ip link add verify0 type dummy
ip addr add 192.0.2.1/24 dev verify0
ip link set verify0 up
mount -t tmpfs none /mnt
mkdir -p /mnt/bin /mnt/lib/openai-codex
ln -s ../lib/openai-codex/bin/codex /mnt/bin/codex
mount -t overlay overlay -o lowerdir=/mnt/bin:/usr/bin /usr/bin
mount -t overlay overlay -o lowerdir=/mnt/lib:/usr/lib /usr/lib
mount --bind "$1" /usr/lib/openai-codex
shift
exec /usr/bin/bwrap "$@"`;
const codex = path.dirname(path.dirname(fs.realpathSync(file("NOCLIP_CODEX"))));
const jail = spawn("/usr/bin/unshare", ["--user", "--map-root-user", "--net", "--mount", "/bin/bash", "-c", above,
  "bash", codex, ...args], { stdio: "inherit", env: { ...process.env, PATH: "/usr/bin:/bin:/usr/sbin:/sbin" } });
jail.on("error", (error) => { console.log(`FAIL  the test needs /usr/bin/unshare: ${error.message}`); process.exit(1); });
jail.on("exit", (code) => process.exit(code ?? 1));
