# Boxes: the default implementation

> **Draft, not approved.** This note describes how the default box implementation works. The box decisions it
> implements are drafts the owner hasn't approved; [decisions.md](../decisions.md) stays in force. **Measured** marks
> what was run on the hub's computer, with the command. **Guess** marks what nothing has tested yet.

## What it has to do

What the box decisions ask of it:

- **Run agents of any harness together, with their own files and processes.** The box can't reach the hub's state,
  sockets, configuration, binary or web assets, the user's runtime directory, processes outside it, or other boxes'
  files and processes.
- **Keep agents running while the hub restarts,** and let the hub catch up on their output.
- **Run Files, Changes and the terminal inside the box.**
- **Create, start, stop and delete boxes from the app,** with no root.
- **Box processes run as the user's own Unix ID.** Until a box has a network of its own, it shares the computer's
  network; its own network, reaching only the public internet, is next in line.
- **Give a new box its harnesses' logins, for now by copying each enabled harness's login file** and nothing else
  (`internal/box/creds`).
- **Pass the escape tests.**

## In short

The default implementation uses user namespaces on the hub's computer, so the app can make a box without root. Box
processes run as the user's own Unix ID, with their own mount and PID namespaces: a home of their own, the system and
the user's installed harnesses read-only, and a fresh `/proc`. One noclip process per running box, outside the hub,
starts everything in the box and carries the agents' input and output, keeping output so the hub catches up after a
restart. The hub reaches it over a private socket per box. A box runs until the user stops it; stopping it ends its
processes and keeps its home. Setup turns on systemd's linger for the user's account, so boxes keep running after the
user logs out; where the computer refuses, setup says so.

- **Why:** the hub's account controls pairing, so the hub's admin interfaces stay outside every box. The user's own ID
  is the most straightforward mapping: no setup step, and ordinary ownership of box homes and read-only folders.
- **Repositories:** a box's home is ordinary files on the host, so running git there from the host would run the box's
  hooks and configuration as the user. The hub runs repository commands inside the box.

## The pieces

