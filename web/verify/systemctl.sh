#!/bin/sh
# Stands for `systemctl --user` in the test, for the one unit a hub with the host alone uses:
# noclip-host.service runs `noclip host start` in a session of its own, and a stop ends that
# session. Anything else is refused and noted, and fails the test: nothing is ever passed on.
# What a real unit does besides (its file, cgroup, limits, restart) isn't here: the trials on a
# test account try that.
state=${NOCLIP_UNITS:-}
for unit; do :; done
refuse() {
  echo "the stand-in for systemctl refuses: $*" >&2
  [ -z "$state" ] || echo "$*" >>"$state/refused"
  exit 1
}
[ -n "$state" ] && [ "$1" = --user ] && [ "$unit" = noclip-host.service ] || refuse "$@"
case $2 in start | stop | show) ;; *) refuse "$@" ;; esac
# The state, session and start time of a process, from its stat file: after the name, which may
# hold anything, come state, parent, group, session and, 19 on, the start time.
read_stat() {
  { read -r stat <"/proc/$1/stat"; } 2>/dev/null || return 1
  set -- ${stat##*) }
  now_state=$1 now_session=$4 now_start=${20}
}
main= started=
{ read -r main started <"$state/pid"; } 2>/dev/null
running() { [ -n "$main" ] && read_stat "$main" && [ "$now_start" = "$started" ] && [ "$now_state" != Z ]; }
case $2 in
start)
  running && exit 0
  setsid env -i HOME="$HOME" XDG_CONFIG_HOME="$XDG_CONFIG_HOME" XDG_DATA_HOME="$XDG_DATA_HOME" \
    XDG_STATE_HOME="$XDG_STATE_HOME" XDG_CACHE_HOME="$XDG_CACHE_HOME" XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" \
    PATH=/usr/local/bin:/usr/bin:/bin "$NOCLIP_BIN" host start </dev/null >>"$state/host.log" 2>&1 &
  read_stat $! || exit 1
  echo "$! $now_start" >"$state/pid"
  ;;
stop)
  [ -n "$main" ] || exit 0
  # Another process with its number, started at another time, isn't it: nothing of it is left.
  if ! read_stat "$main" || [ "$now_start" = "$started" ]; then
    for dir in /proc/[0-9]*; do
      pid=${dir#/proc/}
      if read_stat "$pid" && [ "$now_session" = "$main" ]; then kill -KILL "$pid" 2>/dev/null; fi
    done
  fi
  rm -f "$state/pid"
  ;;
show)
  printf 'Id=%s\nLoadState=loaded\nJob=\nControlGroup=\n' "$unit"
  if running; then
    printf 'ActiveState=active\nSubState=running\nInvocationID=%s-%s\n' "$main" "$started"
  else
    printf 'ActiveState=inactive\nSubState=dead\n'
  fi
  ;;
esac
