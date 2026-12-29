// Bind mounts with a real container box, at a phone's and a desk's size: New box with folders, the
// refusals, what a real Claude Code's box can read and write before and after a restart, and that
// no line on screen says less than the box has. What the box has is read from the agent's own
// namespaces. Claude Code runs without a login, with every address it could call dead: a box
// reaches no stand-in. A screenshot of each stage is in the run's folder, `bind-mounts-*.png`.
import { execFileSync } from "node:child_process";

export const boxes = true;
export const minutes = 12;

const sizes = [
  { size: "phone", viewport: { width: 390, height: 844 } },
  { size: "desk", viewport: { width: 1106, height: 723 } },
];

export default async ({ page, url, out, until, account, stage }) => {
  // Everything done there is done in this run's folder and to the units of its boxes.
  const there = (script, ...args) =>
    execFileSync("ssh", ["-o", "BatchMode=yes", account, "bash", "-s", "--", ...args], {
      encoding: "utf8",
      maxBuffer: 1 << 24,
      input: `set -eu
export XDG_RUNTIME_DIR=/run/user/$(id -u)
run=$(echo "$HOME"/noclip-verify.??????)
[ -d "$run" ] || { echo "not one run: $run" >&2; exit 1; }
home=$run/home
${script}`,
    }).trim();
  const home = there(`echo "$home"`);

  // Claude Code inside a box: the real one, beside the wrapper that names dead addresses.
  there(`v=$home/.local/share/claude/versions
cp "${stage}/claude" "$v/real"
cat >"$v/verify" <<W
#!/bin/sh
export ANTHROPIC_BASE_URL=http://127.0.0.1:9 ANTHROPIC_API_KEY=noclip-verify-dummy HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1
exec $home/.local/share/claude/versions/real "\\$@"
W
chmod 700 "$v/verify" "$v/real"`);

  const faults = [];
  const expect = (what, ok, got) => {
    if (ok) return;
    const fault = `${what}: ${JSON.stringify(got)}`;
    faults.push(fault);
    console.log(`      WRONG ${fault}`);
  };
  const note = (words) => console.log(`      ${words}`);
  const pause = (ms = 700) => page.waitForTimeout(ms);
  const flat = (words) => words.replace(/\s+/g, " ").trim();
  const text = async (locator) => ((await locator.count()) ? flat(await locator.first().innerText()) : "");

  for (const { size, viewport } of sizes) {
    const name = `mounts-${size}`;
    const folder = (leaf) => `~/mounts-${size}/${leaf}`;
    let n = 0;
    const shot = async (what) => {
      await pause(400);
      await page.screenshot({ path: `${out}/bind-mounts-${size}-${String(++n).padStart(2, "0")}-${what}.png` });
    };
    there(`d=$home/mounts-$1
mkdir -p "$d/ro/sub" "$d/rw" "$d/later" "$d/vanishes" "$d/gone" "$home/.ssh"
echo original >"$d/ro/readme"; echo original >"$d/rw/readme"; echo original >"$d/later/readme"`, size);
    await page.setViewportSize(viewport);
    note(`${size}:`);

    /** The picker, from a sheet with "Add folder…", at a typed path. */
    const picker = async (sheet, path) => {
      await sheet.getByRole("button", { name: "Add folder…" }).click();
      const picking = page.getByRole("dialog", { name: "Add folder" });
      await picking.waitFor();
      await pause();
      await picking.getByRole("button", { name: "Type a path" }).click();
      await picking.getByLabel("Path", { exact: true }).fill(path);
      await picking.getByLabel("Path", { exact: true }).press("Enter");
      // Or the list itself says why it won't go there.
      await until(`the picker isn't at ${path}`, async () =>
        (await picking.getByRole("alert").count()) > 0 || picking.getByRole("button", { name: `Add ${path}`, exact: true }).isEnabled(), 10_000);
      await pause();
      return picking;
    };
    const add = async (sheet, path, write = false) => {
      const picking = await picker(sheet, path);
      if (write) await picking.getByLabel("Read-write").check();
      await picking.getByRole("button", { name: `Add ${path}`, exact: true }).click();
      await until(`${path} wasn't taken: ${await text(picking.getByRole("alert"))}`, async () => !(await picking.count()), 10_000);
      await pause();
    };
    const refused = async (sheet, path, words, picture) => {
      const picking = await picker(sheet, path);
      if (!(await picking.getByRole("alert").count()))
        await picking.getByRole("button", { name: `Add ${path}`, exact: true }).click();
      await until(`${path} was taken`, async () => (await picking.getByRole("alert").count()) > 0, 10_000);
      const said = await text(picking.getByRole("alert"));
      note(`refused ${path}: ${said}`);
      expect(`the words for ${path}`, words.test(said), said);
      if (picture) await shot(picture);
      await picking.getByRole("button", { name: "Close dialog" }).click();
      await pause();
    };

    // New box with folders, and what it won't take.
    await page.goto(url);
    await page.getByRole("button", { name: "New box" }).click();
    const newBox = page.getByRole("dialog", { name: "New box" });
    await newBox.getByLabel("Name").fill(name);
    const codex = newBox.getByRole("checkbox", { name: /codex/i });
    if (await codex.count()) await codex.uncheck();
    await pause();
    await add(newBox, folder("ro"));
    await add(newBox, folder("rw"), true);
    await refused(newBox, "~", /noclip's own files/, "refused-home");
    await refused(newBox, "~/.config/noclip", /noclip's own files/);
    await refused(newBox, "~/.local/share/noclip", /noclip's own files/);
    await refused(newBox, folder("ro/sub"), /can't both be bind-mounted/, "refused-nested");
    await add(newBox, folder("gone"));
    await shot("new-box");
    there(`mv "$home/mounts-$1/gone" "$home/mounts-$1/was-gone"`, size);
    await newBox.getByRole("button", { name: "Create box" }).click();
    await until("no refusal of a folder that has gone", async () => (await newBox.getByRole("alert").count()) > 0, 20_000);
    const gone = await text(newBox.getByRole("alert"));
    note(`Create box, a folder gone: ${gone}`);
    expect("the words for a folder that has gone", gone === `No such folder: ${folder("gone")}`, gone);
    expect("a box was made of a refused Create", !(await page.locator(".box-name", { hasText: name }).count()), name);
    await shot("new-box-gone");
    await newBox.getByRole("button", { name: `Remove ${folder("gone")}` }).click();
    await pause();
    await newBox.getByRole("button", { name: "Create box" }).click();
    const group = page.getByTestId("box-group").filter({ has: page.locator(".box-name", { hasText: name }) });
    await until("no box", () => group.count(), 30_000);
    const id = await group.getAttribute("data-box");
    if (!/^[a-z0-9][a-z0-9-]*$/.test(id)) throw Error(`box ID ${id}`);
    const state = () => there(`systemctl --user show -p ActiveState --value "noclip-box@$1.service"`, id);
    await until("the box didn't start", () => state() === "active", 60_000);
    await pause(3000);

    /** The box's Claude Code, by its process here. */
    const agentPid = () =>
      there(`for d in /proc/[0-9]*; do
  grep -qs "noclip-box@$1.service" "$d/cgroup" || continue
  case $(tr '\\0' ' ' <"$d/cmdline" 2>/dev/null) in *claude/versions/real*stream-json*) echo "\${d#/proc/}"; break;; esac
done`, id);
    const running = async () => {
      let pid;
      await until("no Claude Code in the box", () => (pid = agentPid()), 40_000);
      return pid;
    };
    /** What the box has of Host, as the agent's mounts say. */
    const mounted = () =>
      there(`awk '$5 ~ "^/host/" { split($6, o, ","); print substr($5, 6), o[1] }' "/proc/$1/mountinfo"`, agentPid())
        .split("\n")
        .filter(Boolean)
        .map((line) => {
          const [path, access] = line.split(" ");
          return { path: path.replace(home, "~"), write: access === "rw" };
        });
    /** A command in the agent's own namespaces, with `$f` the folder of this size there. It has
     * no quote of its own. */
    const inside = (command) =>
      there(`nsenter -t "$1" -U -m -r -w --preserve-credentials -- /bin/sh -c 'f=/host${home}/mounts-${size}; ${command}' 2>&1 || true`, agentPid());
    const reads = (leaf) => inside(`cat $f/${leaf}/readme`).startsWith("original");
    const writes = (leaf, word) => {
      inside(`echo ${word} >$f/${leaf}/from-box`);
      return there(`cat "$home/mounts-$1/$2/from-box" 2>/dev/null || true`, size, leaf) === word;
    };
    /** What the agent was told of the folders as it started. */
    const told = () =>
      there(`python3 -I - "$1" <<'PY'
import re, sys
args = open("/proc/%s/cmdline" % sys.argv[1], "rb").read().decode().split("\\0")
prompt = args[args.index("--append-system-prompt") + 1] if "--append-system-prompt" in args else ""
print(" | ".join(line for line in prompt.split("\\n") if "ind mount" in line or "mounted this time" in line))
PY`, agentPid()).replaceAll(home, "~");

    const openActions = async () => {
      await page.goto(url);
      await group.getByRole("button", { name: `Box ${name} actions` }).click();
      await pause();
      return page.getByRole("dialog");
    };
    const openFolders = async () => {
      const actions = await openActions();
      await actions.getByRole("button", { name: /^Bind-mounted folders ·/ }).click();
      const sheet = page.getByRole("dialog", { name: `Bind-mounted folders of box ${name}` });
      await sheet.waitFor();
      await pause();
      return sheet;
    };
    const newAgentLine = async () => {
      await page.goto(`${url}/new`);
      const place = page.locator(".places-list .place", { hasText: `Box ${name}` }).first();
      await place.waitFor();
      await place.click();
      await pause(400);
      const line = page.locator(".box-note");
      return (await line.isVisible()) ? text(line) : "";
    };
    /** A sheet's rows, each with the access it shows. */
    const rowsOf = (sheet) =>
      sheet.locator(".mount").evaluateAll((rows) =>
        rows.map((row) =>
          [
            row.querySelector(".mount-path").textContent.trim(),
            row.querySelector("select")?.value,
            ...[...row.querySelectorAll(".mount-note, .mount-keep")].map((n) => n.textContent.trim()),
          ]
            .filter(Boolean)
            .join(", "),
        ),
      );
    /** Every line about the folders, held against what the box has. */
    const honest = async (when) => {
      const has = mounted();
      const rw = has.filter((m) => m.write);
      const actions = await openActions();
      const counted = await text(actions.getByRole("button", { name: /^Bind-mounted folders ·/ }));
      await actions.getByRole("button", { name: /^Bind-mounted folders ·/ }).click();
      await pause();
      const sheet = page.getByRole("dialog");
      const warning = await text(sheet.locator(".mount-warning"));
      const rows = await rowsOf(sheet);
      await shot(`${when.replace(/\W+/g, "-")}-folders`);
      await sheet.locator(".sheet-close").click();
      const line = await newAgentLine();
      await shot(`${when.replace(/\W+/g, "-")}-new-agent`);
      note(`${when}: the box has ${has.map((m) => `${m.path.split("/").at(-1)} ${m.write ? "rw" : "ro"}`).join(", ") || "nothing"}`);
      note(`  ⋯: ${counted}`);
      note(`  rows: ${rows.join(" / ")}`);
      note(`  New agent: ${line}`);
      // A row's text begins with its folder; a long one wraps.
      for (const m of has) expect(`${when}: no row for a folder the box has`, rows.some((r) => r.startsWith(`${m.path},`)), m.path);
      expect(`${when}: the sheet says files can't change, and some can`, !(rw.length && warning.includes("They can't change files there.")), warning);
      const count = Number(/· (\d+)/.exec(counted)?.[1] ?? 0);
      expect(`${when}: ⋯ counts fewer than the box has`, count >= has.length, [counted, has]);
      const said = /Bind-mounted folders: .*|\d+ bind-mounted folders.*/.exec(line)?.[0] ?? "";
      if (!said) expect(`${when}: New agent says nothing of folders the box has`, !has.length, line);
      else if (!said.includes("restart required")) {
        const many = Number(/^(\d+) /.exec(said)?.[1] ?? 1);
        const writable = /(\d+) read-write/.exec(said)?.[1];
        const least = writable ? Number(writable) : /read-write/.test(said) ? many : 0;
        expect(`${when}: New agent names fewer folders than the box has`, many >= has.length, [said, has]);
        expect(`${when}: New agent says less access than the box has`, least >= rw.length, [said, has]);
      }
    };
    // The first start, with a Claude Code in the box.
    note(`New agent before any: ${await newAgentLine()}`);
    await shot("new-agent-first");
    await page.getByLabel("Message").first().fill("Say lynx.");
    await page.getByRole("button", { name: /^start/i }).last().click();
    await page.waitForURL(/\/a\//, { timeout: 30_000 });
    const agent = page.url();
    await running();
    note(`the agent was told: ${told()}`);
    expect("read-only isn't read", reads("ro"), inside("ls $f/ro"));
    expect("read-only was written", !writes("ro", "first"), "from-box is on Host");
    expect("read-write isn't read", reads("rw"), inside("ls $f/rw"));
    expect("a write in read-write doesn't stand on Host", writes("rw", "first"), there(`ls "$home/mounts-$1/rw"`, size));
    await honest("first start");

    // Changes to the running box.
    let sheet = await openFolders();
    await sheet.getByLabel(`Access to ${folder("rw")}`).selectOption("Read-only");
    await until("rw → ro isn't said to wait", () => sheet.getByText("Read-only from the next start").count(), 10_000);
    await pause();
    await add(sheet, folder("later"), true);
    await add(sheet, folder("vanishes"));
    await sheet.getByRole("button", { name: `Remove ${folder("ro")}` }).click();
    await until("a removed folder isn't said to stay", () => sheet.getByText("Mounted until the box stops").count(), 10_000);
    await pause();
    await refused(sheet, "~", /noclip's own files/);
    await refused(sheet, `~/mounts-${size}`, /can't both be bind-mounted/, "refused-holds-one");
    await shot("changed-sheet-top");
    await sheet.getByRole("button", { name: "Restart box…" }).scrollIntoViewIfNeeded();
    await shot("changed-sheet-end");
    await sheet.locator(".sheet-close").click();
    expect("before the restart: the removed folder is already gone", reads("ro"), inside("ls $f"));
    expect("before the restart: the changed folder is already read-only", writes("rw", "second"), "");
    expect("before the restart: an added folder is there", !reads("later"), inside("ls $f"));
    await honest("changed");
    there(`mv "$home/mounts-$1/vanishes" "$home/mounts-$1/vanished"`, size);

    /** A second tab with the folders' sheet open, which notes every state of it from now on. */
    const watching = async () => {
      const tab = await page.context().newPage();
      await tab.setViewportSize(viewport);
      await tab.goto(url);
      await tab.locator(`[data-box="${id}"]`).getByRole("button", { name: `Box ${name} actions` }).click();
      await tab.waitForTimeout(700);
      await tab.getByRole("dialog").getByRole("button", { name: /^Bind-mounted folders ·/ }).click();
      await tab.getByRole("dialog", { name: `Bind-mounted folders of box ${name}` }).waitFor();
      await tab.evaluate(() => {
        const from = performance.now();
        window.seen = [];
        const look = () => {
          const sheet = document.querySelector('[role="dialog"]');
          const notes = [...(sheet?.querySelectorAll(".mount-note:not(.mount-keys)") ?? [])].map((n) => n.textContent.trim());
          if ([...(sheet?.querySelectorAll("p") ?? [])].some((p) => p.textContent.includes("Restart required"))) notes.push("[Restart required]");
          const said = !sheet ? "(sheet closed)" : notes.join(" / ") || "(nothing waits)";
          if (window.seen.at(-1)?.said !== said) window.seen.push({ said, at: ((performance.now() - from) / 1000).toFixed(1) });
        };
        look();
        new MutationObserver(look).observe(document.body, { subtree: true, childList: true, characterData: true });
      });
      return tab;
    };
    const saw = async (tab) => {
      const seen = await tab.evaluate(() => window.seen.map((s) => `${s.at}s ${s.said}`).join(" → "));
      await tab.close();
      return seen;
    };

    // Restart, from the folders' own button. The box starts again with what's listed.
    const invocation = () => there(`systemctl --user show -p InvocationID --value "noclip-box@$1.service"`, id);
    const before = invocation();
    const onRestarting = await watching();
    await page.bringToFront();
    sheet = await openFolders();
    await sheet.getByRole("button", { name: "Restart box…" }).click();
    const step = page.getByRole("dialog", { name: `Restart box ${name}?` });
    await step.waitFor();
    await pause();
    note(`the restart's step: ${flat(await step.innerText())}`);
    await shot("restart-step");
    // What the box's heading says, from the press to the end.
    await page.evaluate((id) => {
      const from = performance.now();
      window.heading = [];
      const look = () => {
        const group = document.querySelector(`[data-box="${id}"]`);
        const said = [".box-head .note", ".box-act"].map((at) => group?.querySelector(at)?.textContent.trim()).filter(Boolean).join(" | ") || "(running)";
        if (window.heading.at(-1)?.said !== said) window.heading.push({ said, at: ((performance.now() - from) / 1000).toFixed(2) });
      };
      new MutationObserver(look).observe(document.body, { subtree: true, childList: true, characterData: true });
    }, id);
    await step.getByRole("button", { name: "Restart box", exact: true }).click();
    await until("the box didn't start again", () => state() === "active" && invocation() !== before, 90_000);
    await pause(3000);
    note(`the heading through the restart: ${(await page.evaluate(() => window.heading.map((h) => `${h.at}s ${h.said}`))).join(" → ")}`);
    note(`the sheet through the restart: ${await saw(onRestarting)}`);
    await page.goto(url);
    const cant = group.getByRole("button", { name: `Can't mount ${folder("vanishes")}` });
    await until("no line for a folder that has gone", () => cant.count(), 20_000);
    await shot("cant-mount-list");
    await cant.click();
    sheet = page.getByRole("dialog", { name: `Bind-mounted folders of box ${name}` });
    await pause();
    await shot("cant-mount-sheet");
    await sheet.locator(".sheet-close").click();

    // The agent that was there, resumed.
    await page.goto(agent);
    await pause(1500);
    await shot("agent-before-resume");
    await page.getByRole("button", { name: /^Resume/ }).first().click();
    await running();
    await pause(3000);
    await shot("agent-resumed");
    note(`the resumed agent was told: ${told()}`);
    const after = mounted();
    expect("after the restart: the removed folder is still there", !reads("ro"), after);
    expect("after the restart: the changed folder is written", !writes("rw", "third"), after);
    expect("after the restart: the changed folder isn't read", reads("rw"), after);
    expect("after the restart: an added read-write folder doesn't take a write", writes("later", "third"), after);
    expect("after the restart: a folder that had gone is there", !after.some((m) => m.path.endsWith("/vanishes")), after);
    await honest("restarted");

    // Remove and Keep, on the running box.
    sheet = await openFolders();
    await sheet.getByRole("button", { name: `Remove ${folder("vanishes")}` }).click();
    await pause();
    await sheet.getByRole("button", { name: `Remove ${folder("later")}` }).click();
    await until("a removed folder isn't said to stay", () => sheet.getByText("Mounted until the box stops").count(), 10_000);
    await sheet.locator(".sheet-close").click();
    await honest("removed, running");
    sheet = await openFolders();
    await sheet.getByRole("button", { name: `Keep ${folder("later")}` }).click();
    await until("Keep didn't bring it back", () => sheet.getByLabel(`Access to ${folder("later")}`).count(), 10_000);
    await pause(1000);
    const kept = flat(await sheet.innerText());
    note(`after Keep: ${(await rowsOf(sheet)).join(" / ")}`);
    expect("a kept folder asks for a restart", !kept.includes("Restart required"), kept);
    await sheet.locator(".sheet-close").click();
    await honest("kept");

    // Stopped, the folders are there to change, and nothing waits.
    const actions = await openActions();
    await actions.getByRole("button", { name: "Stop box", exact: true }).click();
    await until("the box didn't stop", () => state() !== "active" && state() !== "deactivating", 60_000);
    await pause(1500);
    sheet = await openFolders();
    note(`stopped: ${(await rowsOf(sheet)).join(" / ")}`);
    expect("a stopped box asks for a restart", !(await sheet.getByText("Restart required").count()), await text(sheet));
    await shot("stopped-sheet");
    await sheet.locator(".sheet-close").click();
    const again = await openActions();
    await again.getByRole("button", { name: "Start", exact: true }).click();
    await until("the box didn't start once more", () => state() === "active", 60_000);
    await pause(3000);
    await page.goto(agent);
    await page.getByRole("button", { name: /^Resume/ }).first().click();
    await running();
    await pause(3000);

    // The hub starts again while the box runs.
    if (size === "desk") {
      const onRestart = await watching();
      there(`systemctl --user restart noclip-verify-hub.service`);
      await until("the hub doesn't answer again", async () => (await fetch(url).catch(() => ({}))).ok, 30_000);
      await onRestart.waitForTimeout(12_000);
      await onRestart.screenshot({ path: `${out}/bind-mounts-${size}-after-hub-restart.png` });
      note(`the sheet through a hub restart: ${await saw(onRestart)}`);
      await honest("after a hub restart");
    }
  }
  if (faults.length) throw Error(`${faults.length} wrong: ${faults.join("; ")}`.replaceAll("\n", " "));
};