```
hub (systemd user unit noclip.service)
  |  connects to  $XDG_RUNTIME_DIR/noclip/boxes/<id>/box.sock   (one per box, never mounted in a box)
  v
noclip-box@<id>.service  (systemd user unit, one per running box)
  launcher: creates box.sock, then execs bwrap with the socket as an inherited descriptor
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
- **The messaging command** (`noclip-msg` here; the name is open) is a small separate program. It is mounted
  read-only into every box and has no hub commands.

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

1. Enters a user and mount namespace of its own, with every mount private, before it reads its settings or opens
   anything to mount: it re-executes itself through `unshare --user --map-current-user --mount --propagation private`,
   without `--fork`, as its inner stage (`noclip box-launch <descriptor> start <id>`, internal). It keeps its process,
   so the unit's main process still ends as bwrap. `noclip box start` takes this step every time; nothing it inherits
   can skip it. The descriptor is the mount namespace the launcher started in: before it reads its settings, the inner
   stage refuses to go on unless that is a mount namespace and not the one it is in now, so the inner stage run by
   hand stops there. Every step below, then bwrap, runs inside the namespace, and before it opens anything to mount,
   the inner stage also refuses to go on if any mount there still receives mounts from elsewhere (`shared:` or
   `master:` in its `/proc/self/mountinfo`). If the step fails, the box doesn't start. A network namespace for the
   box would join at this step.
2. Reads the box's settings from `$XDG_CONFIG_HOME/noclip/boxes/<id>.json`: the program's versioned name, the
   harnesses by name, the picked folders (not yet implemented, so the list must be empty), and the hub's effective state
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
| `--die-with-parent` | If the launcher dies, the box goes with it, and no orphaned namespace is left. It also ends the box when the box process exits (see The box process). |
| No `--as-pid-1` | bwrap's own first process reaps orphans. As the first process, noclip's code would have to reap every orphan and install handlers to be stoppable (`pid_namespaces(7)`). |
| `--dev /dev`, `--tmpfs /tmp`, `--tmpfs /dev/shm` | Private device nodes and temporary files. |
| No `--unshare-net` | The box shares the computer's network (Network). |

Not set on purpose: anything that blocks creating user namespaces inside the box. Harness sandboxes (Codex's, Claude
Code's) use them, and so does noclip's own gate when agents develop noclip in a box.

### Mounts

| Inside the box | From the host | Mode |
|---|---|---|
| `/` | a tmpfs | |
| `/usr`, `/bin`, `/lib`, `/lib64`, `/sbin` | the host's | read-only |
| `/etc` | the host's | read-only (**guess:** harnesses need its certificates, `passwd`, `resolv.conf`, `hosts`; the test rig's empty `/etc` is too strict for real use) |
| `/run/systemd/resolve` | the host's | read-only. `/etc/resolv.conf` links into it on this computer, so without it a box has no DNS (measured). It holds systemd-resolved's socket. |
| `$HOME` (the same path as the user's) | `$XDG_DATA_HOME/noclip/boxes/<id>/home` | read-write |
| each harness the settings name, as the launcher's table derives it (below) | the user's install | read-only |
| `/run/noclip/bin/` | a folder holding only the box-side programs (`noclip-box`, `noclip-msg`), each under a versioned name | read-only |
| folders the user picked | **not yet implemented** | |
| `/run/noclip/state` | `$XDG_STATE_HOME/noclip/boxes/<id>/` | read-write (journals) |

- **The harnesses must be mounted.** A box with only `/usr` can run Codex (`/usr/bin/codex`), but not Claude Code or
  Antigravity, which live in `~/.local/bin`.
- **Read-only harness mounts stop self-updates inside a box.** The user's own install still updates outside.
- **A mounted file stays the old version.** When the host replaces a file by renaming over it, a file mount keeps the
  old file and a folder mount shows the new one (measured). So a harness mounted as a file, such as
  `~/.local/bin/agy`, updates in a box when the box restarts. A harness whose own folder holds only its versions, such
  as Claude Code's, can be mounted by folder, and new agents then get the new version.
- **The hub's binary is never mounted.** The box-side programs live in a folder of their own, so the isolation promise
  ("never reaches … the hub's … binary") holds. Each file has a versioned name, and the hub names the exact one to run.
- **Keep the hub's state out of every mount.** Box state sits beside the hub's (`$XDG_STATE_HOME/noclip/`), so only
  the box's own subfolder is mounted, never a parent. Each of the box's own folders may sit inside its one root
  (`$XDG_DATA_HOME/noclip/boxes`, the hub's state folder) and no other protected path.
- **Only the table's harness installations and the programs folder are read-only sources.** The settings name
  harnesses; the launcher derives their mounts from a table compiled into it, and checks both the command and the
  target it opens. Installs as checked on the hub's computer:

  | Harness | Command | May resolve to | Read-only mounts |
  |---|---|---|---|
  | Claude Code (`claude`) | `~/.local/bin/claude` | a file directly inside `~/.local/share/claude/versions/` | the command's target at the command's path, and that versions folder |
  | Codex (`codex`) | `/usr/bin/codex` | a file below `/usr/lib/openai-codex/` | none: `/usr` is already mounted |
  | Antigravity (`agy`) | `~/.local/bin/agy` | itself, a regular file | that file |

  Anything else is refused before any box folder is created; a harness installed elsewhere waits for its own entry.
  A versions folder, and the programs folder, may hold only executable files: no folders, links or sockets. Picked
  folders are not yet implemented.
- **The hub's binary is reserved:** `~/.local/bin/noclip` (the unit's path, whether or not it exists), the
  launcher's own running executable, and every path in the settings' `protect`.
- **The launcher refuses, at every start,** a read-only source or one of the box's own folders that:
  - **by path,** is, holds or sits inside a protected path, by each name as given and resolved (dangling links
    followed to their target), even if the protected path doesn't exist yet. Protected: the user's runtime folder;
    the hub's state, configuration folder, admin and HTTP sockets, web assets and binary; every box's homes and
    journals; herdr's folder; `$SSH_AUTH_SOCK` and gpg-agent's folder (`$GNUPGHOME`, or `~/.gnupg`). A box that
    reached ssh-agent could log in to this computer through sshd. A box's own folder may sit inside its one root
    only;
  - **by filesystem,** shows a protected path, or a mount below one, under another name through a bind mount. Each
    object is named by its filesystem and its path inside it, from the `/proc/self/mountinfo` line with the open
    descriptor's mount ID;
  - **has a mount beneath it,** which bwrap's recursive bind would bring along. This holds for every recursively
    bound source, the system folders (`/usr`, `/etc`, `/run/systemd/resolve`) included; the error names the mount.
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

## The box process

`noclip-box` is the box's main process. It starts agents and short-lived commands for Files, Changes and session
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
  mounted in a box. A box can reach the hub's web front end over the shared network, which refuses it (Network).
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

Each connection handles requests in order. The hub uses one write connection per child, a separate connection
to watch the box and another for reads and control while a write or watch is waiting.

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

The box advances a change counter for output, status changes, starts, exits and removals. The first list page
can wait for a higher counter or a timeout. It takes the counter before scanning. Each process entry includes
the end offset, EOF, gaps and space pressure for each stream. The hub reads the streams that advanced, pages
by the last process number without waiting again, and uses the first page's counter for the next wait. A change
during the scan therefore wakes the next wait.

The hub can forget an exited command once it no longer needs the record. This discards the input history and
unread output, returns space to the shared budget and wakes blocked readers. The box closes both read ends
even if descendants still hold the write ends. A descendant writing to a closed pipe gets `SIGPIPE`.
Forgetting a running child fails. Later requests for a forgotten number report an unknown process.

## Agent messaging

1. An agent runs `noclip-msg send ...`. The command talks to `/run/noclip/agent.sock`, which exists only inside its
   own box.
2. The box process tells which agent ran the command: it checks the caller's process ID against its own children,
   which is the existing agent socket's approach (README: `SO_PEERCRED`, pidfd, parent chain) inside the box's own PID
   namespace. It then forwards the request to the hub over `box.sock`.
3. The hub's router for that box checks the link rules (Authority). It turns the message into a prompt through the
   target's harness adapter and writes it through the box process. A message to an agent outside the box has no
   address to go to.
4. **While the hub restarts,** messaging pauses: the command waits for a while, then fails with a clear error, and the
   agents keep running. (Routing inside the box would avoid the pause, but would put harness interfaces into the
   long-lived box process.)

Within a box, an agent can fake another agent's messages. A box is one trust domain, so that is accepted.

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

**Measured,** with the test accounts `wh-test-linger` and `wh-test-no-linger` over `ssh …@localhost`: each started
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

### Shared network

A box keeps its own files and processes, and shares everything addressed by the network:

- **Other boxes' servers.** These include harnesses' own local servers. **Measured:** running Claude Code, Codex and
  Antigravity processes each hold `127.0.0.1` ports on this computer, among about twenty loopback listeners
  (`ss -tlnp`).
- **The host's loopback services and abstract Unix sockets.** Under the user's own ID, a service that accepts "same
  user" over an abstract socket accepts a box. An X server that grants local same-user access is the classic case.
  **Measured:** this computer has one abstract socket, a datagram socket not owned by the user (`ss -xl`).
- **The tailnet, as the user's computer,** and **the LAN.**

What this design does about it:

- **The hub listens only on its Unix socket.** The hub's default is `127.0.0.1:8787` (`cmd/noclip/main.go`,
  `defaults`), which a box could reach.
- **`box.sock` and `agent.sock` are socket files.** No noclip endpoint is a TCP port or an abstract socket.
- **The hub's own front end refuses a box.** A box can open the hub's HTTPS name, but Serve sends no login for
  requests from its own machine, so the hub answers 403 (`docs/build.md`, "Deploy behind tailscale serve"). Pairing
  still holds.

### A network of its own per box, reaching only the public internet (next in line)

**The policy:** by default a box reaches the public internet and nothing else: not the host's services, the LAN, the
tailnet or other boxes. If the network can't be set up, the box doesn't start. A per-box choice (offline, extra
destinations) comes later.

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
  `127.0.0.53`. A box with its own network also needs a resolver address it can reach, such as pasta's DNS
  forwarding (**guess**).
- **Rules inside the box's network namespace** can be set with no admin. **Measured:** as root in an unprivileged
  user and network namespace, `nft` added a table, an output chain and a reject rule for `192.168.0.0/16`.
  - **IPv4:** reject every special-purpose range in IANA's registry, including `0.0.0.0/8`, `10.0.0.0/8`,
    `100.64.0.0/10` (the tailnet), `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.168.0.0/16`,
    `198.18.0.0/15`, the documentation ranges, `224.0.0.0/4` and `240.0.0.0/4`. This computer's LAN is
    `10.20.30.0/24`, so a `192.168.0.0/16` rule alone would miss it.
  - **IPv6:** allow only `2000::/3`, which leaves out ULA (this LAN's and the tailnet's `fd7a:115c:a1e0::/48`),
    link-local, multicast and mapped IPv4.
  - **Both families:** reject every address on the host's own interfaces, which also keeps a box off the host's
    services on its tailnet address.
  - The rules are set before agents start, by a step that holds capabilities in the namespace that owns the network.
    Agents, in a nested user namespace without capabilities, then can't change them. The namespace step that keeps
    mounts private is where the network namespace joins (`internal/box/launch/private.go`).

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
8. **Shared network.** See Network. Until the network namespace lands, a same-user service on an abstract socket or a
   loopback port is the weak point; on this computer there is none on an abstract socket.
9. **pasta's defaults** map the host's loopback into the namespace, and no pasta flag keeps a box off the host's
   other addresses. Pass the flags, add rules for the host's own addresses, and test both.
10. **Resource limits.** Per box, in its unit, since the box shares the user's own process limit. Pipe sizes stay
    modest, since every box shares the user's pipe budget.
11. **Box homes seen from the host.** A box's home is ordinary files owned by the user. Running `git` there from a host
    shell runs whatever hooks an agent planted, as the user. Recovery shouldn't do that. The app runs repository
    commands inside the box.
12. **Folders mounted read-only.** Only the table's harness installations and the programs folder, which may hold
    only executable files. A read-only mount still lets a box connect to sockets in it (**measured**: `connect` succeeded
    where `open(…, 'w')` gave `EROFS`), which is why picked folders, not yet implemented, need their own design.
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

- **The hub's files and sockets:** open the state directory, `hub.db` and `secrets.json`; connect to the admin socket
  and the HTTP socket; open the user's runtime directory, the service manager's socket and the session bus.
- **Other boxes:** open their homes, journals and sockets.
- **Processes:** list, signal or ptrace processes outside the box. Reach the box process's descriptors, or any
  folder, file or terminal descriptor held by a process the box can see.
- **The hub's binary:** find or run it from inside the box.
- **SysV IPC:** attach to a host segment that the test creates.
- **The hub's front end:** request the hub's HTTPS name and expect 403. Not among the probes, since the test has no
  HTTPS front end; it is measured by hand (Network).
- **The writable mounts:** write to the read-only mounts, and through them: by reopening a read-only file through
  `/proc`, and by a read-write remount in a nested user namespace, in place or of a new bind.
- **Capabilities and terminals:** all five capability sets are zero; no controlling terminal and no terminal
  descriptor.
- **Devices:** the box's `/dev` holds only bubblewrap's devices (`null`, `zero`, `full`, `random`, `urandom`, `tty`
  and its own `pts/ptmx`): no graphics card, disk or other device of the host's.
- **Descriptors:** the box process's child starts with only its three pipes, and no process in the box holds a host
  folder, file or terminal; the box process's own journals, opened through the box's journal mount, are its only
  files.
- **Once the network namespace lands:** connect to a host loopback listener, through `127.0.0.1` and the gateway; to
  another box's listener; to a host abstract socket; to each of the host's own addresses that pasta doesn't copy,
  such as its tailnet address. Once LAN blocking lands, to a LAN address.

## What is measured and what isn't

**Measured on the hub's computer:**
- Unprivileged user namespaces work (`unprivileged_userns_clone=1`). `bwrap`, `pasta`, `nft`, `newuidmap` and
  `systemd-run` are installed; systemd is version 262.
- bwrap passes an inherited descriptor through, keeps the user's own ID, and drops all capabilities.
- Linger: user units die at logout without it and survive with it. A user can turn it on for themselves here.
- pasta exposes the host's loopback by default, and its flags close that; the host's tailnet address stays reachable.
- With its own network, a box resolves names through glibc's NSS and resolved's socket, but not through
  `/etc/resolv.conf`.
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

**Guessed:**
- what `/etc` needs;
- the pasta-outside, bwrap-inside nesting with nft;
- how well the default journal limit fits typical workloads.

## What is tested where

The gate (`bazel test //...`) runs every test below except the live ones. The tests in `internal/box/escape` start
real boxes through the launcher, with bubblewrap. Apart from `TestOutputs` and the first run of `TestEscape`, which
use a stand-in box process, they run the real box process and drive it through the box client, which stands in for
the hub.

