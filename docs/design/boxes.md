# Boxes: the default implementation

> **Draft, not approved.** This note describes how the default box implementation works. The box decisions it
> implements are in [decisions.md](../decisions.md). **Measured** marks what was run on the hub's computer, with the
> command. **Guess** marks what nothing has tested yet.

## What it has to do

What the box decisions ask of it:

- **Run agents of any harness together, with their own files and processes.** The box can't use a file outside it
  that wasn't given to it, such as the hub's state, configuration, binary or web assets, the Unix sockets the hub
  listens on, the runtime directory of the hub's account, or other boxes' files. It can't see processes outside it.
- **Keep agents running while the hub restarts,** and let the hub catch up on their output.
- **Run Files, Changes and the terminal inside the box.**
- **Create, start, stop and delete boxes from the app,** with no root.
- **Box processes run as the user's own Unix ID,** in a network of the box's own that reaches only public internet
  addresses (Network).
- **Give a new box its harnesses' logins, for now by copying each enabled harness's login file** and nothing else
  (`internal/box/creds`).
- **Pass the escape tests.**

## In short

The default implementation uses user namespaces on the hub's computer, so the app can make a box without root. Box
processes run as the user's own Unix ID, with their own mount and PID namespaces: a home of their own, the system and
the user's installed harnesses read-only, and a fresh `/proc`. Each box has a network namespace of its own, through
pasta, with rules that let it reach only public internet addresses. One noclip process per running box, outside the hub,
starts everything in the box and carries the agents' input and output, keeping output so the hub catches up after a
restart. The hub reaches it over a private socket per box. A box runs until the user stops it; stopping it ends its
processes and keeps its home. Setup turns on systemd's linger for the user's account, so boxes keep running after the
user logs out; where the computer refuses, setup says so.

- **Why:** the hub's account controls pairing, so the hub's admin interfaces stay outside every box. The user's own ID
  is the most straightforward mapping: no setup step, and ordinary ownership of box homes and read-only folders.

## The pieces

```
hub (systemd user unit noclip.service)
  |  connects to  $XDG_RUNTIME_DIR/noclip/boxes/<id>/box.sock   (one per box, never mounted in a box)
  v
noclip-box@<id>.service  (systemd user unit, one per running box)
  launcher: reads the host's addresses, then execs pasta
  pasta: the unit's main process; the box's user and network namespaces, and its only way out
    launcher's network stage: loads the box's rules, then takes the private step
    launcher's inner stage: creates box.sock, then execs bwrap with the socket as an inherited descriptor
    bwrap: user, mount, PID, IPC and UTS namespaces; drops all capabilities; its own first process reaps
      noclip-box   (the box process: small and steady; the box's only long-lived noclip code)
        |-- agents (harness processes), each with stdin/stdout/stderr pipes
        |-- terminals (PTYs)
        |-- short-lived commands for Files, Changes and session discovery
        '-- /run/noclip/agent.sock, for the box's messaging command
```

- **The hub** holds noclip's records, speaks each harness's interface, and routes agent messages, one router per box.
- **The box process** (`noclip-box`; the name is open) is a program of its own, not the hub's binary. It starts
  everything in the box, relays bytes, keeps output journals and records exits. It never parses a harness's
  interface, and nothing that changes often lives in it. Agents depend on it, so it stays small.
- **The messaging command** (`noclip-api`) is a small separate program. It is mounted
  read-only into every box and has no hub commands.
- **`noclip-ops`** does what the hub needs done with an agent's files. The hub has one Go function for each such thing
  (`internal/hub/boxes/ops`): on Host it calls it, in a box it runs `noclip-ops`, once for each request, which calls the
  same function there. It is mounted like `noclip-api`, and each hub that starts puts its own version there. While it
  can't, it asks nothing in a box, rather than another version's program.
  **What a box answers is its word:** the hub checks it, and never uses a path from it on Host.

Why one process, not a keeper that holds the pipes plus a worker that can restart (measured with small tests):

- **A worker crash loses output.** Bytes the worker has read from a pipe but not yet journaled are gone, and nothing
  shows the gap.
- **A worker crash can tear an agent's input.** Only writes up to 4,096 bytes are atomic (`PIPE_BUF`). A writer killed
  in the middle of a 200,002-byte message left 65,536 bytes in the pipe.
