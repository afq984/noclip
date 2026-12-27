#!/bin/bash
# The test account's side of a run. Everything is in a new folder in its home, in units made for
# the run, and goes when its input ends, however the run ends.
# Usage: account.sh STAGE HUB_PORT API_PORT BIG_MIB BIG_SESSION SMALL_SESSION PUBLIC_PORT [boxes]
set -eu
umask 077
stage=$1 hub=$2 api=$3 mib=$4 big=$5 small=$6 front=$7 boxes=${8:-}
forward=
# The stage belongs to whoever runs the driver: never that account, which may be somebody's own.
if [ "$(stat -c %u -- "$stage")" = "$(id -u)" ]; then
  echo "FAIL this is the account the run was started from; use a test account"
  exit 1
fi
export XDG_RUNTIME_DIR=/run/user/$(id -u)
units=$XDG_RUNTIME_DIR/systemd/user
dropin=$units/noclip-host.service.d/noclip-verify.conf
boxdropin=$units/noclip-box@.service.d/noclip-verify.conf

exec 9<"$HOME"
flock -n 9 || { echo "FAIL another verify run is using this account"; exit 1; }
# Stops the units a run of this script made: the hub first, then its host agents.
stop_ours() {
  systemctl --user stop noclip-verify-hub.service 2>/dev/null || true
  if [ -e "$dropin" ]; then
    systemctl --user stop noclip-host.service 2>/dev/null || true
    rm -f -- "$dropin"
  fi
  systemctl --user reset-failed noclip-verify-hub.service noclip-host.service 2>/dev/null || true
  # Boxes a run made, and what a step added to one box's unit.
  if [ -e "$boxdropin" ]; then
    systemctl --user stop 'noclip-box@*.service' 2>/dev/null || true
    local slow
    for slow in "$units"/noclip-box@?*.service.d/noclip-verify-slow.conf; do
      [ -e "$slow" ] || continue
      rm -f -- "$slow"
      rmdir -- "${slow%/*}" 2>/dev/null || true
    done
    rm -f -- "$boxdropin"
    systemctl --user reset-failed 'noclip-box@*.service' 2>/dev/null || true
  fi
  if [ -e "$units/noclip-box@.service.noclip-verify" ]; then
    rm -f -- "$units/noclip-box@.service" "$units/noclip-box@.service.noclip-verify"
  fi
  rmdir -- "$units/noclip-box@.service.d" 2>/dev/null || true
  if [ -e "$units/noclip-host.service.noclip-verify" ]; then
    rm -f -- "$units/noclip-host.service" "$units/noclip-host.service.noclip-verify"
  fi
  rmdir -- "$units/noclip-host.service.d" 2>/dev/null || true
  systemctl --user daemon-reload
}
# Whether noclip runs on this account, other than what was stopped above.
busy() {
  local unit
  for unit in noclip.service noclip-host.service 'noclip-box@*.service'; do
    if [ -n "$(systemctl --user list-units --state=active,activating --no-legend "$unit")" ]; then
      echo "$unit"
      return 0
    fi
  done
  # A hub started by hand is no unit, and holds its lock.
  if [ -e "$XDG_RUNTIME_DIR/noclip/hub.lock" ] && ! flock -n "$XDG_RUNTIME_DIR/noclip/hub.lock" true; then
    echo "a noclip hub"
    return 0
  fi
  return 1
}
# Removes the folders of runs, and the hub's socket folder if one of them made it and no hub uses it.
remove_ours() {
  local old
  for old in "$HOME"/noclip-verify.??????; do
    [ -d "$old" ] || continue
    # The runtime folders of its boxes, where noclip's folder there was not the run's.
    local box id
    for box in "$old"/home/.config/noclip/boxes/*.json; do
      [ -e "$box" ] || continue
      id=${box##*/}
      rm -rf -- "$XDG_RUNTIME_DIR/noclip/boxes/${id%.json}"
    done
    if [ -e "$old/made-runtime" ] && [ -d "$XDG_RUNTIME_DIR/noclip" ] && ! busy >/dev/null; then
      rm -rf -- "$XDG_RUNTIME_DIR/noclip"
    fi
    rm -rf -- "$old"
  done
}
cleanup() {
  [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
  stop_ours
  remove_ours
}
# What a run that was killed left running is stopped; nothing is deleted while others use noclip.
stop_ours
if unit=$(busy); then
  echo "FAIL $unit is running on this account: somebody is using it"
  exit 1
fi
remove_ours

since=$(date +%s)
run=$(mktemp -d "$HOME/noclip-verify.XXXXXX")
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
# A driver that's gone takes nobody's output: the write fails and ends the script, through cleanup.
trap '' PIPE
[ -e "$XDG_RUNTIME_DIR/noclip" ] || : >"$run/made-runtime"
home=$run/home
mkdir -p "$home/.local/bin" "$home/.local/share" "$home/.local/state" "$home/.cache" "$home/.config/noclip" "$home/work" "$run/tmp"

# Claude Code, pointed at the stand-in, with a dummy key and a proxy that leads nowhere else.
cat >"$home/.local/bin/claude" <<WRAPPER
#!/bin/sh
export ANTHROPIC_BASE_URL=http://127.0.0.1:$api ANTHROPIC_API_KEY=noclip-verify-dummy
export HTTP_PROXY=http://127.0.0.1:$api HTTPS_PROXY=http://127.0.0.1:$api NO_PROXY=127.0.0.1,localhost
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 CLAUDE_CODE_TMPDIR=$run/tmp
exec $stage/claude "\$@"
WRAPPER
chmod 700 "$home/.local/bin/claude"

# Codex, the one that's installed, likewise. Leaving its terminal program starts a daemon, which
# would update itself.
mkdir -p "$home/.codex/app-server-daemon"
echo '{"updater":{"autoUpdateEnabled":false}}' >"$home/.codex/app-server-daemon/settings.json"
printf '%s\n' {HTTP,HTTPS,ALL}_PROXY=http://127.0.0.1:$api NO_PROXY=127.0.0.1,localhost >"$home/.codex/.env"
echo "Instructions for every project." >"$home/.codex/AGENTS.md"
cat >"$home/.codex/config.toml" <<TOML
model = "stand-in"
model_provider = "stand-in"
check_for_update_on_startup = false
[model_providers.stand-in]
name = "Stand-in"
wire_api = "responses"
base_url = "http://127.0.0.1:$api/v1"
[analytics]
enabled = false
[feedback]
enabled = false
[otel]
exporter = "none"
trace_exporter = "none"
metrics_exporter = "none"
TOML

project=$home/.claude/projects/$(printf %s "$home/work" | tr -c 'a-zA-Z0-9' -)
mkdir -p "$project"
# Each says the number of its last question.
last_big=$(node "$stage/conversation.mjs" "$project/$big.jsonl" "$mib" "$big" "$home/work")
last_small=$(node "$stage/conversation.mjs" "$project/$small.jsonl" 3 "$small" "$home/work")

# A hub with boxes listens on a socket, which no box can reach: something else holds the port.
listen=127.0.0.1:$hub
[ "$boxes" != boxes ] || listen=unix:$run/hub.sock
cat >"$home/.config/noclip/noclip.toml" <<TOML
listen = "$listen"
public_url = "http://127.0.0.1:$front"
assets = "$stage/web"
host_agents = true
TOML
folders=(HOME="$home" XDG_CONFIG_HOME="$home/.config" XDG_DATA_HOME="$home/.local/share" XDG_STATE_HOME="$home/.local/state" XDG_CACHE_HOME="$home/.cache")

# The host agents' unit: the installed one, or the source's, with this run's folders.
if [ ! -e "$HOME/.config/systemd/user/noclip-host.service" ]; then
  mkdir -p "$units"
  : >"$units/noclip-host.service.noclip-verify"
  cp "$stage/noclip-host.service" "$units/noclip-host.service"
fi
mkdir -p "$units/noclip-host.service.d"
{
  echo "[Service]"
  printf 'Environment=%s\n' "${folders[@]}"
  echo "ExecStart="
  echo "ExecStart=$stage/noclip host start"
} >"$dropin"

if [ "$boxes" = boxes ]; then
  # A box takes Claude Code only from where its installer puts it, and runs the installed hub.
  # No agent is started in a box: it can reach neither the stand-in nor $stage.
  mkdir -p "$home/.local/share/claude/versions"
  mv "$home/.local/bin/claude" "$home/.local/share/claude/versions/verify"
  ln -s "$home/.local/share/claude/versions/verify" "$home/.local/bin/claude"
  cp "$stage/noclip" "$home/.local/bin/noclip"
  if [ ! -e "$HOME/.config/systemd/user/noclip-box@.service" ]; then
    : >"$units/noclip-box@.service.noclip-verify"
    cp "$stage/noclip-box@.service" "$units/noclip-box@.service"
  fi
  mkdir -p "$units/noclip-box@.service.d"
  {
    echo "[Service]"
    printf 'Environment=%s\n' "${folders[@]}"
    echo "ExecStart="
    echo "ExecStart=$home/.local/bin/noclip box start %i"
  } >"$boxdropin"
  node -e 'const net = require("net");
    net.createServer((near) => {
      const far = net.connect(process.argv[1]);
      for (const s of [near, far]) { s.on("error", () => {}); s.on("close", () => { near.destroy(); far.destroy(); }); }
      near.pipe(far).pipe(near);
    }).listen(Number(process.argv[2]), "127.0.0.1");
    setTimeout(() => process.exit(), 1300e3);' "$run/hub.sock" "$hub" </dev/null >/dev/null 9<&- &
  forward=$!
fi
systemctl --user daemon-reload

setenv=()
for f in "${folders[@]}"; do setenv+=("--setenv=$f"); done
# Written down so that a step can start the hub again after killing it.
printf '%q ' systemd-run --user --quiet --collect --unit=noclip-verify-hub -p MemoryMax=4G "${setenv[@]}" \
  --setenv=PATH="$home/.local/bin:/usr/local/bin:/usr/bin:/bin" -p WorkingDirectory="$home" "$stage/noclip" serve >"$run/hub"
bash "$run/hub"
code=
for _ in $(seq 100); do
  code=$(env "${folders[@]}" "$stage/noclip" pair 2>/dev/null | head -1) && [ -n "$code" ] && break
  sleep 0.2
done
if [ -z "$code" ]; then
  journalctl --user -u noclip-verify-hub -n 30 --no-pager -o cat >&2
  echo "FAIL the hub didn't start"
  exit 1
fi
# `pair` says it in JSON.
echo "READY {\"pair\":$code,\"big\":$last_big,\"small\":$last_small}"
# Held until the driver is done, or gone.
read -r -t 1200 _ || true
journalctl --user -u noclip-verify-hub -u noclip-host -u 'noclip-box@*' --since "@$since" --no-pager -o cat >&2