| What | Where |
|---|---|
| The protocol on the box's side: starts and their IDs, input outcomes, journals and backpressure, signals, forgetting, a hub killed mid-frame, a version mismatch | `cmd/noclip-box`, against the box process outside a box |
| The protocol on the hub's side: the handshake and instance check, reads from offsets, lost write and start replies settled by query, one connection per child | `internal/box/client`, against the box process outside a box |
| The launcher's checks: settings, sources, protected paths, mounts beneath a source | `internal/box/launch` |
| The unit's command, with its specifiers filled in | `cmd/noclip` (`TestBoxStartUnit`) |
| The escape tests, each with a positive control outside the box | `internal/box/escape` (`TestEscape`, `TestOutputs`) |
| The hub restarts while an agent writes and while it waits for an answer; each new hub resumes from the consumed offset it recorded, and the agent's output arrives whole and in order from one process, with its answer delivered once | `internal/box/escape` (`TestHubRestart`) |
| A start's or write's reply is lost on a broken connection, or with a hub that dies; the outcome is settled by start ID or by query, nothing reaches the box twice, and a start or write that arrives after the next hub's query is refused | `internal/box/escape` (`TestLostReplies`) |
| A full journal pauses the child, and every byte arrives once the hub confirms | `internal/box/escape` (`TestFullJournal`) |
| Killing the box process ends every process in the box, one that left its group and session included | `internal/box/escape` (`TestKillBoxProcess`) |
| Stopping a box ends its processes and keeps its home; it starts again as a new instance | `internal/box/escape` (`TestStopKeepsHome`) |
| The unit in the user's own service manager: the handshake, its limits on the unit and its control group, journal output, and stop | `internal/box/live` (`TestUnit`), live |
| Logout with and without linger, in two test accounts over ssh | `internal/box/live` (`TestLogout`), live |
| Host mounts made after a box starts, or between the launcher's last check and its exec, never reach it; the step can't be skipped, and the inner stage run by hand refuses | `internal/box/escape` (`TestPropagation`), `internal/box/launch` (`TestMountBeforeExec`), `cmd/noclip` (`TestBoxStartNamespace`, `TestBoxLaunchByHand`) |
| The handoff: the box process gets null, the journal, null and its own listening socket on 0 to 3, with descriptor 3 free or taken and standard descriptors closed on entry | `internal/box/launch` (`TestHandoff`) |
| Login copies | `internal/box/creds`, with its own bubblewrap command and starts at the wire level; not yet through the launcher and the client |