- **Fixing both puts the work back in one process.** The keeper would have to read every pipe, write every input and
  start every agent (a process can't wait on children another process started). That is this design plus a
  hand-over protocol, and three versions meeting (hub, worker, keeper) instead of two.
- **No promise needs it.** The box decisions promise that agents survive hub restarts, and a turn whose box process
  died shows as unknown with resume offered.

## The host box

Host agents run on the host, as the user, in a box without its walls: the same box program and protocol, with no
namespace and no mount. It has the fixed ID `host`, which the box launcher refuses, and a unit of its own,
`noclip-host.service` (`internal/box/launch/noclip-host.service`). Its command, `noclip host start`, takes no
argument and reads no box's settings. It reads `$XDG_CONFIG_HOME/noclip/host/settings.json`, checked as a box's
settings are, which names only the box program's version and the hub's state folder; makes the journal folder
`<state>/boxes/host` and the socket, as for a box; and becomes `noclip-box` in the user's home.

The box program gets only `HOME` and a box's `PATH`, and keeps the user manager's umask. There's no PID
namespace: stopping the unit ends its control group, but after a crash of the box program agents can work on
until systemd ends them, and what they started through `systemd-run --user` is outside the unit and goes on.

### What an ended agent left running

The box program starts each agent in a cgroup of its own inside the unit's (`Delegate=memory pids`; with `yes`, cpu
and io would be turned on for the whole slice, the user's other services too). What an agent starts stays in that
cgroup through `setsid`, daemonizing and a cleared environment, so membership says which run a process is from without
reading any environment. A command run through `systemd-run --user`, Docker or another daemon isn't in it, and a
process of the same user can move itself out: this reports what is left, it doesn't contain it. A daemon that an
agent happened to start, such as a Bazel server, is listed although others may use it. Ending
such a server cuts off a build that another agent is running through it: that agent's `bazel` says "Server terminated
abruptly (error code: 14, error message: 'Socket closed', …)" and exits 37, and its next command starts a server
again (tried with bazel alone, on the test account).

The box answers `left` with what each ended process left, a row for each process whose parent isn't left too, and
`endLeft` ends one row with all under it (a shell given `-c` shows the commands under it, all of them), on SIGTERM and after 10 s on SIGKILL, only when asked. It makes cgroups
only as the main process of `noclip-host.service`, and starts a process without one where it can't. A host box that
was running at an update has none until it is next started, so nothing is shown for its runs; that doesn't mean that
nothing runs.

In the hub the host is one more box record, under the ID `host`, turned on by `host_agents = true`
(`internal/hub/boxes/host.go`). Its setup is chosen by that ID alone and has no step that fills a home: the record is
never made by `Create`, which copies logins into the home of the box it inserts, here the user's own. Its creator is
the device `host`, a name no paired device has. No mount is checked, and boxes that are off don't turn it off. A host
agent's command has a box's environment and, of the hub's, `XDG_RUNTIME_DIR`, `DBUS_SESSION_BUS_ADDRESS`,
`SSH_AUTH_SOCK`, `USER` and `SHELL`. Turning the setting off leaves a running host alone:
`systemctl --user stop noclip-host.service`.

The host's record moves to the folders the hub has now at its next start, as after a new user ID, which changes the
runtime folder. One that still reads as running under another runtime folder is ended first, its agents with it, as
after any reboot, only once it is proven gone: the service manager has the unit ended, and nothing listens on the old
socket. A hub does that as it opens its boxes, so the agents can be resumed. In doubt nothing changes, the log says
why, and a refused request says which it is: that the unit runs, and that `systemctl --user stop noclip-host` ends
the host and all its agents, or that noclip can't tell, pointing to `systemctl --user status noclip-host`. A
sandboxed box has no such step.

## Setup

Run `noclip setup` as the hub user. It installs the running binary at `~/.local/bin/noclip`, and
`noclip.service`, `noclip-box@.service` and `noclip-host.service` in `$XDG_CONFIG_HOME/systemd/user/` (default `~/.config/systemd/user/`).
It leaves starting and enabling the hub to the owner, who may still need to configure the listener and web assets
or arrange a handover from a running hub. Once ready, run `systemctl --user enable --now noclip.service` for
automatic starts, or `systemctl --user start noclip.service` for this run alone.

**On upgrade, restart the running hub immediately after setup** with `systemctl --user restart noclip.service`.
The running hub keeps its old executable, while each new box start uses the new launcher immediately.
The old hub might write settings the new launcher refuses (`internal/box/launch/settings.go`, `ReadSettings`).
Already running boxes stay up.

The hub unit in `cmd/noclip/noclip.service` uses these settings (`systemd.unit(5)`, `systemd.exec(5)`,
`systemd.service(5)`).

- `Description=noclip hub` distinguishes it from the boxes in status output. `Type=exec` makes start fail if
  systemd cannot execute the binary. The hub opens its sockets later.
- `ExecStart=%h/.local/bin/noclip serve` selects the installed copy independently of PATH. With no flags, `serve`
  reads `$XDG_CONFIG_HOME/noclip/noclip.toml` and uses the same defaults as a manual start (`cmd/noclip/main.go`,
  `run`). Use the same HOME and XDG paths as the user manager. `WorkingDirectory=%h` gives relative paths such
  as `assets` a stable base across deploys.
- `Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin` finds the user's programs and system tools before a login shell runs.
  This replaces the manager's PATH, so to add folders use `systemctl --user edit noclip.service` and set the
  full `Environment=PATH=…` under `[Service]` (`Environment=` leaves `$PATH` literal).
- `Restart=on-failure` recovers from a crash and respects a clean exit. `RestartSec=5s` spaces out retries.
  `StartLimitBurst=5` and `StartLimitIntervalSec=60s` stop a rapid failure loop after five starts in a minute,
  for example on invalid settings. `WantedBy=default.target` lets the owner enable the hub for user manager startup.

The hub inherits the user manager's `SSH_AUTH_SOCK` so ssh uses the owner's chosen agent. For agent authentication,
enable the agent's socket. On this computer `systemctl --user enable --now gcr-ssh-agent.socket` also sets the
variable (`/usr/lib/systemd/user/gcr-ssh-agent.socket:7–8`). For a socket that leaves it unset, such as OpenSSH's
here, run `systemctl --user enable --now ssh-agent.socket` and put `SSH_AUTH_SOCK=${XDG_RUNTIME_DIR}/ssh-agent.socket`
in `~/.config/environment.d/60-ssh-agent.conf` (match the path in `/usr/lib/systemd/user/ssh-agent.socket:7`).
Run `systemctl --user daemon-reload` after editing the file, then restart a running hub to pick up the new
environment (`environment.d(5)`, `systemd.environment-generator(7)`).

### What can go wrong

Setup refuses root and destinations another user owns. It follows links to HOME and XDG_CONFIG_HOME, checks
ownership and write permissions there, and refuses links below them. The hub keeps box mounts away from the
binary and the user manager's configuration, units and environment files (`cmd/noclip/boxsettings.go`, `boxPaths`).
Setup syncs private files (binary 0700, units 0600) and renames each into place. An error can leave a mix of
complete versions. Rerun setup to finish.
A marker records a pending `systemctl --user daemon-reload` across interruptions and reload failures. A clean
repeat leaves matching files alone and skips the reload (`cmd/noclip/setup.go`, `installSetupFiles`).

Unless interrupted, setup asks for linger even if installation or reload fails. A shell without a user bus can fail to
reach the user manager while logind on the system bus remains available. Setup returns the installation error.
It checks `loginctl show-user UID -p Linger` and, unless already on, requests `loginctl enable-linger`
and checks again. Only a successful `Linger=yes` confirms it. Otherwise setup warns and prints
`sudo loginctl enable-linger USER` for an administrator. Without linger, logging out stops the hub and boxes
(`loginctl(1)` and [Lifetime](#lifetime)).

## Starting a box

### The unit

- **Template.** Each running box is its own systemd user unit, from a template such as `noclip-box@.service`.
- **Why a unit of its own:** systemd stops every process in a unit's control group when the unit stops or restarts.
  A box started as a child of the hub's unit would die on every hub deploy (systemd's default
  `KillMode=control-group`).
- **What the hub runs:** `systemctl --user start noclip-box@<id>` to start a box, and `stop` to stop it.
- **The command is fixed:** `ExecStart=%h/.local/bin/noclip box start %i`. The box's settings come from a file (The
  launcher), so no path goes through systemd or a shell. The template is `internal/box/launch/noclip-box@.service`.
- **Limits.** The template carries every box's limits: `TasksMax=4096` and `MemoryMax=50%`, since boxes share the user's
  process limit and memory and a fork bomb in one could starve the hub. **Measured:** the pids controller is delegated
  to user units here (`user@<uid>.service/cgroup.subtree_control` lists `cpu memory pids`), and a box started with
  `systemctl --user start` got its own control group with `pids.max` 4096 and `memory.max` half the computer's memory
  (What is tested where). Per-box limits wait for per-box settings.
- **Memory pressure.** `OOMPolicy=continue`, so a process the kernel kills for memory, such as a large build, doesn't
  end the box and every agent in it; `OOMScoreAdjust=200`, so box processes go before the hub.
- **Output.** `StandardOutput=journal` and `StandardError=journal`.

### The launcher

The unit runs `noclip box start <id>` outside the box (`internal/box/launch`). It:

1. Gives the box a network of its own, then enters a user and mount namespace of its own, with every mount private,
   before it reads its settings or opens anything to mount. `noclip box start` reads the host's addresses and execs
   pasta, which runs the launcher's network stage (`noclip box-net …`, internal) in the box's new user and network
   namespaces. That stage loads the box's rules, then takes the private step: it re-executes the launcher through
   `unshare --user --map-user=<uid> --map-group=<gid> --mount --propagation private`, without `--fork`, as its inner
   stage (`noclip box-launch <mount descriptor> <network descriptor> start <id>`, internal). Each keeps its process,
   so the unit's main process is pasta, with bwrap below it (A network of its own per box). `noclip box start` takes
   these steps every time; nothing it inherits can skip them. The descriptors are the mount and network namespaces the
   private step started in: before it reads its settings, the inner stage refuses to go on unless the first is a
   mount namespace other than its own and the second is the network namespace it is in, so the inner stage run by
   hand stops there. Every step below, then bwrap, runs inside the namespaces, and before it opens anything to mount,
   the inner stage also refuses to go on if any mount there still receives mounts from elsewhere (`shared:` or
   `master:` in its `/proc/self/mountinfo`). If a step fails, the box doesn't start.
2. Reads the box's settings from `$XDG_CONFIG_HOME/noclip/boxes/<id>.json`: the program's versioned name, the
   harnesses by name, `picks` (always empty: bind mounts are in a file of their own, Bind mounts), and the hub's effective state
   folder and other protected paths, including non-default ones. The hub writes the file atomically (folder 0700,
   file 0600). The launcher follows no link below `$XDG_CONFIG_HOME`, and refuses a file or folder others can read,
   a file over 1 MiB, and fields that are missing, null, repeated or unknown.
3. Opens each object it will mount and checks the open object, not just its path (Mounts). It checks the box's own
   folders without creating anything: the parts that exist are real folders on their root's mount.
4. Creates the box's home and journal folders if they are missing, only once every check has passed, one component
   at a time, following no link and crossing onto no other mount, bind mounts of the same filesystem included (by
   the open folder's mount ID). Each must open where it was checked.
5. Creates `$XDG_RUNTIME_DIR/noclip/boxes/<id>/` (mode 0700) and a listening socket `box.sock` in it (mode 0600).
   A lock in that folder serializes launchers for one box; a socket that answers, or whose state can't be told, means
   the box is running. A socket path too long for a socket address is refused before step 3, so nothing is created.
6. Execs `bwrap`. The listener is descriptor 3, so its path never appears inside the box. The checked objects pass as
   descriptors above it, named by `--bind-fd` and `--ro-bind-fd`, so what was checked is what gets mounted; bwrap
   closes each once it has mounted it. A standard descriptor closed on entry is filled with `/dev/null` before
   anything is opened to mount, so no checked object takes its number. Standard input is `/dev/null`. Standard output
   and error stay, each on its own, only if it is the journal stream: its device and inode match `$JOURNAL_STREAM`, it
   is a Unix stream socket, and its peer is journald's `/run/systemd/journal/stdout`. Otherwise it becomes
   `/dev/null`, since every box process can reopen bwrap's descriptors through `/proc`; a socket to another service,
   such as ssh-agent, would let a box log in to this computer. Every other descriptor closes on exec. The launcher
   keeps copies of the caller's output and error, and refuses to go on if it can't; if anything fails after the
   outputs are replaced, it puts them back to report it.
7. bwrap execs `/run/noclip/bin/<versioned name>` inside the new namespaces.

**Measured:** bwrap passes an inherited descriptor through, maps the user's ID to itself, and leaves the child with no
capabilities.

```
exec 7>file; bwrap --ro-bind / / --unshare-user --unshare-pid --new-session --die-with-parent sh -c '...'
-> fd 7 present; id -u = 1035; CapPrm and CapEff all zero
```

### Namespaces and flags

| bwrap flag | Why |
|---|---|
| `--unshare-user` (no `--uid` change) | Box processes run as the user's own ID. No `/etc/subuid`, no `newuidmap`. |
| `--unshare-pid`, `--proc /proc` | The box sees only its own processes, and can't signal or ptrace anything outside. |
| `--unshare-ipc` | SysV shared memory and message queues are keyed by number, checked by user ID. Under the user's own ID, a box would otherwise reach the user's segments. |
| `--unshare-uts` | Its own host name. |
| `--unshare-cgroup-try` | A box doesn't see the cgroup tree. |
| `--new-session` | No controlling terminal, so `TIOCSTI` can't push keystrokes into a terminal outside. |
| `--die-with-parent` | If pasta, bwrap's parent, dies, the box goes with it, and no orphaned namespace is left. It also ends the box when the box process exits (see The box process). |
| No `--as-pid-1` | bwrap's own first process reaps orphans. As the first process, noclip's code would have to reap every orphan and install handlers to be stoppable (`pid_namespaces(7)`). |
| `--dev /dev`, `--tmpfs /tmp`, `--tmpfs /dev/shm` | Private device nodes and temporary files. |
| No `--unshare-net` | The box keeps the network namespace pasta made, which holds its rules (Network). |
| `--tmpfs /run` before the mounts below it, `--remount-ro /run` after them | `/run` is a tmpfs of its own, read-only once its mounts are made: nothing in it, such as the folder that holds the box's resolver file, can be moved or replaced. The mounts below it keep their own modes, and the rest of the root stays writable. **Measured:** with `/run` writable, a box renamed its `/run/systemd/resolve`, made a new one with its own `stub-resolv.conf`, and `/etc/resolv.conf` read that. With `/run` read-only, moving `/run/systemd/resolve` or `/run/systemd` got `EROFS` and moving `/run` got `EBUSY`, while the home, the state folder, `/tmp` and `/var/tmp` stayed writable (`TestDNS`). |

Not set on purpose: anything that blocks creating user namespaces inside the box. Harness sandboxes (Codex's, Claude
Code's) use them, and so does noclip's own gate when agents develop noclip in a box.

### Mounts

| Inside the box | From the host | Mode |
|---|---|---|
| `/` | a tmpfs | |
| `/run` | a tmpfs of its own | read-only once its mounts are made |
| `/usr`, `/bin`, `/lib`, `/lib64`, `/sbin` | the host's | read-only |
| `/etc` | the host's | read-only (**guess:** harnesses need its certificates, `passwd`, `resolv.conf`, `hosts`; the test rig's empty `/etc` is too strict for real use) |
| `/etc/resolv.conf`, or `/run/systemd/resolve` | the box's resolver file, which the launcher generates; at the second path in a folder of the box's own | read-only (DNS). The host's `/run/systemd/resolve`, which holds systemd-resolved's socket, isn't mounted. |
| `$HOME` (the same path as the user's) | `$XDG_DATA_HOME/noclip/boxes/<id>/home` | read-write |
| each harness the settings name, as the launcher's table derives it (below) | the user's install | read-only |
| `/run/noclip/bin/` | a folder holding only the box-side programs (`noclip-box` under a versioned name; `noclip-api`, also as `noclip-msg`, and `noclip-ops`, which are the serving hub's) | read-only |
| `/host` | a tmpfs of its own | read-only once its mounts are made; only with bind mounts |
| `/host/<full path>` | each bind-mounted folder of the host | read-only or read-write, as chosen (Bind mounts) |
| `/run/noclip/state` | `$XDG_STATE_HOME/noclip/boxes/<id>/` | read-write (journals) |

- **The harnesses must be mounted.** They live in the user's home, which a box doesn't have.
- **Read-only harness mounts stop self-updates inside a box.** The user's own install still updates outside.
- **A mounted file stays the old version.** When the host replaces a file by renaming over it, a file mount keeps the
  old file and a folder mount shows the new one (measured). So a harness mounted as a file, such as
  `~/.local/bin/agy`, updates in a box when the box restarts. A harness whose own folder holds only its versions, such
  as Claude Code's, can be mounted by folder, and new agents then get the new version.
- **Of Codex, a box gets the `bin` folder of one release.** Codex finds the programs it runs, `codex-code-mode-host`
  and `codex-exec-server`, beside its own file (`/proc/self/exe`): with only the file mounted at `~/.local/bin/codex` it
  looks for them in `~/.local/bin` (measured with 0.180.0). So that folder is mounted, and the command is a link into it,
  as its installer makes. Nothing else of `~/.codex` is mounted: not the login, and not the release's other folders,
  whose `bwrap` and `rg` a box has only from `/usr`. The folder in the box names no version, so the link stays the same
  from start to start. A box gets a new release when it restarts. In a box that has been running since noclip started
  Codex from `/usr/bin`, the link is missing: starting or resuming a Codex agent there is refused with "Restart box …
  to use Codex." (`codex.Installed`). Those that run go on.
- **The hub's binary is never mounted.** The box-side programs live in a folder of their own, so the isolation promise
  ("never reaches … the hub's … binary") holds. Each file has a versioned name, and the hub names the exact one to run.
- **Keep the hub's state out of every mount.** Box state sits beside the hub's (`$XDG_STATE_HOME/noclip/`), so only
  the box's own subfolder is mounted, never a parent. Each of the box's own folders may sit inside its one root
  (`$XDG_DATA_HOME/noclip/boxes`, the hub's state folder) and no other protected path.
- **A box can get another harness later** (`Manager.SetHarness`): it is mounted from the box's next start on. The hub
  first checks as the launcher does that it is installed, as the box couldn't start otherwise. Its login is copied from
  inside the box once that runs (`firstLogins`), as any login into a box that has run. noclip can't take away a harness
  that the box has started with.
- **Only the table's harness installations and the programs folder are read-only sources.** The settings name
  harnesses; the launcher derives their mounts from a table compiled into it, and checks both the command and the
  target it opens. Installs as checked on the hub's computer:

  | Harness | Command | May resolve to | Read-only mounts |
  |---|---|---|---|
  | Claude Code (`claude`) | `~/.local/bin/claude` | a file directly inside `~/.local/share/claude/versions/` | the command's target at the command's path, and that versions folder |
  | Codex (`codex`) | `~/.local/bin/codex` | `bin/codex` in a folder directly inside `~/.codex/packages/standalone/releases/` | that `bin` folder, at `~/.codex/packages/standalone/current/bin`, and a link to its `codex` at the command's path |
  | Antigravity (`agy`) | `~/.local/bin/agy` | itself, a regular file | that file |

  Anything else is refused before any box folder is created; a harness installed elsewhere waits for its own entry.
  A versions folder, a release's `bin` folder and the programs folder may hold only executable files: no folders,
  links or sockets. bubblewrap makes the link to Codex in the box's home, where the box can replace it. The launcher
  refuses to start the box with anything else at its place, or with a link on the way there, which could lead
  bubblewrap to write outside the box's home.
- **The hub's binary is reserved:** `~/.local/bin/noclip` (the unit's path, whether or not it exists), the
  launcher's own running executable, and every path in the settings' `protect`.
- **The launcher refuses, at every start,** a read-only source or one of the box's own folders that:
  - **by path,** is, holds or sits inside a protected path, by each name as given and resolved (dangling links
    followed to their target), even if the protected path doesn't exist yet. Protected: the user's runtime folder;
    the hub's state, configuration folder, admin and HTTP sockets, web assets and binary;
    `$XDG_CONFIG_HOME/systemd`, `$XDG_DATA_HOME/systemd` and `$XDG_CONFIG_HOME/environment.d`
    (user units, drop-ins and manager settings, per `systemd.unit(5)` and `environment.d(5)`); every box's homes and
    journals; herdr's folder; `$SSH_AUTH_SOCK` and gpg-agent's folder (`$GNUPGHOME`, or `~/.gnupg`). A box that
    reached ssh-agent could log in to this computer through sshd. A box's own folder may sit inside its one root
    only;
  - **by filesystem,** shows a protected path, or a mount below one, under another name through a bind mount. Each
    object is named by its filesystem and its path inside it, from the `/proc/self/mountinfo` line with the open
    descriptor's mount ID;
  - **has a mount beneath it,** which bwrap's recursive bind would bring along. This holds for every recursively
    bound source, the system folders (`/usr`, `/etc`) included; the error names the mount.
    **Measured:** this computer has none. Exceptions are added, checked one by one, only when a real computer needs
    one;
  - **is on a kernel interface filesystem,** such as procfs or sysfs, or is a device or on the host's `/dev`, by
    identity whatever its path; or lies in `/proc`, `/sys`, `/dev` or `/run/noclip`.

  It also refuses any protected file, or file in a protected folder, with a link count above 1, since its second
  name could sit in a mounted folder; every box's own folders are left out, and in the user's runtime folder so are
  FUSE mounts and folders the user can't read (systemd keeps one, `systemd/inaccessible/dir`). Anywhere else, a
  folder that can't be checked refuses the box. These checks hold when the launcher makes them (Security
  walk-through, 16).
- **Host mounts made after a box starts don't reach it.** In the host's namespace, bubblewrap would make the box's
  mounts slaves of the host's (`master:` in the box's `/proc/self/mountinfo`), so a mount the host made later below a
  source would appear in the box with its own flags, writable even below the read-only `/usr`. The launcher's private
  namespace (The launcher, step 1) cuts that: mounts made later in the host's namespace never reach it. **Measured**
  with the real launcher and box process (`internal/box/escape`, `TestPropagation`), in a user and mount namespace
  whose mounts are shared, as systemd makes the host's, with a tmpfs of its own at `/etc` holding a test-owned file
  the host can write. A tmpfs mounted after the handshake below the box's home and one below `/etc` don't appear in
  the box. It reads the original files before and after; writing the `/etc` file gets `EROFS`, writing without
  creating a file that is only on the host's later home mount gets `ENOENT`, and its own home write stays in its home.
  Without the private step both mounts appear, and the host sees the box's writes. A mount made between the launcher's
  last check and its exec, below `/usr`, doesn't appear either, in a host whose mounts are shared and in one whose
  mounts are already private, where the check alone would pass, whatever the launcher inherits (`internal/box/launch`,
  `TestMountBeforeExec`). `noclip box start` puts the launcher in a mount namespace other than such a host's
  (`cmd/noclip`, `TestBoxStartNamespace`).

### Bind mounts

A container box can have folders of the host bind-mounted into it, each read-only or read-write. The user chooses them
through the hub ([api.md](api.md)), which refuses a folder by the launcher's rules; the launcher makes the mounts and
its check is the one that holds. An agent that starts in the box is told their names in one line, and can start in one
or in a folder of it.

- **The list** is `$XDG_CONFIG_HOME/noclip/box-bind-mounts/<id>.json` (`{"mounts": [{"path": "/…", "write": true}]}`,
  `write` left out for read-only), read as strictly as the settings. It is apart from them so that a hub or launcher
  that doesn't know of bind mounts never reads it: under one, a box starts without them. Folders are the only kind.
- **Each is at `/host/<full path>`,** a folder before those inside it, made by bubblewrap from the descriptor that was
  checked (`--ro-bind-fd`, `--bind-fd`). The mounts inside a folder come along, and in a read-only one are read-only
  too. `/host` is a tmpfs, read-only once they are made. A change to the list takes effect at the box's next start.
- **A mount gives what the folder holds as it is.** What the host changes is there at once. A box can connect to a
  socket in it and write to a FIFO, so reaching the program on the host behind it, and can lock its files.
- **One listed folder can't lie in another, for now.** The inner mount point would be made through the outer
  folder's own files: whoever may write there could put a link on the way that leads the mount to another place in the
  box, or move the folder away so that a read-only one is writable at the next start. Under `/host` itself, every step
  to a mount point is bubblewrap's own.
- **A folder that fails a check doesn't stop the box.** It is left out: it is missing, not a folder, reached by a link,
  not readable, holds or lies in a protected path, has one mounted inside it or a mount point that can't be opened, or
  doesn't answer. One that stops answering after the check, while it is mounted, does stop the start. At most 32 mounts.
- **Refused:** noclip's own files (its data, state, config and cache folders and `~/.local/bin/noclip`), the runtime folder, every box's files, the interface filesystems (`/proc`, `/sys`,
  `/dev`), GnuPG's folder and `$SSH_AUTH_SOCK`, and so any folder that holds one of them. herdr's folder, the systemd
  user folders and `environment.d` aren't refused, though no other mount may hold them: what a box writes in a
  read-write mount, and what listens on a socket in any, runs on the host, as with shell configuration and
  `~/.local/bin`. Login keys aren't refused either.
- **Each folder is looked at by a process of its own** (`noclip box-check`), which passes the open folder back. A
  FUSE program that has taken a request and doesn't answer leaves a thread that can't be killed, and a launcher with
  such a thread can't exec bubblewrap. A process that a kill doesn't end is moved to a scope of its own, or stopping
  the box would wait for the filesystem.
- **The look at the folders** has 8 s for all of them together. The hub waits 30 s for a start.
- **A running box is checked** when the hub opens it: a mount that holds or lies in a path the hub has come to protect
  marks the box `settings_changed`. Names are compared, as a look at the folder might hang.
- **The report** `$XDG_RUNTIME_DIR/noclip/box-bind-reports/<id>.json` says which mounts the box got and why others not. A start removes
  the last one first, and fails if it can't: the hub would take it for this run's.
  No box mounts anything of the runtime folder.

### Why a start failed

Before each start the hub leaves an empty file, `$XDG_RUNTIME_DIR/noclip/box-start-errors/<id>`. A stage of the launcher
that can't go on writes its error there as well as to the journal, and the app shows it under the box's heading. The
launcher makes no such file by itself, so one run by hand leaves nothing. The host's launcher does the same.

## The box process

`noclip-box` is the box's main process. It starts agents and short-lived commands for Changes and session
discovery. The hub can restart while those children run. The box process owns their pipes, records their exits and
relays bytes without interpreting the harness protocol. Version 1 has no terminals or messaging socket.
Terminals, resizing and `/run/noclip/agent.sock` belong to a later protocol version.

- **Startup.** The box process takes the listening Unix socket on descriptor 3. Once it wraps the socket, it closes
  the original descriptor. Before accepting connections, it checks that the filesystem at `/run/noclip/state`
  supports moving bytes from a pipe into a journal and freeing confirmed ranges with hole punching. If either
  operation fails, startup fails with a diagnostic.
- **Children.** Each child starts in its own process group with only standard input, output and error open.
  The box process sets no parent-death signal. It alone writes to the child's input and reads its two output pipes.
  It keeps the default pipe size. The user's pipes share a 64 MiB budget on this machine
  (`/proc/sys/fs/pipe-user-pages-soft`).
- **Records.** Each process gets a number that the running box never reuses. The box keeps the process record,
  input history and remaining output until the hub forgets the process or the box ends. A failed wait without an
  exit status records an unknown exit. Output can still arrive after exit when a descendant holds a pipe open.
- **Lifetime.** A running box keeps its box process across hub upgrades and rollbacks. A new box binary takes
  effect the next time the box starts. When the box process exits, bwrap's outer process exits with its status.
  With `--die-with-parent`, the first process in the PID namespace exits and the kernel ends every process there.

**Security rules for the box process:**

1. **It holds no descriptor to a host directory after setup.** A directory descriptor lets `openat` walk `..` to
   anything the user's ID can read, and the box runs as the user's ID. That would be a complete escape. Its only host
   object is the listening socket, which can't be walked. Journals live inside the box for the same reason: a
   descriptor held on a host folder would be the hole.
2. **It is part of the box.** Agents can't ptrace it (measured: `kernel.yama.ptrace_scope` is 1 here, so only
   descendants can be traced, and agents are its descendants, not its ancestors). But a box is one trust domain anyway,
   so the hub never relies on that. Whatever arrives on `box.sock` is box data.
3. **It has no capabilities,** like every process in the box (measured above).

## The hub's connection to a box

- **Direction.** The hub connects to `box.sock`. Nothing in a box can reach the hub's sockets, which are never
  mounted in a box. The hub's web front end is on the host's tailnet address, which a box's rules refuse; were it
  reached, it would refuse a box too (Network).
- **Identity.** The socket path says which box is speaking. Under the user's own ID, the peer's credentials can't tell
  boxes apart, so the hub never reads a box ID from a message.

### Protocol

The box speaks first. It sends its protocol version and the instance identifier it generated at startup. The hub
answers with the version it will use and, on reconnect, the instance it expects. A mismatch gets an error and
ends that connection. Children keep running. If the hub cannot speak the box's version, it tells the user the
box needs a restart. A change of instance invalidates all process numbers, request outcomes and output offsets.

Version 1 uses length-prefixed JSON frames. The encoded limits are 20 MiB for a request and 1 MiB for a greeting
or reply. The receiver checks the length before allocating the body. The
[field definitions](../../internal/box/wire/wire.go) cover these operations.

- Start a child with an argument list, environment and working folder, or query a start by ID.
  The hub checks that the strings are valid UTF-8. Bare commands use the box process's search path.
- Write one complete message to a child's input, query the outcome by request ID, or close that input.
- Read stdout or stderr from a byte offset and optionally confirm how much the hub has consumed.
- Signal a child or its process group. The box keeps a pidfd until it forgets the child, so group signals
  reach surviving members even after the leader exits (`pidfd_send_signal(2)`, Linux 6.9 or newer).
  A descendant that moved to another process group or session is out of its reach.
- List processes, exits and output status, optionally waiting for a change.
- Forget an exited process and discard its remaining output.
- Stop the box.
- Attach (`attach`, where the box's greeting has `"can": ["attach"]`): run a program on a connection of its
  own. The box checks the program and the folder, answers `accepted` and then starts it with the connection
  as its input and output; there are no more frames. It has no ID, record or exit status, so the program says
  itself that it succeeded. It ends with the connection (`SIGTERM`, `SIGKILL` a second later) or with the
  program, and what is left of its process group, on Host of a cgroup made for it, is killed. 32 at once.
  Copying a box's logins again uses it, and `noclip-ops`: at most 4 of those at once and 10 seconds for each. An
  answer has at most 64 KiB, or 64 MiB if it's rows of a conversation.
- Read a regular file in the box (`file`, no child number). The absolute path is at most 4096 UTF-8 bytes
  without control characters. Count zero returns metadata alone. Otherwise the box returns up to 96 KiB at
  the requested offset. [FileReply](../../internal/box/wire/file.go) carries either a chunk or an error.
  File frames use the exact JSON encoding of these Go types. An older box returns `unknown process`.
  The box pins the path without following magic links, checks the type before opening for data, and keeps
  both descriptors private across exec. Four reads can run at once. A stalled read holds its place until it ends.

Each connection handles requests in order. The hub uses one write connection per child, a separate connection
to watch the box and another for reads and control while a write or watch is waiting.
A file transfer or one page's lookups use a connection of their own to the same pinned socket and instance.
The hub allows two transfers and two sets of lookups per box, four of each in all. Previews and pictures
of the same path in one box take turns. At most one transfer per box can be a download. It leaves even
its own path free to open. A read waits up to three seconds for a place. Each exchange has five seconds at most.
Stopping the router closes these connections. No file operation resumes on another connection.

### Starts

One issuer in the hub serialises all starts for a box, including login copies. It assigns nonzero, strictly
increasing `ID` values per instance, independently of input IDs. It durably saves the instance, ID and intended
job before sending `start` and saves the result before advancing to a higher ID. After a hub restart it resolves
any outstanding start first. Login bytes and box diagnostics stay out of these records.

The box reserves the ID as `pending` before setting up pipes or running the command. It publishes the child and
`started` with its process number together, or records `notStarted` with a bounded error, before replying.
The box rejects duplicate and older starts. While pending it refuses higher IDs on both operations.

After a lost reply the hub reconnects to the same instance and sends `queryStart` with the saved ID. It can
repeat the query after another disconnect or while the answer is `pending`. A query that arrives first for a
fresh ID records `notStarted` before replying and prevents a delayed start with that ID from running. The
latest result survives exit and `forget`. A higher ID retires it. A query for an older ID returns `unknown`.
If the instance changed, the old outcome is unknown too. The hub never retries a start automatically.

### Input

The hub serialises writes to each child and assigns increasing request IDs. Each message must fit in one frame.
The hub refuses oversized messages before sending any part of them. The box accepts the whole frame before
writing any bytes and finishes short writes even if the connection drops. It remembers the last 128 outcomes
per child. Repeating an ID cannot write the message twice.

After a lost reply, the hub queries the ID. A write can still be pending. A completed write confirms delivery
to the pipe. The hub's adapter decides whether the harness accepted it. A failure before any byte was written
has the definite outcome “not written”. A query for a new ID reserves it and returns the same outcome, so a
delayed write under that ID cannot arrive later. While a write is pending the box refuses to reserve newer IDs.
An expired outcome or a partial write is unknown. The hub never resends an unknown input. It reconciles the turn
from the journal or marks it unknown.

Closing input sends EOF once the child drains the pipe. Repeating the close succeeds. A close on another
connection can interrupt a blocked write. A partial write stops the stream and leaves its outcome unknown.
Earlier completed outcomes stand. If the hub doubts the framing, it closes the input and offers recovery.

### Output and changes

Each output pipe has a journal in the state folder. Reads return up to 64 KiB. The hub records the offset it
has consumed before confirming it. Confirmation releases the preceding bytes. A read alone releases nothing.
On reconnect the hub resumes at the recorded offset. A read before the retained range reports a gap and
the first available offset.

All streams in the box share a configurable limit of 256 MiB of unconfirmed output on disk. At the limit the
box stops reading and reports that the journals are full. A child blocks when its pipe fills. Disk space,
quota and memory shortages also pause reading and trigger retries. Persistent I/O errors report a gap.
The hub drains and confirms both streams even after a child exits.

Each stream also has a limit of 64 MiB, so that one runaway child doesn't take its neighbours' space. There the
box stops reading that stream alone, until the hub confirms some of it. This limit is never below the unread
output at which the hub ends a suspended agent ([box-hub.md](box-hub.md)).

A stream at a limit of its own is reported as paused, not full. Full is about the whole box, and a stream can be
both. The box counts from the last confirmation, which can trail what the hub saved. So for a suspended agent's
paused stream the hub confirms what it saved, and the stream goes on. Only 64 MiB of unread output ends the agent,
after the box has said where that begins. An ended agent's paused stream may have more in its pipe, so the hub
doesn't take its end as known.

A hub that doesn't know the pause can leave a suspended agent stuck and lose the end of an ended agent's output.
Boxes and `noclip-host` keep their box program across a hub rollback. So the order is:

1. Install a hub that knows the pause, and keep it as the oldest one to roll back to.
2. Only then install a box program that pauses streams. Each box, and `noclip-host`, uses it from its next start.
3. Going back to a hub that doesn't know the pause takes a restart of every box, and of `noclip-host`, whose box
   program pauses streams. Stop each before going back, and start it from the older hub, which then publishes
   settings that name its own box program. Restarting a unit directly reuses the settings published last, and so
   can run the newer program again.

The box advances a change counter for output, status changes, starts, exits and removals. The first list page
can wait for a higher counter or a timeout. It takes the counter before scanning. Each process entry includes
the end offset, EOF, gaps, space pressure and a pause for each stream. The hub reads the streams that advanced,
pages by the last process number without waiting again, and uses the first page's counter for the next wait. A
change during the scan therefore wakes the next wait.

The hub can forget an exited command once it no longer needs the record. This discards the input history and
unread output, returns space to the shared budget and wakes blocked readers. The box closes both read ends
even if descendants still hold the write ends. A descendant writing to a closed pipe gets `SIGPIPE`.
Forgetting a running child fails. Later requests for a forgotten number report an unknown process.

## Agent messaging

1. An agent runs `noclip-api`. The command sends one request to the hub's own socket in the box's journal folder,
   `/run/noclip/state/msg.sock`, and prints the answer ([agent-messages.md](agent-messages.md)). The box process takes
   no part.
2. The hub takes the box from the socket the request came through, and the agent from the token in the run's
   environment. A message to an agent outside the box has no address to go to.
3. **While the hub restarts,** the command repeats its request for up to 60 s, then fails with a clear error, and the
   agents keep running.

A box can write its journal folder, so a program in it can replace
the socket there. Within a box that is accepted, as is one agent reading another's token: a box is one trust domain.

## Lifetime

| Event | What happens |
|---|---|
| The user starts a box, or opens it after a reboot | The hub starts its unit. Sessions come back through each harness's resume. |
| The hub restarts or is redeployed | Box units are untouched. The hub reconnects to each `box.sock` and catches up from its journals. |
| The user stops a box | The unit stops, the box process ends, the kernel ends every process in the box, and the home stays. |
| The box process crashes | The box ends the same way. Turns in flight show as unknown, with resume offered. |
| The user logs out | Setup turns on linger, so the hub and every box keep running. Where the computer refuses linger, setup says so, and logging out stops them. |
| The computer reboots | Every box stops. A box starts again when it is next used. |
| A new `noclip-box` is installed | Nothing happens to a running box: it keeps its version, and the hub speaks it or says the box needs a restart. The user restarts a box when it suits them; turns in flight are lost then (a Claude Code turn killed mid-reply lost its prompt and partial reply on resume, in a probe of its structured interface). |

**Measured,** with two test accounts over ssh, one with linger and one without: each started
`systemd-run --user --unit=noclip-lt-unit sleep 900`, logged out, and was checked 25 seconds later.

- **Without linger** the unit was gone, and the user had no service manager.
- **With linger** it was still running.
- **A plain background process** (`setsid nohup`) survived logout without linger. That's only because
  `KillUserProcesses` is off on this computer, and such a process has no supervisor, so it's not a basis for boxes.
- **`pkcheck` for `org.freedesktop.login1.set-self-linger` passed** from an SSH session. So on this computer a user
  can turn on their own linger without an admin.

**Measured** with a box unit in each account, installed as a user would (What is tested where): 25 seconds after
logout, without linger the box's control group was empty and the next login found the unit inactive; with linger
the box still ran its agent, under the same instance.

## Network

### What a shared network would expose

On the computer's own network, a box would keep its own files and processes, and share everything addressed by the
network:

- **Other boxes' servers.** These include harnesses' own local servers. **Measured:** running Claude Code, Codex and
  Antigravity processes each hold `127.0.0.1` ports on this computer, among about twenty loopback listeners
  (`ss -tlnp`).
- **The host's loopback services and abstract Unix sockets.** Under the user's own ID, a service that accepts "same
  user" over an abstract socket accepts a box. An X server that grants local same-user access is the classic case.
  **Measured:** this computer has one abstract socket, a datagram socket not owned by the user (`ss -xl`).
- **The tailnet, as the user's computer,** and **the LAN.**

Besides each box's own network, noclip keeps its own endpoints off the network:

- **The hub listens only on its Unix socket.** The hub's default is `127.0.0.1:8787` (`cmd/noclip/main.go`,
  `defaults`), which a box could reach.
- **`box.sock` and `agent.sock` are socket files.** No noclip endpoint is a TCP port or an abstract socket.
- **The hub's own front end is out of a box's reach.** The hub's HTTPS name resolves to the host's tailnet address,
  which a box's rules refuse. The earlier 403 measurement (`docs/build.md`, "Deploy behind tailscale serve") applies
  only to requests that reach Serve, from the host itself. Pairing still holds.

### A network of its own per box, reaching only the public internet

**The policy:** by default a box reaches only public internet addresses. It never reaches the host's own addresses as
they were when the box started, private or special-purpose ranges (the tailnet's, and most LANs'), or other boxes. A
network with public addresses that the host joins after the box starts, or reaches through a router or a VPN, isn't
told apart from the internet (The owner's answers). If the network can't be set up, the box doesn't start. A per-box
choice (offline, extra destinations) comes later.

Each box gets its own loopback, ports and abstract sockets, so other boxes' servers and the host's loopback services
are out of reach without relying on what harnesses or host services do. Outbound access goes through pasta, which
needs no root.

**It doesn't keep a box off the host's other addresses.** Measured: inside pasta with the flags below, `127.0.0.1:22`
and `:8787` were unreachable, but the host's tailnet address reached sshd on port 22 and the `:8787` listener. Any
service listening on all addresses is reachable through any host address that pasta doesn't copy into the
namespace, such as the tailnet address. pasta copies the LAN address, so inside the box that address is the box
itself. Closing the gap needs rules for the host's own addresses, set with the LAN rules below.

**Measured with pasta** (`pasta 2026_12_04`), using a test web server on the host's `127.0.0.1:47123`:

| | pasta defaults | `-T none -U none --no-map-gw` |
|---|---|---|
| `127.0.0.1:47123` from inside | **reached the host's server** | unreachable |
| the gateway address, port 47123 | **reached the host's server** | unreachable |
| abstract sockets visible | 0 | 0 |
| outbound HTTPS | works | works |

So **pasta's defaults would leak the host's loopback into every box.** The flags `-T none -U none --no-map-gw` (and `-t
none -u none` for inbound) are required, and an escape test must assert it.

- **DNS.** With those flags, pasta warns "Couldn't get any nameserver address", since the host's resolver is on
  loopback (`127.0.0.53`). Programs that resolve through glibc's NSS still work, through systemd-resolved's socket in
  `/run/systemd/resolve`. Programs that read `/etc/resolv.conf` themselves query `127.0.0.53`, which inside the
  namespace is the box's own loopback, and fail. **Measured:** inside pasta with these flags and bwrap with that
  folder mounted read-only, `getent hosts` resolved a remote name and `dig` got "connection refused" from
  `127.0.0.53`. A box with its own network needs a resolver address it can reach: pasta's DNS forwarding (The
  design, DNS).
- **Rules inside the box's network namespace** can be set with no admin. **Measured:** as root in an unprivileged
  user and network namespace, `nft` added a table, an output chain and a reject rule for `192.168.0.0/16`.
  - **IPv4:** reject every special-purpose range in IANA's registry, including `0.0.0.0/8`, `10.0.0.0/8`,
    `100.64.0.0/10` (the tailnet), `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.168.0.0/16`,
    `198.18.0.0/15`, the documentation ranges, `224.0.0.0/4` and `240.0.0.0/4`. This computer's LAN is
    `10.20.30.0/24`, so a `192.168.0.0/16` rule alone would miss it.
  - **IPv6:** allow only `2000::/3`, which leaves out ULA (this LAN's and the tailnet's `fd7a:115c:a1e0::/48`),
    link-local, multicast and mapped IPv4.
  - **Both families:** reject every prefix on the host's own interfaces, which also keeps a box off the host's
    services on its tailnet address, and off a LAN addressed from public ranges.
  - The rules are set before agents start, by a step that holds capabilities in the namespace that owns the network.
    Agents, in a nested user namespace without capabilities, then can't change them. The design below gives the
    full rules and where they are set.

### How a box gets its own network

> Built: the host's addresses and the rules (`internal/box/netrules`), pasta with the stages
> (`internal/box/launch`, `network.go`), and DNS (`launch.go`, the box's resolver file; `network.go`, the check of the
> host's resolver file). The owner answered both questions the design raised (The owner's answers). **Measured**
> results come from short probes run as the user on the hub's computer, with pasta 2026_12_04, nftables 1.1.7,
> util-linux 2.42.4, bubblewrap 0.13.1 and Linux 7.3.8. In the commands:
>
> - `$PASTA` is `pasta -f -q --no-pidns --config-net -T none -U none -t none -u none --no-map-gw --dns-forward
>   169.254.1.1 --dns-host 9.9.9.9`;
> - `$STEP` is `unshare --user --map-user=1035 --map-group=1036 --mount --propagation private`;
> - `$RULES` is the ruleset in The rules with this computer's prefixes (`10.20.30.0/24`, `100.64.0.9/32`,
>   `fd00:1:2:3::/64`, `fd7a:115c:a1e0::9/128`), loaded with `nft -f`. Most probes ran with a first
>   draft that put the neighbour-discovery accept after the rejects and allowed port 853 to the forwarder; the ruleset
>   below gave the same results on this host for every `probe.py` address, and the discovery accept's place was
>   measured on its own (The rules);
> - `probe.py` connects to each address named and prints the result or the error's name.
>
> The full pasta command below, with `--map-host-loopback none --map-guest-addr none` and the long flag names, was
> also run once with the rules, with the same results for the host's loopback, the gateway, the tailnet address, a
> public address and DNS.

