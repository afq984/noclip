// Delete box with real systemd: two boxes are made in the app and one is deleted from it, then
// another with the hub killed in the middle and started again. The unit, home, settings and records
// of the deleted box are gone; its neighbour, and a folder outside that its home links to, are as
// they were. No agent is started in a box, and no login is in one: the test account has none.
import { execFileSync } from "node:child_process";

export const boxes = true;
export const minutes = 6;

export default async ({ page, url, out, until, account }) => {
  // Everything done there is done in this run's folder and to the units of its boxes.
  const there = (script, ...args) => execFileSync("ssh", ["-o", "BatchMode=yes", account, "bash", "-s", "--", ...args], {
    encoding: "utf8", maxBuffer: 1 << 24, input: `set -eu
export XDG_RUNTIME_DIR=/run/user/$(id -u)
run=$(echo "$HOME"/noclip-verify.??????)
[ -d "$run" ] || { echo "not one run: $run" >&2; exit 1; }
home=$run/home
units=$XDG_RUNTIME_DIR/systemd/user
${script}` }).trim();
  const unit = (id) => `noclip-box@${id}.service`;
  const state = (id) => there(`systemctl --user show -p ActiveState --value "noclip-box@$1.service"`, id);
  const invocation = (id) => there(`systemctl --user show -p InvocationID --value "noclip-box@$1.service"`, id);
  const data = `"$home/.local/share/noclip/boxes/$1"`;
  const group = (id) => page.locator(`[data-testid="box-group"][data-box="${id}"]`);
  // The rows of the hub's database that name the box, by table.
  const rows = (id) => JSON.parse(there(`python3 -I - "$home/.local/state/noclip/hub.db" "$1" <<'PY'
import json, sqlite3, sys
db = sqlite3.connect("file:" + sys.argv[1] + "?mode=ro", uri=True)
found = {}
for (table,) in db.execute("select name from sqlite_master where type = 'table'").fetchall():
    n = sum(sys.argv[2] in row for row in db.execute('select * from "%s"' % table))
    if n:
        found[table] = n
print(json.dumps(found))
PY`, id));

  const make = async (name) => {
    await page.goto(url);
    await page.getByRole("button", { name: "New box" }).click();
    const sheet = page.getByRole("dialog", { name: "New box" });
    await sheet.getByLabel("Name").fill(name);
    // Codex in a box would have the installed program and a network of its own: left out.
    const codex = sheet.getByRole("checkbox", { name: /codex/i });
    if (await codex.count()) await codex.uncheck();
    // A sheet ignores taps while it arrives.
    await page.waitForTimeout(700);
    await sheet.getByRole("button", { name: "Create box" }).click();
    const made = page.getByTestId("box-group").filter({ has: page.locator(".box-name", { hasText: name }) });
    await until(`no box ${name} in the list`, () => made.count(), 30_000);
    const id = await made.getAttribute("data-box");
    if (!/^[a-z0-9][a-z0-9-]*$/.test(id)) throw Error(`box ID ${id}`);
    const failed = () => {
      const log = there(`journalctl --user -u "noclip-box@$1.service" -n 5 --no-pager -o cat`, id);
      return Error(`${unit(id)} is ${state(id)}: ${log.replaceAll("\n", "; ")}`);
    };
    await until("not started", () => state(id) === "active", 60_000).catch(() => { throw failed(); });
    // A box that ends at once was active for a moment.
    await page.waitForTimeout(3000);
    if (state(id) !== "active") throw failed();
    return id;
  };

  const neighbour = await make("verify neighbour");
  there(`echo neighbour >${data}/home/kept`, neighbour);
  const before = invocation(neighbour);
  const neighbourRows = JSON.stringify(rows(neighbour));
  if (neighbourRows === "{}") throw Error("the database check finds no record of a box that is there");

  const untouched = () => {
    if (state(neighbour) !== "active" || invocation(neighbour) !== before) throw Error(`the neighbour's unit is ${state(neighbour)}, or was restarted`);
    const kept = there(`cat ${data}/home/kept; test -f "$home/.config/noclip/boxes/$1.json" && echo settings`, neighbour);
    if (kept !== "neighbour\nsettings") throw Error(`the neighbour has ${JSON.stringify(kept)}`);
    if (JSON.stringify(rows(neighbour)) !== neighbourRows) throw Error(`the neighbour's records were ${neighbourRows}, are ${JSON.stringify(rows(neighbour))}`);
  };

  const remove = async (name, kill) => {
    const id = await make(name);
    there(`mkdir -p "$run/outside/$1/folder"
echo outside >"$run/outside/$1/folder/file"
echo outside >"$run/outside/$1/file"
echo inside >${data}/home/mine
ln -s "$run/outside/$1/folder" ${data}/home/folder-outside
ln -s "$run/outside/$1/file" ${data}/home/file-outside`, id);
    if (kill) {
      // The unit takes a while to stop, so that there is a middle to kill the hub in.
      there(`mkdir -p "$units/noclip-box@$1.service.d"
printf '[Service]\\nExecStopPost=/usr/bin/sleep 12\\n' >"$units/noclip-box@$1.service.d/noclip-verify-slow.conf"
systemctl --user daemon-reload`, id);
    }
    await page.getByRole("button", { name: `Box ${name} actions` }).click();
    const sheet = page.getByRole("dialog");
    await page.waitForTimeout(700);
    await sheet.getByRole("button", { name: "Delete box…" }).click();
    await page.waitForTimeout(700);
    await sheet.getByRole("button", { name: "Delete box", exact: true }).click();
    if (kill) {
      await until("the unit isn't being stopped", () => state(id) === "deactivating", 20_000);
      await until("the list doesn't say Deleting…", () => group(id).getByText("Deleting…").count(), 10_000);
      await page.screenshot({ path: `${out}/box-delete-deleting.png` });
      there(`systemctl --user kill -s KILL noclip-verify-hub.service`);
      await until("the killed hub still runs", () => there(`systemctl --user is-active noclip-verify-hub.service || true`) !== "active", 10_000);
      if (there(`test -d ${data} && echo there || echo gone`, id) !== "there" || !rows(id).boxes)
        throw Error("the deletion was already over when the hub was killed");
      await until("the killed hub's unit is still there",
        () => there(`systemctl --user show -p LoadState --value noclip-verify-hub.service`) === "not-found", 10_000);
      there(`bash "$run/hub"`);
      await until("the hub doesn't answer again", async () => (await fetch(url).catch(() => ({}))).ok, 20_000);
      // Nothing more is pressed: it goes on by itself.
    }
    await until(`${name} is still in the list`, async () => (await group(id).count()) === 0, 60_000);
    let left;
    await until(`${name} left something behind`, () => {
      left = there(`systemctl --user list-units --all --no-legend --plain "noclip-box@$1.service"
if systemctl --user is-failed --quiet "noclip-box@$1.service"; then echo failed; fi
find "$home" "$XDG_RUNTIME_DIR/noclip" -name "$1*"`, id);
      return left === "" && JSON.stringify(rows(id)) === "{}";
    }, 30_000).catch((error) => { throw Error(`${error.message}: ${left} ${JSON.stringify(rows(id))}`.replaceAll("\n", "; ")); });
    if (kill) there(`rm -f -- "$units/noclip-box@$1.service.d/noclip-verify-slow.conf"
rmdir -- "$units/noclip-box@$1.service.d"
systemctl --user daemon-reload`, id);
    const outside = there(`cat "$run/outside/$1/folder/file" "$run/outside/$1/file"`, id);
    if (outside !== "outside\noutside") throw Error(`outside the box: ${JSON.stringify(outside)}`);
    untouched();
    await page.reload();
    await until("the neighbour isn't in the list", () => group(neighbour).count(), 15_000);
    if (await group(id).count()) throw Error(`${name} is back after a reload`);
  };

  await remove("verify doomed", false);
  await remove("verify doomed in a restart", true);
  console.log("      no agent was started in a box, and no login was copied: the test account has none");
};