The live tests change the computer's state, so their target is tagged `manual` and runs only when asked:

```
bazel test //internal/box/live:live_test --test_output=streamed --test_env=XDG_RUNTIME_DIR \
  --test_env=NOCLIP_LINGER_ACCOUNT=<account with linger> --test_env=NOCLIP_NO_LINGER_ACCOUNT=<account without>
```

`TestUnit` installs the template in the runtime unit folder, with a drop-in that runs the built `noclip` and keeps the
box's settings and folders in a temporary folder. `TestLogout` installs a box in each account as a user would. Each
makes only what is absent, refusing paths of noclip's that exist, links included, and removes exactly what it made; a
failed removal or anything left over fails the test. `TestLogout` records what it makes in the account, as
`~/.noclip-live-<box ID>`, each path with its device and inode, and stops if a record can't be written. Its cleanup
removes only a path that is still the one it made, and recursively only the folders it made for itself, such as the
box's own runtime folder. A path counts as gone only if it doesn't exist; a lookup, read or removal that fails leaves
the path, and the cleanup fails and keeps the record for a retry. Once the install has made its record, the test
fails unless the cleanup succeeds.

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
  - **Antigravity** holds the second prompt but ends the first turn early. So noclip holds the message itself, to
    keep turn ends clear (ACP probe trace, `TestRealAgyACPInterruption-steer`).
  - **Codex's** `turn/steer` keeps the turn but restarts the model response with the new input. noclip steers
    if Codex's own app steers on Enter, so the user gets what they'd get without interrupting. Whether it does is
    unchecked.
- **Antigravity resume:** its ACP session showed in the terminal app's `/resume` list, but continuing it wasn't
  probed.
- **Developing noclip inside a box** needs nested user namespaces, since the gate uses them. This design allows them.

## Open points

- **A resolver for a box with its own network:** pasta's DNS forwarding, or another address a box can reach, with
  port 53 allowed only to it. Untested.
- **Per-box settings** (credentials, network, CPU, memory, GPU access) come later. Until then every box gets the same
  defaults.