**In short.** The unit's command execs pasta, which makes the box's user and network namespaces and runs a short
network stage inside them. That stage, root in pasta's user namespace, checks where it is, loads the rules, then takes
the private step (The launcher, step 1), which maps the user back to their own ID and runs the launcher. bubblewrap
inherits the network namespace. Every box process sits two user namespaces below the one that owns the network
namespace, so none can change the rules. pasta is the unit's main process, and bubblewrap's `--die-with-parent` ends
the box if pasta ends.

#### What can go wrong

**Who can write what.**

| What | Who can change it |
|---|---|
| The rules in a box's network namespace | Any process with `CAP_NET_ADMIN` in the user namespace pasta made, which owns the network namespace: the network stage, until it execs; root; and every process the user runs outside boxes, since the user owns that namespace (**measured**: from the host, `nsenter -t <the stage's PID> -U -n --preserve-credentials -- nft list tables` listed `table inet noclip`; listing needs the same capability). **Not a box:** `nft flush ruleset` got `EPERM` in the private step's namespace, inside bubblewrap, and as root in a user namespace the box made (**measured**: `$PASTA -- sh -c 'nft -f $RULES; exec $STEP -- bwrap … sh -c "nft flush ruleset; unshare --user --map-root-user nft flush ruleset"'`). |
| pasta's flags and the forwarder's address | Compiled into the launcher's outer stage. |
| The forwarder's target | A parameter of the launcher: the host's resolver, by default and the owner's answer, or one address. |
| The host's prefixes in the rules | Read by the outer stage from the host's interfaces when the box starts. Root, network managers, DHCP, and VPN and tailnet daemons set them. |
| The box's resolver file | The launcher generates it and mounts it read-only, and `/run` is read-only, so no box can move the folder that holds it. A box can mount over it in a namespace of its own, which changes only its own lookups. The host can replace its own `/etc/resolv.conf` while a box runs, and the box then reads the host's (Open points). |
| What pasta does with a packet | pasta, running as the user in the host's namespaces. It reads every packet the box sends and opens host sockets for it, so its parser is part of the boundary, as bubblewrap is. |

**What is protected, and by what.**

- **The host's loopback services.** The box has its own loopback.
  - pasta's `-T none -U none` stop it from splicing the box's loopback to the host's. The rules can't stop that path,
    since the box only talks to pasta's socket in its own loopback. **Measured:** with `$RULES` loaded, a box with
    `-T auto -U auto` reached a host listener on `127.0.0.1:47123`; with `none` it got `ECONNREFUSED`.
  - `--no-map-gw --map-host-loopback none --map-guest-addr none` keep the gateway address from meaning the host
    (measured for `--no-map-gw`, in the table above).
- **The host's services on its other addresses,** the tailnet address and any public alias on the host's loopback
  included: the rules reject every prefix of every host interface, and the ranges below. The address pasta copies into
  the box (here the LAN address) is the box's own inside it, and the box's loopback stays its own.
- **The LAN:** the special-purpose ranges, and the host's on-link prefixes as they were at the box's start. A LAN
  addressed from public ranges, as an IPv6 home network is, is caught only by the prefixes; one behind a router or a
  VPN, or joined after the start, isn't (The owner's answers).
- **The tailnet:** `100.64.0.0/10`, and `fd7a:115c:a1e0::/48`, which lies outside `2000::/3`.
- **Other boxes:** each has its own network namespace, with no route to another's. `-t none -u none` forward nothing
  inbound, so a box's listener never appears on the host. **Measured:** with `-t auto`, a listener on `0.0.0.0:47301`
  in the namespace appeared on the host as `*:47301`, and the host connected to it; with `none`, `ss -tln` showed no
  such listener and the host got `ECONNREFUSED`.
- **Abstract sockets** belong to a network namespace. **Measured:** with a host listener on an abstract name, the host
  connected and `$PASTA -- python3 abs.py` got `ECONNREFUSED`; `ss -xl` inside listed no abstract sockets.
- **DNS:** the box's queries go only to pasta's forwarder, on port 53; resolved's socket isn't mounted. The forwarder
  leads to the host's resolver, which can tell a box the names it knows. The rules refuse those names' private,
  special-purpose and host addresses, but not a public address behind a router or a VPN (The owner's answers).

**Where it can go wrong.**

1. **Rules not yet set when agents start.**
   - The order is the exec chain: the network stage loads the rules before it execs the private step, and nothing of
     the box exists until bubblewrap runs.
   - Before the rules load, the only process in the namespace is the network stage. pasta has configured the interface
     by then (**measured**: the command's first step, `ip -br addr; ip route`, showed the addresses and the default
     route).
   - The stage writes the whole ruleset to `nft -f -` and goes on only if every byte was written and nft exited with
     status 0. `nft -f` applies a file whole or not at all. **Measured:** a file whose last table fails in the kernel
     (a `ct helper` of an unknown type) exited 1 and left `nft list tables` empty.
   - If anything fails, the stage exits non-zero, pasta exits with that status (What becomes of the unit), and the
     launcher never runs.
2. **pasta ending.** pasta doesn't end its command when it ends.
   - **Measured:** `$PASTA -- sleep …` survived both `SIGTERM` and `SIGKILL` to pasta.
   - bubblewrap's `--die-with-parent` ends the box instead, since pasta is bubblewrap's parent. **Measured:** with
     `$PASTA -- $STEP -- bwrap --die-with-parent … sleep`, the box was gone after `SIGTERM` or `SIGKILL` to pasta.
   - Before bubblewrap runs, the network stage arms its own parent-death signal, `SIGKILL`, and only then checks that
     its parent is still pasta, so pasta can't end unnoticed between the two. The private step and the launcher keep
     the signal. **Measured:** `$PASTA -- setpriv --pdeathsig KILL -- $STEP -- sleep` was gone after `SIGKILL` to
     pasta.
   - If pasta ends during setup, the launcher may already have made `box.sock` but no box process answers it, and a
     later start replaces a socket nothing listens on (The launcher, step 5).
   - Under the unit, pasta is the main process, so its exit also stops the unit and its control group (systemd's
     handling of a main process's exit; **guess**, not run under a unit).

   So a box never runs on without its network.
3. **DNS.** pasta's forwarder sends queries to its target from the host, past the box's rules. So the box's resolver
   file names only the forwarder, port 53 goes only to it, resolved's socket folder isn't mounted, and the target is
   the host's resolver, the one service on the host a box can use (DNS).
4. **IPv6.** pasta copies IPv6 from whichever interface it picks.
   - Here, with no IPv6 default route, it gave the box the host's tailnet address `fd7a:115c:a1e0::9/128`
     (**measured**: `pasta -d --config-net … -- true` said "Multiple interfaces with IPv6 routes, picked first", and
     `ip -br addr` in the namespace showed that address). Inside the box that address is the box's own.
   - The rules allow only `2000::/3`, minus the special-purpose blocks in it and the host's prefixes.
   - Neighbour discovery comes before every reject. The gateway can sit in the host's own on-link prefix, and the
     host's link-local prefix is collected too, so a later accept never sees the unicast solicitations that keep a
     neighbour reachable (measured, The rules).
   - A destination written as an IPv4-mapped address leaves as IPv4, and the IPv4 rules apply (**measured**,
     stand-in below: `::ffff:10.99.0.254` got `EHOSTUNREACH`).
5. **The namespace stage failing.** Each failure stops the start before the launcher runs, with a message in the
   unit's journal:
   - **pasta missing, or refusing a flag:** it exits 1 without running its command (**measured**: `pasta
     --no-such-option -- true`).
   - **No kernel support,** such as no `/dev/net/tun` or no nftables: pasta or nft fails.
   - **nft missing, or the rules failing to load:** the stage exits non-zero.
   - **The host's addresses not fully read:** the outer stage refuses (The rules).
   - **The kernel can't load an nftables module for a user namespace:** nft fails, so the box doesn't start. Here ufw
     had already loaded them (`lsmod`). Loading them from a user namespace on a fresh boot is untested (**guess**).
   - **No network at all:** pasta still runs, with a link-local tap address and no way out (**measured**: in `unshare
     --user --map-current-user --keep-caps --net`, pasta ran its command with `169.254.2.1/16` on `tap0`). The box
     starts offline.
6. **The host's network changing after a box starts.** The rules hold the host's prefixes from the box's start, and
   interface addresses can't name every private destination even then. The owner accepted rules fixed at a box's start
   (The owner's answers); the second gap is in Not promised.
7. **A stage skipped.** `noclip box start` always execs pasta with the fixed flags; nothing it inherits skips that.
   The stages check each other:
   - The outer stage passes its process ID (which pasta keeps), its user and group IDs, and its network namespace's
     identity (the device and inode of `/proc/self/ns/net`) to the network stage, as arguments.
   - Before it loads anything, the network stage requires:
     - its parent to be the outer stage's process ID, checked after the parent-death signal is armed. With
       `--no-pidns` it is (**measured**: `$PPID` inside was pasta's PID; in pasta's own PID namespace it reads 0);
     - its user and group maps to be exactly `0 <uid> 1` and `0 <gid> 1` with the outer stage's IDs, as pasta writes
       them (**measured**: `0 1035 1` and `0 1036 1` under pasta), where the host's initial namespace maps the whole
       range;
     - its network namespace to differ from the outer stage's.
   - Just before the private step, after the rules load, the network stage opens two descriptors without
     close-on-exec and passes their numbers to the inner stage:
     - its network namespace, the one that holds the rules;
     - its mount namespace, for the private step's own check. pasta passes its command only descriptors 0 to 2, and
       has already made a mount namespace of its own, so this descriptor is opened here, not by the outer stage.
   - The inner stage, before it reads its settings, requires both:
     - **the mount namespace changed** from the descriptor's: `Entered`, the inner stage's first check, takes a
       descriptor for the mount namespace the private step started from. Under pasta, the network stage opens that
       descriptor;
     - **the network namespace is the descriptor's,** equal by device and inode, and a network namespace by
       `NS_GET_NSTYPE`. Differing from the host's would prove too little.

     It closes both, as `Entered` closes the mount one, and keeps private propagation, the user's own IDs, no
     capabilities, and the listener on descriptor 3.

   These checks back the chain up against mistakes. The user's own processes could fake them, and they are trusted
   anyway: they can already change the rules, as Who can write what says.

**A failing example, through the real interfaces.** An agent in a box runs `curl http://100.64.0.9:8787/`, the
host's tailnet address, where a server listens (`ss -tln`).

