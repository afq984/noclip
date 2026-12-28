// The stand-in for systemctl (systemctl.sh): the three things it does to its one unit, what it
// refuses, and that a stop ends what a start began and nothing else.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";

const standin = path.join(import.meta.dirname, "systemctl.sh");
const dir = fs.mkdtempSync(path.join(process.env.TEST_TMPDIR ?? os.tmpdir(), "systemctl."));
// In noclip's place: a process with one of its own, both named in a file.
const program = path.join(dir, "noclip");
fs.writeFileSync(program, `#!/bin/sh\nsleep 100 &\necho $$ $! >"${dir}/pids"\nwait\n`, { mode: 0o700 });
const env = { ...process.env, HOME: dir, XDG_CONFIG_HOME: dir, XDG_DATA_HOME: dir, XDG_STATE_HOME: dir, XDG_CACHE_HOME: dir,
  XDG_RUNTIME_DIR: dir, NOCLIP_UNITS: dir, NOCLIP_BIN: program };
const run = (...args) => spawnSync("/bin/sh", [standin, ...args], { env, encoding: "utf8", timeout: 10_000 });
const unit = "noclip-host.service";
const state = () => Object.fromEntries(run("--user", "show", unit).stdout.trim().split("\n").map((line) => line.split("=")));
const alive = (pid) => {
  try { return !/\) Z /.test(fs.readFileSync(`/proc/${pid}/stat`, "utf8")); } catch { return false; }
};
const until = async (check) => {
  for (let i = 0; !check(); i++) {
    if (i > 200) throw Error("it didn't happen");
    await new Promise((done) => setTimeout(done, 25));
  }
};
const started = async () => {
  fs.rmSync(`${dir}/pids`, { force: true });
  assert.equal(run("--user", "start", unit).status, 0);
  await until(() => fs.existsSync(`${dir}/pids`) && fs.readFileSync(`${dir}/pids`, "utf8").endsWith("\n"));
  return fs.readFileSync(`${dir}/pids`, "utf8").trim().split(" ").map(Number);
};

test.after(() => run("--user", "stop", unit));

test("it refuses what it doesn't know, and notes it", () => {
  const asked = [["--user", "restart", unit], ["--user", "daemon-reload"], ["--user", "stop", "noclip.service"],
    ["--system", "stop", unit], ["stop", unit], ["--user", "kill", unit]];
  for (const args of asked) {
    const got = run(...args);
    assert.equal(got.status, 1, args.join(" "));
    assert.match(got.stderr, /refuses/);
  }
  assert.equal(fs.readFileSync(`${dir}/refused`, "utf8"), asked.map((args) => `${args.join(" ")}\n`).join(""));
});

test("start, show and stop, with what the program started", async () => {
  assert.equal(state().ActiveState, "inactive");
  const pids = await started();
  assert.equal(state().ActiveState, "active");
  const id = state().InvocationID;
  assert.equal(run("--user", "start", unit).status, 0);
  assert.equal(state().InvocationID, id, "a second start began another");
  assert.equal(run("--user", "stop", unit).status, 0);
  await until(() => !pids.some(alive));
  assert.equal(state().ActiveState, "inactive");
});

test("a stop leaves a process that has the recorded number and another start time", async () => {
  const other = spawn("/bin/sleep", ["100"], { detached: true, stdio: "ignore" });
  try {
    fs.writeFileSync(`${dir}/pid`, `${other.pid} 1\n`);
    assert.equal(state().ActiveState, "inactive");
    assert.equal(run("--user", "stop", unit).status, 0);
    assert.ok(alive(other.pid));
  } finally {
    other.kill("SIGKILL");
  }
});