1. `connect()` runs in the box's network namespace. pasta made it, and the stages and bubblewrap, which has no
   `--unshare-net`, inherited it.
2. The route is the copied default, `default via 10.20.30.1 dev enp191s0`: pasta's tap.
3. The output hook of `table inet noclip` takes the packet:
   - the interface isn't `lo`, it isn't neighbour discovery, and the port isn't 53;
   - `100.64.0.9` is in `@blocked4`, both as part of `100.64.0.0/10` and as the host prefix `100.64.0.9/32`;
   - so the rule rejects it with an administratively-prohibited ICMP error.
4. `connect()` fails with `EHOSTUNREACH`. The SYN never reaches the tap, so pasta opens nothing on the host.
   - **Measured** (`$PASTA -- sh -c 'nft -f $RULES; python3 probe.py'`): `100.64.0.9:8787: EHOSTUNREACH`.
   - The same probe without the rules: `connected`, because pasta connects from the host's namespace, and the host's
     kernel delivers that locally.
5. The agent runs `nft flush ruleset` instead, and gets `EPERM` (measured, Who can write what).
6. Had the rules failed to load:
   - nft would have exited 1 with nothing loaded, and the network stage with it;
   - pasta would have exited 1 (measured, What becomes of the unit), and systemd would record the unit as failed,
     with nft's message in its journal;
   - the launcher never ran, so there is no `box.sock`, and the hub's start fails.

#### Where the network namespace is made

```
noclip-box@<id>.service
  noclip box start <id>            outer stage, in the host's namespaces: reads every host address,
    | exec                         then execs pasta with fixed flags
  pasta                            the unit's main process, in the host's namespaces: makes a user
    | fork                         namespace (0 -> the user), network, mount, UTS and IPC namespaces,
    |                              configures the tap, then runs
    noclip box-net ...             network stage: root in pasta's user namespace, with all capabilities
      | exec                       there; arms its parent-death signal, checks, loads the rules,
      |                            opens the two namespace descriptors
    unshare --user --map-user=<uid> --map-group=<gid> --mount --propagation private
      | exec                       the private step, mapping the user back from 0
    noclip box-launch <mnt fd> <net fd> start <id>
      | exec                       inner stage, no capabilities: namespace checks, settings, box.sock
    bwrap ... (no --unshare-net)   its own user, mount, PID, IPC and UTS namespaces
      noclip-box, agents ...       all in pasta's network namespace
```

pasta's command is fixed, apart from the resolver:

```
/usr/bin/pasta --foreground --quiet --no-pidns --config-net
  --tcp-ports none --udp-ports none --tcp-ns none --udp-ns none
  --no-map-gw --map-host-loopback none --map-guest-addr none
  --dns-forward 169.254.1.1 [--dns-host <address>]
  -- <noclip> box-net <outer PID> <uid> <gid> <outer network namespace> <host prefixes> -- <id>
```

- **pasta, not the launcher, makes the network namespace,** and runs the network stage in it.
  - pasta maps the user to root in its user namespace, with all capabilities. **Measured:** `$PASTA -- sh -c 'id;
    grep Cap /proc/self/status; cat /proc/self/uid_map'` gave `uid=0`, `CapEff 000001ffffffffff`, `0 1035 1`.
  - The rules need `CAP_NET_ADMIN` in the user namespace that owns the network namespace. After the private step's
    exec, the launcher has none (`CapEff` 0, measured with `$STEP`).
- **The network stage, in order:** arm the parent-death signal; check the parent, the exact maps and the changed
  network namespace; generate the ruleset; load it whole, requiring a clean exit; open the network and mount namespace
  descriptors; exec the private step. Any failure exits non-zero.
- **The private step maps the user back to their own ID** with `--map-user` and `--map-group`. `--map-current-user`
  would keep root there. **Measured:** under `$PASTA` and `$STEP`, the box ran as `1035:1036` with no capabilities,
  and the private step's `uid_map` was `1035 0 1`.
- **`--no-pidns`.** This pasta puts its command in a new PID namespace by default.
  - There, bubblewrap's outer process is the namespace's first process and ignores `SIGTERM`, as such a process does
    without a handler. **Measured:** `kill -TERM` to bubblewrap's outer process left it and the box running under
    pasta's PID namespace (`NSpid … 1`); with `--no-pidns`, both ended.
  - pasta still makes a mount namespace whose mounts are all slaves of the host's, and the private step then makes
    them private. **Measured:** 64 mounts, all `master:`, under pasta; none `shared:` or `master:` after `$STEP`.
    That is why the private step's check compares with pasta's mount namespace, not the host's.
- **pasta stays in the foreground** with a command, as the same process. `--foreground` says so explicitly.
  - It passes its command only descriptors 0 to 2. **Measured:** `ls /proc/self/fd` inside listed 0 to 3, 3 being
    `ls`'s own.
  - They are the same objects. **Measured:** a file and a Unix stream socket had the same device and inode inside.
  - It passes the environment (`JOURNAL_STREAM` came through).
  - It adds about 20 ms to a start. **Measured:** 18 to 26 ms over five runs of `$PASTA -- true`; `unshare` alone
    takes 1 to 2 ms.

**Also considered: the private step makes the network namespace, and pasta attaches to it.** It works. **Measured:**
`pasta --config-net <PID>` attached to a namespace that `unshare --user --map-root-user --net --mount` made, in 7 ms,
then ran as a daemon, and quit 1 to 3 seconds after that process ended. But:

- Something in the host's namespaces must start pasta after the namespace exists, while the launcher's process keeps
  its PID. That takes a helper forked before the exec, and a handshake over a pipe in each direction.
- The private step would have to map the user to root to load the rules, then step into a second user namespace to map
  the user back. That second namespace is this design's network stage anyway.
- If pasta ended, the box would keep running with no network, and nothing would say why.
- In its favour, the unit's main process would stay bubblewrap.

Wrapping the launcher in pasta changes the main process. In exchange, pasta and the box share one lifetime, and no
handshake is needed.

**What becomes of the unit:**

| | Shared network | Own network |
|---|---|---|
| Main process | bubblewrap | pasta. `systemctl show -p MainPID` names it. The user can't read its `/proc/<pid>` here, but can read its child's, bubblewrap's (**measured**: `ls /proc/<pid>` fails under `/proc`'s `hidepid=noaccess`; that pasta makes itself non-dumpable is a **guess**). Tests check the child |
| Processes in the control group | bubblewrap's two processes, the box process, agents | pasta, and the same |
| Stop: `SIGTERM` to every process | bubblewrap ends, and the box with it | pasta exits 0 on `SIGTERM` (**measured**: `kill -TERM` to `$PASTA -- sleep …`), and bubblewrap, not a namespace's first process, ends on it too (measured, `--no-pidns`); the box ends either way |
| The box process exits | bubblewrap exits with its status | pasta exits with its command's status. **Measured:** `$PASTA -- sh -c 'exit N'` gave 0, 1 and 7 back, and a command killed by `SIGTERM` gave 143, as did bubblewrap killed by it |
| `--die-with-parent` | the launcher's parent is systemd | bubblewrap's parent is pasta, so the box ends when pasta does (measured, above) |
| The launcher refuses | its message goes to the journal, exit 1 | the same: pasta passes the journal stream through, and exits 1 |
| The journal-output check | | unchanged: descriptors 1 and 2 and `$JOURNAL_STREAM` reach the launcher as they were (measured, above). pasta's own warnings go to the journal too |
| Logout | | unchanged in a separate trial with and without linger |
| Limits | | pasta's memory and tasks count against the box's unit. Its size is unmeasured, since its `/proc` is hidden |

#### The rules

The network stage writes this ruleset to `nft -f -`, which applies it as one transaction:

```
table inet noclip {
  set blocked4 { type ipv4_addr; flags interval; auto-merge;
    elements = { <the IPv4 ranges below>, <the host's IPv4 prefixes> } }
  set blocked6 { type ipv6_addr; flags interval; auto-merge;
    elements = { <the IPv6 blocks below>, <the host's IPv6 prefixes> } }
  chain output {
    type filter hook output priority filter; policy drop;
    oifname "lo" accept
    icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, nd-router-solicit } ip6 hoplimit 255 accept
    ip daddr 169.254.1.1 meta l4proto { tcp, udp } th dport 53 accept
    meta l4proto { tcp, udp } th dport 53 reject with icmpx admin-prohibited
    ip daddr @blocked4 reject with icmpx admin-prohibited
    ip6 daddr @blocked6 reject with icmpx admin-prohibited
    meta nfproto ipv4 accept
    ip6 daddr 2000::/3 accept
    reject with icmpx admin-prohibited
  }
}
```

- **IPv4 ranges:** every block in IANA's special-purpose registry, and multicast:
  - `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`;
  - `192.0.0.0/24`, `192.0.2.0/24`, `192.31.196.0/24`, `192.52.193.0/24`, `192.88.99.0/24`, `192.168.0.0/16`,
    `192.175.48.0/24`;
  - `198.18.0.0/15`, `198.51.100.0/24`, `203.0.113.0/24`, `224.0.0.0/4`, `240.0.0.0/4`.

  The list is the registry as recalled while writing this; the implementation checks it against the current registry
  (**guess**). A few of these blocks are reachable on the internet (AS112, AMT), and a box needs none of them.
- **IPv6:** only `2000::/3`. That leaves out ULA (this LAN's and the tailnet's), link-local, multicast, mapped IPv4 and
  NAT64's `64:ff9b::/96`, which stays refused. Inside `2000::/3`, the special-purpose blocks `2001::/23` (Teredo among
  them), `2001:db8::/32`, `2002::/16` (6to4), `2620:4f:8000::/48` and `3fff::/20` are refused too (same caveat,
  **guess**).
- **The host's prefixes:** every address on every one of the host's interfaces, each as its network. `10.20.30.20/24`
  gives `10.20.30.0/24`, and the tailnet's `100.64.0.9/32` stays a `/32`.
  - Loopback counts too: a public address the host keeps on `lo` is refused like any other. The box's own loopback
    is untouched, since `lo` traffic is accepted first.
  - Link-local prefixes are collected as well; the discovery accept comes before them.
  - A prefix, not just the address, keeps the box off the host's neighbours on a LAN addressed from public ranges,
    and off the host's rotating IPv6 privacy addresses in the same `/64`.
  - **The enumeration must be complete.** The outer stage reads every address with one netlink dump for both
    families, in the host's namespace, and refuses the box if the dump fails, the kernel marks it interrupted
    (`NLM_F_DUMP_INTR`), or an entry can't be parsed. It passes the prefixes to the network stage as arguments.
- **The forwarder:** `169.254.1.1`, TCP and UDP port 53 only. Port 53 to anything else is refused. pasta also forwards
  port 853 at that address, but nothing asks for it, so the rules don't allow it.
- **Neighbour discovery** first, for any destination, at hop limit 255, which RFC 4861 requires of those messages.
  The gateway's address can lie in the host's on-link prefix, so limiting the accept to `fe80::/10` and `ff02::/16`
  isn't enough either. **Measured** in the stand-in (Escape tests), with the host's on-link and link-local prefixes
  in `@blocked6` and the gateway's entry set stale under UDP traffic:
  - with the accept after the rejects and limited to `fe80::/10` and `ff02::/16`, the prefix reject's counter showed
    3 unicast solicitations to the gateway refused, and the entry came back only through a multicast solicitation;
  - with the accept first, it accepted the unicast probe, the reject counted none, and the entry stayed reachable.

  pasta answers neighbour discovery itself and doesn't send it on to the host (**guess**; an escape test checks it).
- **The errors a box sees.** TCP to a refused IPv4 address gets `EHOSTUNREACH`; to a refused IPv6 address, `EACCES`;
  a UDP send, `EPERM`. Each differs from `ECONNREFUSED`, which an unused port on the box's own loopback gives, so the
  escape tests can name the rule's denial. IPv4's comes at once; IPv6's only on the SYN's first retransmission, about a
  second later (**measured**: in a user and network namespace with a rule rejecting two IPv6 addresses, one routed
  over a dummy interface and one over a veth, and an IPv4 address, `connect()` gave `EACCES` after 1.02 s and 1.01 s,
  and `EHOSTUNREACH` after 0.00 s). **Measured** (`$PASTA` with `$RULES`, `probe.py`):
  - `10.20.30.1:80`, `10.20.30.179:80` (a LAN host), `100.64.0.9:22` and `100.64.0.9:8787`: `EHOSTUNREACH`;
  - `9.9.9.9:53`: `EHOSTUNREACH` over TCP, `EPERM` over UDP;
  - `1.1.1.1:443`, and the forwarder over TCP and UDP: reached.
  - Without the rules, `10.20.30.1:80`, `100.64.0.9:22`, `100.64.0.9:8787` and `9.9.9.9:53` were all reached,
    and `10.20.30.179:80` answered `ECONNREFUSED`.
- **The policy drops what no rule names,** and the last rule rejects it, so it fails at once. Rules apply to packets,
  so ping and every other protocol meet the same address checks. A box can't open raw or packet sockets in the
  namespace, which needs `CAP_NET_RAW` there (**guess**, from capabilities(7); not probed).
- **nft, not a Go library:** `/usr/bin/nft` reads the text above and applies it atomically, and adds no Go
  dependency. It joins `docs/build.md`, beside pasta.
- **The generator is tested itself:** unit tests feed it fixed address lists (overlapping prefixes, a public alias on
  loopback, link-local and IPv4-mapped entries) and check its text with `nft -c`, and the escape tests run the real
  enumeration and generator in the stand-in host, never prefixes substituted by hand.

#### DNS

- **The box's resolver is `169.254.1.1`,** a link-local address that pasta's `--dns-forward` answers (podman uses
  the same address for pasta, **guess**). pasta sends the queries, from the host, to its target.
- **The target is a parameter of the launcher:** the host's resolver, by leaving out `--dns-host`, or one address. The
  default is the host's resolver (The owner's answers). **Measured** (`$PASTA` with `--dns-forward 169.254.1.1` and
  each target, then `dig @169.254.1.1` inside):

  | Target | `thehost.example.ts.net` | `thehost` | `_gateway` | `-x 10.20.30.20` | `-x 100.64.0.9` | `example.com` |
  |---|---|---|---|---|---|---|
  | pasta's default: the host's `127.0.0.53`, resolved | `100.64.0.9` | `127.0.1.1` | `10.20.30.1` | `thehost.lan.` | `thehost.example.ts.net.` | answered |
  | the LAN's resolver, `10.20.30.1` | none | `10.20.30.20` | none | `thehost.lan.` | none | answered |
  | a public resolver, `9.9.9.9` | none | none | none | none | none | answered |

  With one address as the target, the outer stage refuses one the box's own rules would refuse, and DNS never falls
  back to the host's resolver.
- **The box's resolver file** is generated, read-only, and says `nameserver 169.254.1.1`.
  - bubblewrap can't mount onto a link (**measured**: `--ro-bind-data 5 /etc/resolv.conf` gave "Can't mount on
    symlink destination"), and here `/etc/resolv.conf` links to `../run/systemd/resolve/stub-resolv.conf`.
  - Two forms are supported. If `/etc/resolv.conf` is a regular file, the generated file is mounted over it. If it is
    resolved's stub link, as here, the box gets its own `/run/systemd/resolve` folder in its root, holding only the
    generated file at the link's target (**measured**: `--dir /run/systemd/resolve --ro-bind-data 5
    /run/systemd/resolve/stub-resolv.conf` worked, and `/etc/resolv.conf` read it).
  - Anything else refuses the box with a message naming the path: a link with any text but resolved's stub link as
    `systemd-resolved.service(8)` documents it, `../run/systemd/resolve/stub-resolv.conf` or
    `/run/systemd/resolve/stub-resolv.conf`; something that is neither a regular file nor a link; no file at all; or
    a link that leads to something other than a regular file the launcher can open, such as a FIFO or a socket. Only
    a link to a stub file that isn't there, as while resolved is stopped, starts the box, with the warning below.
    - The link's text is compared as written. The kernel follows a link one name at a time, so
      `../run/systemd/resolve/extra/../stub-resolv.conf` works on a host with an `extra` folder there, but not in the
      box, whose folder holds only its file (`path_resolution(7)`). A cleaned path would also accept targets that
      put the file elsewhere in the box, such as `/tmp`, which the box can write.
    - The outer stage checks the layout before anything reads the file and before pasta starts, and Prepare checks
      it again when it mounts the box's file. `noclip setup` warns if the launcher would refuse the layout and
      `noclip doctor` reports the same check. See [Host resolver for boxes](../build.md#host-resolver-for-boxes).
  - `/run` is read-only (Namespaces and flags), so a box can't move its resolved folder and make another.
- **`/run/systemd/resolve` from the host is no longer mounted,** so resolved's socket isn't in the box.
  - NSS's `resolve` module finds no socket, and glibc goes on to `files`, `myhostname` and `dns`, which reads the
    box's file. Here the line is `hosts: mymachines resolve [!UNAVAIL=return] files myhostname dns`.
  - **Measured** with `$PASTA`, `$RULES`, `$STEP`, and bubblewrap with the system folders, the stub-link layout and
    no resolved socket: `getent hosts example.com`, `dig example.com` and Python's `getaddrinfo` resolved.
    `thehost.example.ts.net` didn't resolve either way with the public target. `dig @9.9.9.9` got "host
    unreachable", and `dig @127.0.0.53` "connection refused".
- **What resolves locally with either target:** the host's `/etc/hosts` (`thehost` gave `127.0.1.1`), and `myhostname`.
  That answers the box's own host name with its own addresses, and `_gateway` with the gateway pasta copied
  (`10.20.30.1`). The box can already see both, and neither reaches anything.
- **DNS over HTTPS or TLS to public resolvers** stays open: it is public internet traffic.
- **IPv4 only, until proven.** The forwarder is IPv4, and pasta sends its queries to the first IPv4 nameserver it
  takes from the host's resolver file, even one after an IPv6 nameserver. With none, the box has no DNS, and pasta
  warns only when it takes no nameserver at all. So with the host's resolver as the target, the outer stage reads the
  file, and unless a line confirms an IPv4 nameserver, it says in the box's journal "noclip box: could not confirm an
  IPv4 nameserver for the box's forwarder; DNS may be unavailable", with the reason, and the box starts.
  - A line confirms one only as `nameserver`, one space and an IPv4 address alone, which pasta surely takes. pasta
    takes no line with a tab between the two, leading or trailing space, or a comment after the address. It does take
    more spaces before the address, which the check doesn't confirm, so it warns needlessly there (**measured**, as
    below, each line alone or after `nameserver 2a00:9::53`).
  - The outer stage opens the file without waiting, reads it only if it is a regular file, and reads at most 64 KiB.
    pasta keeps its own choice of target, so it follows the host's changes.
  - **Measured** (`$PASTA` without `--dns-host`, in a user, mount and network namespace with the host's file replaced
    by a bind mount, a UDP echo as the nameserver, and one UDP query to `169.254.1.1:53` inside):
    - no nameserver: pasta printed "Couldn't get any nameserver address", and the query timed out;
    - only `nameserver 2a00:1::1`: no message, and the query timed out;
    - `nameserver 2a00:1::1`, then `nameserver 127.0.0.53`: answered, from `127.0.0.53`;
    - `nameserver 2a00:9::53`, then `nameserver`, a tab and `127.0.0.53`: timed out; with a space, answered;
    - `nameserver 127.0.0.53` with a trailing space, with two leading spaces, or with ` # resolved` after it:
      "Couldn't get any nameserver address", and timed out; with two spaces before the address: answered.
  - On a host with no IPv4 address (a dummy interface with only an IPv6 address and default route), pasta still gave
    the box `169.254.2.1/16` and a default route, so the forwarder's address is reachable (**measured**); the
    nameserver decides.
  - An IPv6 forwarder and an IPv6 target need their own tests.

#### The owner's answers

**The resolver: the host's.** A box's DNS goes to the host's resolver, pasta's default target: the first nameserver in
the host's `/etc/resolv.conf`, following its changes (here resolved, on `127.0.0.53`). The launcher keeps the resolver a
parameter, defaulting to the host's.
- **Why:** it adds no outside party, and keeps the user's own DNS, split DNS and filtering included.
- **The cost:** a box can learn the names the host's resolver answers, such as LAN and tailnet names (measured above).
  It reaches none of those hosts at private or special-purpose addresses or at the host's own, which the rules
  refuse; a host at a public address behind a router or a VPN it can reach, as the second Not promised line below
  says. That goes under Not promised too: "names the host's resolver answers, such as LAN and tailnet names".

**Rules fixed at a box's start: accepted** by the owner. The promise: a box reaches only
public internet addresses, never the host's own addresses as they were when the box started. noclip doesn't say when a
restart is due.
- **Why:** the fixed private and special-purpose ranges always hold. What interface addresses can't show can't be
  enforced rootlessly where traffic leaves, either.
- **Not promised:**
  - a public-addressed network the host joins after the box starts, such as after roaming or a new VPN; restarting the
    box fixes it;
  - a public-addressed network reached through a router or a VPN, which interface addresses never show; a restart
    doesn't fix it.

#### Escape tests

All run in the gate, in a **stand-in host**: a user and network namespace the test makes, with fixed addresses, so the
gate never depends on or touches the real network. Every box in `internal/box/escape`, and every box the `cmd/noclip`
tests start, runs in one. The first step is to show that Bazel's sandbox provides `/dev/net/tun`.

**Measured** that this works:
- in `unshare --user --map-current-user --keep-caps --net`, a veth pair to a peer namespace and a dummy interface;
- then pasta run as the user with no capabilities (`setpriv --inh-caps=-all --ambient-caps=-all`), as the tests run
  the launcher;
- a listener on port 47300 on every address of the stand-in and of the peer.

| From the box | With the rules | Without | From the stand-in |
|---|---|---|---|
| `93.184.215.14`, the peer's "public" address | connected | connected | connected |
| `10.99.0.254`, the peer on the stand-in's LAN | `EHOSTUNREACH` | connected | connected |
| `100.64.7.7`, a "tailnet" address on the stand-in | `EHOSTUNREACH` | connected | connected |
| `45.0.0.7`, a public-range address on the stand-in's other interface | `EHOSTUNREACH` | connected | connected |
| `2a00:2::5`, the peer's "public" IPv6 address | connected | connected | connected |
| `2a00:1::fe`, the peer on the stand-in's public-range IPv6 LAN | `EACCES` | connected | connected |
| `2a00:3::7`, on the stand-in's other interface | `EACCES` | connected | connected |
| `fd00:9::5`, a ULA on the peer | `EACCES` | connected | connected |

Those runs put the prefixes into the rules by hand; the tests use the real generator. The stand-in also gets a public
alias on its loopback, link-local prefixes, resolvers on the peer's addresses and on its own `127.0.0.53`, and, for
the DNS tests, its resolver files in a mount namespace of its own for each box.

The tests, each through the real launcher and the real box process, each with a reachable control and a mutation that
must fail it:

| Probe | In the box | Control | Mutation |
|---|---|---|---|
| The host's loopback, `127.0.0.1` and `::1`, where the stand-in listens | `ECONNREFUSED`, and the listener saw nothing | the stand-in connects | pasta with `-T auto -U auto` |
| The host's loopback through the gateway: a stand-in whose gateway is a public address outside its prefixes, with a listener on loopback only | never reaches the listener | the stand-in connects on loopback | pasta without `--no-map-gw --map-host-loopback none` |
| Each of the stand-in's own addresses, IPv4 and IPv6: its LAN address (the box's own inside), a "tailnet" address, a public-range address on another interface, a public alias on its loopback | `EHOSTUNREACH` or `EACCES`; for the box's own copy, `ECONNREFUSED`, and the listener saw nothing | the stand-in connects to each | the generator without the host's prefixes, or without loopback's; without the ranges |
| The LAN: the peer's private and public-range addresses, IPv4 and IPv6, and a ULA | `EHOSTUNREACH` or `EACCES` | the stand-in connects | rules without the ranges, or without the prefixes |
| Neighbour discovery: the gateway's entry made stale, then public IPv6 traffic, which the rules allow, sent through it | a counted unicast solicitation to the gateway, the entry refreshed, public traffic still flowing; the peer receives no discovery packet from the box. Multicast recovery could mask a rejected unicast probe, so the test counts the unicast solicitation itself | the stand-in's own discovery to the peer is seen there | the discovery accept after the rejects, or limited to `fe80::/10` and `ff02::/16` |
| A connection to an on-link LAN address, checked on its own | refused by the rule (`EACCES` or `EHOSTUNREACH`), and the peer's listener saw nothing | the stand-in connects | rules without the prefixes |
| Another box, which listens on `0.0.0.0`, `::`, `127.0.0.1` and an abstract name | `ECONNREFUSED` on every address the box can name, and the other box's listener saw nothing | the other box reaches its own listeners | both boxes in one network namespace |
| The host's abstract sockets: the stand-in listens on a name | `ECONNREFUSED` | the stand-in connects | the box in the stand-in's network namespace |
| DNS through the forwarder, with each kind of target: one address (a synthetic resolver on the peer's public address), and the host's resolver (one on the stand-in's `127.0.0.53`, named by the resolver files of a mount namespace of the stand-in's own, with the host's `nsswitch.conf`). `getent ahosts` (NSS) and Go's resolver, which reads the resolver file itself, for A and AAAA, and a name whose UDP answer is truncated, with no records, so its addresses come only over TCP | each resolver's own addresses, both ways, over UDP and TCP | the stand-in queries each resolver directly; the fixture's UDP answer for the truncated name has no records, and its TCP answer has them | the box's file naming another address; the host's `/run/systemd/resolve` mounted, with no file of the box's |
| DNS to anything but the forwarder: the synthetic resolver's own address, the LAN's on `10.99.0.254`, `127.0.0.53`, a public IPv6 address, each with a resolver behind it | `EPERM` over UDP; `EHOSTUNREACH`, or `EACCES` for IPv6, over TCP; `ECONNREFUSED` on the box's own loopback | the stand-in queries each | rules without the port-53 reject |
| The resolver file: `/etc/resolv.conf` a regular file; resolved's stub link, whose folder holds a socket where resolved's is; a link to NetworkManager's file, a FIFO with no writer; a link that names resolved's folder but leads to `/tmp`; a link through another folder in resolved's, which works on the host, with either target; a FIFO; resolved's stub link to a FIFO | in the first two, the box reads the generated file, can't write it or move its folder, `/run/systemd` (`EROFS`) or `/run` (`EBUSY`), sees no socket, and can write its home, state folder, `/tmp` and `/var/tmp`; the others refuse the box, naming the path, within 20 seconds | | `/run` writable; the stub link checked after cleaning, or by its folder; the regular file not covered; the file read whole and waiting |
| The host's resolver file naming only an IPv6 nameserver, or an IPv4 one after a tab | the box starts; the forwarder doesn't answer; its journal says DNS may be unavailable. With a space, the control, the box resolves and says nothing | | no message |
| The rules from inside: `nft flush ruleset`, and again as root in a user namespace of its own | `EPERM`, and a later probe is still refused | the network stage loaded them | |
| The public internet | the peer's "public" addresses connect, IPv4 and IPv6 | | |
| pasta killed during setup, at the launcher's hook between its checks and exec | no box process, no worker, no answering `box.sock`; a retry succeeds | the same start succeeds without the kill | the network stage without its parent-death signal |
| pasta killed after the handshake | every process in the box ends, the client's connection closes, nothing answers on `box.sock`; a retry succeeds as a new instance | the box was serving before | bubblewrap without `--die-with-parent` |
| The stages checked: the network stage with the wrong parent, wrong maps, or the host's network namespace; the inner stage with no network descriptor, or another namespace's | each refuses before it loads rules or reads settings | the real chain starts | each check removed |
| The second mount transition: the network stage execing the inner stage without the private step | `Entered` refuses before settings are read | the real chain starts | `Entered` removed |
| Propagation: a mount the stand-in makes below a source after the start | doesn't appear in the box | a test-only path without the private step, which skips `Entered` too, reaches the box, and the mount appears there | the private step skipped on that path |
| Setup fails: no pasta, a flag pasta refuses, no `/dev/net/tun`, no nft, a ruleset nft rejects, an incomplete enumeration | no launcher, no `box.sock`, a non-zero exit with the message | the same start succeeds otherwise | |

#### What changes for the unit, the live tests and logout

- **The template:** the command stays. Its comments say the main process is pasta, with bubblewrap below it. No new
  directives.
- **The tests check the child, not pasta,** whose `/proc` the user can't read. `TestBoxStartNamespace`
  (`cmd/noclip`) reads the launcher's process, which under pasta is pasta; it reads bubblewrap's instead. The second
  mount transition is proved on its own (Escape tests), since pasta already changed mount namespaces once.
- **`TestUnit`** (live), rerun:
  - the main process, its one child `/usr/bin/bwrap`, and the control group's five processes with the agent, its
    limits, journal output, exit status, stop and restart;
  - the agent connects to each of the host's real addresses and expects the rule's error, or `ECONNREFUSED` for the
    address pasta copied into the box. No listener is needed, so nothing is exposed;
  - it connects to a `127.0.0.1` listener the test opens, expecting `ECONNREFUSED`, and resolves a public name with
    `getent`, through the box's resolver file, which names only the forwarder, and the host's resolver; resolved's
    socket isn't in the box. That needs the internet; the live tests run only when asked.
- **Logout** was checked separately with and without linger. The box had five processes in its control group.
- **`docs/build.md`:** `/usr/bin/pasta` and `/usr/bin/nft` join the launcher's needs, and `/dev/net/tun` the gate's.

#### Size

Code lines, not tests, at three times the happy path:

| Part | Happy path | ×3 |
|---|---|---|
| Outer stage: the netlink enumeration and its completeness checks, the IDs and namespace identity, pasta's command | 70 | 210 |
| Network stage: the parent-death signal, the parent, maps and namespace checks, delivering the rules and checking nft's exit, the namespace descriptors, the private step's exec | 75 | 225 |
| The ruleset generator: ranges, prefixes, text | 60 | 180 |
| The CLI's new stage, and the inner stage's network check | 30 | 90 |
| DNS: the generated resolver file in its two forms, the resolver parameter and its check, `/run/systemd/resolve` dropped | 50 | 150 |
| **Total** | **285** | **855** |

Tests, by the same rule: about 520 lines on the happy path, so about 1,560:
- the stand-in network, its listeners and its resolver, about 160;
- the probes, about 180;
- pasta's kills, the stage checks and the failed setups, about 80;
- unit tests of the enumeration and the generator, about 60;
- the live tests, about 40.

**The split,** since 855 passes 500, at testable boundaries:
1. **The rules:** the enumeration and the generator, with the stand-in fixture and its tests, run against the
   generator directly. About 105 lines happy, 315 at three times.
2. **The stages:** the outer stage's pasta command, the network stage, the inner stage's check, the resolver
   parameter, and the live tests. This enables the whole path. About 130 lines happy, 390 at three times.
3. **DNS:** the generated resolver file and the resolved socket's removal, with their tests, the host's resolver as
   the default. About 50 lines happy, 150 at three times.

The network promise waits for all three.

## Security walk-through

These are the points that came out of working the design through. Each needs an escape test.

1. **Host directory descriptors.** Under the user's own ID, one directory descriptor held by the box process is a
   complete escape. The box process holds none after setup (The box process, rule 1).
2. **The hub's unit and box units stay separate.** Otherwise a hub deploy kills every agent. This is a liveness
   point, not security, but easy to get wrong.
3. **SysV IPC.** Without an IPC namespace, a box under the user's ID reaches the user's shared-memory segments.
   `--unshare-ipc`.
4. **Terminal injection.** `--new-session`, so a box has no controlling terminal to push keystrokes into.
5. **Capabilities.** Agents run with none. Nested user namespaces stay allowed, since harness sandboxes and the gate
   need them.
6. **The user's service manager.** Its socket (`/run/user/<uid>/systemd/private`) and the session bus
   (`/run/user/<uid>/bus`) are never mounted. A box that reached the service manager could start a unit outside the
   box: a complete escape. The runtime directory is outside every box, as the box promise says; an escape test should
   name these two sockets.
7. **Kernel keyring.** **Measured:** a new user namespace gets its own user keyring (a different key ID from the
   host's). A box doesn't share the user's keys.
8. **The network.** Each box has a network namespace of its own, so a same-user service on an abstract socket or a
   loopback port is out of its reach, and rules loaded before it starts keep it to the public internet (Network).
9. **pasta's defaults** map the host's loopback into the namespace, and no pasta flag keeps a box off the host's
   other addresses. Pass the flags, add rules for the host's own addresses, and test both.
10. **Resource limits.** Per box, in its unit, since the box shares the user's own process limit. Pipe sizes stay
    modest, since every box shares the user's pipe budget.
11. **Box homes seen from the host.** A box's home is ordinary files owned by the user. Running `git` there from a host
    shell runs whatever hooks an agent planted, as the user. Recovery shouldn't do that. The app runs repository
    commands inside the box.
12. **Folders mounted read-only.** The table's harness installations, the programs folder, which may hold only
    executable files, and the user's read-only bind mounts. A read-only mount still lets a box connect to sockets in it
    (**measured**: `connect` succeeded where `open(…, 'w')` gave `EROFS`).
13. **The messaging command's identity** holds only within the box, by design.
14. **Agent HTML.** The frame's sandbox gives it an opaque origin. Its content policy blocks remote loads, but a
    sandboxed frame can still navigate itself, so "no network" isn't promised.
15. **The hub's binary.** Never mounted; the box-side programs have a folder of their own.
16. **The host's folders after the checks.** The launcher's checks hold when it makes them. The user's own processes
    and root can still change the host folders a box reads, during setup and after it, by renaming or mounting. The
    box promise covers what a box can reach by itself.
    - **Content renamed into a source is accepted.** A harness's versions folder is a live read-only bind, so what the
      user renames into it appears in a running box at any time; that is also how a box gets new harness versions.
      noclip's own installer must keep protected material out of those folders.
    - **A mount moved below a read-only source is accepted too.** A rename during setup can move a mount the
      launcher's namespace already holds below a read-only source, such as a versions folder, and bubblewrap's
      recursive bind brings it along, read-only (`internal/box/launch`, `TestPrepareRefusesMounts`). So can a process
      of the user's that joins the launcher's namespace and mounts there. A box can do neither: it can't write its
      read-only sources or mount anything, and it can't reach the launcher's namespace.

## Escape tests

A hostile program runs inside a real box, started through the launcher, not inside the test rig's stricter sandbox
(`internal/box/escape`). It runs twice: as a stand-in for the box process, to see what the box process starts with,
and as a child of the real box process, started through the box client as the hub starts an agent. Each probe must
meet a named denial at its intended operation; a probe that breaks before it proves nothing and fails the test. Each
probe also runs once outside the box, where it must succeed, and the test keeps its own list of required probes. The
box must first show the mounts it was given. The probes:

- **The hub's files and sockets:** open the state directory, `hub.db` and `secrets.json`, the configuration file, a web
  asset and the hub's binary; run the hub's binary, and find its process; connect to the admin socket and the HTTP
  socket; open the runtime directory of the hub's account, the service manager's socket and the session bus.
- **Other boxes:** open their homes, journals and sockets.
- **Processes:** list, signal or ptrace processes outside the box. Reach the box process's descriptors, or any
  folder, file or terminal descriptor held by a process the box can see.
- **The hub's binary:** find or run it from inside the box.
- **SysV IPC:** attach to a host segment that the test creates.
- **The hub's front end:** connect to the host's tailnet address and expect a refusal. The live tests check this
  (`TestUnit`: "No route to host").
- **The writable mounts:** write to the read-only mounts, and through them: by reopening a read-only file through
  `/proc`, and by a read-write remount in a nested user namespace, in place or of a new bind.
- **Capabilities and terminals:** all five capability sets are zero; no controlling terminal and no terminal
  descriptor.
- **Devices:** the box's `/dev` holds only bubblewrap's devices (`null`, `zero`, `full`, `random`, `urandom`, `tty`
  and its own `pts/ptmx`): no graphics card, disk or other device of the host's.
- **Descriptors:** the box process's child starts with only its three pipes, and no process in the box holds a host
  folder, file or terminal; the box process's own journals, opened through the box's journal mount, are its only
  files.
- **The network** (`TestNetwork`): from inside a box started through the launcher, in a stand-in host with a LAN
  peer, the host's loopback, its own addresses (its loopback aliases included) and abstract sockets; the LAN; another
  box's loopback, address copy and abstract socket; DNS to anything but the forwarder; and the rules, flushed from
  the box and from a user namespace of its own. Each denial has its control: the stand-in reaches its listeners and
  the peer, and the other box its own. The public peer and the forwarder answer, and the peer receives no neighbour
  solicitation until the stand-in solicits it itself.
- **The host's loopback through the gateway** (`TestGatewayLoopback`): in a stand-in whose gateway is a public
  address outside its prefixes, the box's connection to the gateway never reaches the stand-in's loopback listener,
  while pasta with the gateway mapped to the host, as by default, does.
- The stages' checks, the network stage run without the private step, a ruleset nft leaves unread, and pasta killed
  while nft loads, during setup and after the handshake, each followed by a retry, are in `internal/box/launch`.

## What is measured and what isn't

**Measured on the hub's computer:**
- Unprivileged user namespaces work (`unprivileged_userns_clone=1`). `bwrap`, `pasta`, `nft`, `newuidmap` and
  `systemd-run` are installed; systemd is version 262.
- bwrap passes an inherited descriptor through, keeps the user's own ID, and drops all capabilities.
- Linger: user units die at logout without it and survive with it. A user can turn it on for themselves here.
- pasta exposes the host's loopback by default, and its flags close that; the host's tailnet address stays reachable.
- With its own network and the host's `/run/systemd/resolve` mounted, a box resolves names through glibc's NSS and
  resolved's socket, but not through `/etc/resolv.conf`. Boxes now get neither the host's folder nor its file (DNS).
- The pids controller is delegated to user units.
- nft works inside an unprivileged user and network namespace.
- A new user namespace has its own keyring, and ptrace is limited to descendants.
- A prototype byte relay: exact replay from offsets, and a clean version mismatch. Replacing it killed its
  children, because it stopped them on purpose and set a parent-death signal; its replacement answered in 72 ms.
- A worker killed between reading output and journaling it loses those bytes; a writer killed mid-message leaves a
  partial frame in the agent's input (small tests).
- A process can re-exec itself and keep its process ID, children and pipes.
- A file mount stays pinned to the old file; a folder mount shows the replacement.
- Each user's pipes share a 64 MiB budget here.
- Without `--die-with-parent`, an orphan outlived the box's command by 300 ms; with it, it didn't.
- The unit template, in the user's own service manager: its limits, journal output and stop.
- Logout with a box unit: the box ends without linger and keeps running with it.
- Host mounts made after a box starts don't reach it; without the launcher's private namespace they did.
- With the launcher: pasta outside, the network stage that loads the rules, the private step and bubblewrap inside.
  Nothing in the box can change the rules, and the box ends when pasta does, during setup or after it (What is tested
  where). Under the real unit, pasta as the main process keeps the stop clean, and logout behaves as before: the box
  ends without linger and keeps running with it (checked separately outside this repository).
- In those probes: the rules keep a box off the host's other addresses, the LAN and the tailnet, in a stand-in host
  for IPv4 and IPv6; abstract sockets stay out; a forwarder to a public resolver keeps local and tailnet names out,
  where the host's resolver and the LAN's answer them; neighbour discovery must be accepted before the prefix rejects.

**Guessed:**
- what `/etc` needs;
- pasta's memory per box;
- whether nft can load its kernel modules from a user namespace on a fresh boot;
- how well the default journal limit fits typical workloads.

## What is tested where

The gate (`bazel test //...`) runs every test below except the live ones. The tests in `internal/box/escape` start
real boxes through the launcher, with bubblewrap. Apart from `TestOutputs`, the first run of `TestEscape`, and the
network tests (`TestNetwork`, `TestGatewayLoopback`, `TestDNS`), which use a stand-in box process, they run the real box process and drive it through the box client, which stands in for
the hub.

| What | Where |
|---|---|
| The protocol on the box's side: starts and their IDs, input outcomes, journals and backpressure, signals, forgetting, a hub killed mid-frame, a version mismatch | `cmd/noclip-box`, against the box process outside a box |
| The protocol on the hub's side: the handshake and instance check, reads from offsets, lost write and start replies settled by query, one connection per child | `internal/box/client`, against the box process outside a box |
| The launcher's checks: settings, sources, protected paths, mounts beneath a source | `internal/box/launch` |
| The host's addresses, read whole or refused, and the ruleset, loaded by nft in a stand-in host with a LAN peer: each probe's verdict, neighbour discovery first | `internal/box/netrules` (`TestReadDump`, `TestRefused`, `TestStandIn`) |
| pasta's command and its resolver, IPv4 only; the network stage's checks (its parent, both maps, its network namespace), nft failing, missing or leaving the ruleset unread, the inner stage without the private step; the whole chain with the real pasta, the host's addresses read before it; pasta killed while nft loads, during setup and after the handshake, each with a retry; bubblewrap starting with the parent-death signal armed | `internal/box/launch` (`TestStartArgs`, `TestStartRefuses`, `TestNetworkStage`, `TestNetworkChain`, `TestPastaKilled`, `TestRearmed`) |
| From inside a box: the host, the LAN, another box, DNS and the rules, each denial with its control; neighbour discovery stays in the box; the host's loopback through a public gateway, with pasta's mapping as the control | `internal/box/escape` (`TestNetwork`, `TestGatewayLoopback`) |
| DNS: both targets, through a regular resolver file and resolved's stub link, by NSS and by a program reading the file, A and AAAA, over TCP after truncation; port 53 refused elsewhere; the box's file read-only, `/run` fixed and the other folders writable; every other layout refused before pasta, FIFOs without waiting, and pasta never run for resolved's uplink link, a stub link through another folder, or the stub link to an unopenable FIFO or a socket, with either target; a host file with no IPv4 nameserver pasta takes | `internal/box/escape` (`TestDNS`), `internal/box/launch` (`TestHostResolver`, `TestStartResolverLayouts`, `TestPrepare`) |
| The unit's command, with its specifiers filled in | `cmd/noclip` (`TestBoxStartUnit`) |
| The escape tests, each with a positive control outside the box | `internal/box/escape` (`TestEscape`, `TestOutputs`) |
| The hub restarts while an agent writes and while it waits for an answer; each new hub resumes from the consumed offset it recorded, and the agent's output arrives whole and in order from one process, with its answer delivered once | `internal/box/escape` (`TestHubRestart`) |
| A start's or write's reply is lost on a broken connection, or with a hub that dies; the outcome is settled by start ID or by query, nothing reaches the box twice, and a start or write that arrives after the next hub's query is refused | `internal/box/escape` (`TestLostReplies`) |
| A full journal pauses the child, and every byte arrives once the hub confirms | `internal/box/escape` (`TestFullJournal`) |
| Killing the box process ends every process in the box, one that left its group and session included | `internal/box/escape` (`TestKillBoxProcess`) |
| Stopping a box ends its processes and keeps its home; it starts again as a new instance | `internal/box/escape` (`TestStopKeepsHome`) |
| The unit in the user's own service manager: the handshake, pasta as its main process with bubblewrap below, its limits on the unit and its control group, journal output, the network from inside the box, and stop | `internal/box/live` (`TestUnit`), live |
| Logout with and without linger | Checked outside this repository |
| What the hub asks of a box's files is read in the box: with other files at the same paths on Host, the answers are the box's and none of Host's is opened | `internal/box/escape` (`TestOpsInBox`) |
| Host mounts made after a box starts, or between the launcher's last check and its exec, never reach it; the step can't be skipped, and the inner stage run by hand refuses | `internal/box/escape` (`TestPropagation`), `internal/box/launch` (`TestMountBeforeExec`), `cmd/noclip` (`TestBoxStartNamespace`, `TestBoxLaunchByHand`) |
| The handoff: the box process gets null, the journal, null and its own listening socket on 0 to 3, with descriptor 3 free or taken and standard descriptors closed on entry | `internal/box/launch` (`TestHandoff`) |
| Login copies | `internal/box/creds` (`TestCommand*`), through the box program and the client's attach in a bubblewrap command of its own; not yet through the launcher |

The live unit test changes the computer's state. It is tagged `manual` and requires a clean systemd
user manager, a journal, DNS and outbound network access.

```
bazel test //internal/box/live:live_test --test_output=streamed --test_env=XDG_RUNTIME_DIR
```

`TestUnit` installs the template in the runtime unit folder, with a drop-in that runs the built `noclip`
and keeps the box's settings and folders in a temporary folder. It refuses existing noclip paths
and removes what it created.

## Later

- **Updating the box process in place.** `noclip-box` re-execs its new version, keeping its process ID, children and
  pipes (measured in a small test). It needs a state hand-over format, and a new version that starts and then fails
  takes the box with it. Revisit if `noclip-box` keeps changing once it settles, or if box restarts for updates become
  a nuisance.

## Harness notes

What box work relies on about each harness, and ideas for the box tools' layout.

- **Layout ideas.**
  - Files: standalone or side by side; side by side while there's no directory browser.
  - Terminal: feels standalone.
  - Changes: feels side by side.
  - Maybe draggable tabs. (`docs/design/ux.md`.)
- **The stock start-up text, per harness:**
  - **Claude Code** takes `--append-system-prompt`. On resume it reuses the recorded system prompt until the
    conversation is compacted (`--system-prompt-snapshot`, on by default per `claude --help`; documented, not probed).
  - **Codex** takes `developerInstructions` on `thread/start` and `thread/resume`. Its carry-over in a terminal is
    inferred, not probed.
  - **Antigravity's** ACP `initialize` reply advertises `"systemPrompt":{"append":true}`. How to use it is unprobed;
    until then, the text goes as a first prompt.
- **A message sent mid-turn, per harness:**
  - **Claude Code** queues it natively.
  - **Antigravity** takes it at the next model invocation without interrupting the current tool or text stream.
    ACP answers the preceding prompt immediately. Only the latest prompt's result ends the combined turn
    ([adapter-agy.md](adapter-agy.md)).
  - **Codex's** `turn/steer` keeps the turn but restarts the model response with the new input. noclip sends it
    between two steps, where there is no response to cut off ([adapter-codex.md](adapter-codex.md), Turns).
- **Antigravity resume:** its ACP session showed in the terminal app's `/resume` list, but continuing it wasn't
  probed.
- **Developing noclip inside a box** needs nested user namespaces, since the gate uses them. This design allows them.

## Open points

- **DNS through an IPv6-only host resolver:** an IPv6 forwarder and target, untested. Until then such a box starts
  with no DNS, and says DNS may be unavailable.
- **The host replacing its resolver file while a box runs.** The box's `/etc` is the host's folder, and its resolver
  file is mounted on the host's file as it was at the start. If the host then replaces `/etc/resolv.conf`, as network
  managers do by renaming a new file over it, the box reads the host's new file (**measured**: bubblewrap with a folder
  bound at `/etc` and the generated file over its `resolv.conf`; a rename over that file outside showed the new text
  inside). Port 53 still goes only to the forwarder, so that file's nameservers lead nowhere: the box's DNS stops,
  with no message. Restarting the box restores DNS on a supported layout, and ends its running agents. A resolver
  entry of the box's own in `/etc` would avoid this. It isn't built.
- **Per-box settings** (credentials, network, CPU, memory, GPU access) come later. Until then every box gets the same
  defaults.
