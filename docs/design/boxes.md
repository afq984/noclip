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
- **Box processes run as the user's own Unix ID.** The box shares the computer's network; a network namespace
  per box is next in line.
- **Pass the escape tests.**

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
- **Per-box limits.** The unit carries the box's resource limits, such as `TasksMax=`. Under the user's own ID this
  matters: a fork bomb in a box counts against the user's own process limit and could starve the hub. **Measured:** the
  pids controller is delegated to user units here (`user@<uid>.service/cgroup.subtree_control` lists `cpu memory
  pids`).

### The launcher

The unit runs `noclip box start <id>` outside the box. It:

1. Creates `$XDG_RUNTIME_DIR/noclip/boxes/<id>/` (mode 0700) and a listening socket `box.sock` in it (mode 0600).
2. Execs `bwrap` with the listening socket as an inherited descriptor, so the path never appears inside the box.
3. bwrap execs `/run/noclip/bin/noclip-box` inside the new namespaces.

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
| each installed harness, such as `~/.local/bin/claude` and the version folder it points into, `~/.local/bin/agy` | the user's install | read-only |
| `/run/noclip/bin/` | a folder holding only the box-side programs (`noclip-box`, `noclip-msg`), each under a versioned name | read-only |
| folders the user picked | the user's folders | read-only |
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
  the box's own subfolder is mounted, never a parent.

## The box process

`noclip-box` is the box's main process.

- **What it does:** starts agents, terminals and short-lived commands as its children, and holds their pipes. It
  appends each output stream to a journal in `/run/noclip/state`, records exits, accepts the hub's connection on the
  inherited socket, and serves `/run/noclip/agent.sock` inside the box.
- **It is the only reader of each agent's output and the only writer of its input,** so nothing that restarts can
  lose output or tear a message.
- **It sets no parent-death signal on agents.**
- **What stays out of it:** Files, Changes and session discovery run as commands it starts (such as `git diff`), and
  the messaging forwarder only adds the caller's identity to what it forwards. Their changes never need a new box
  process.
- **When it exits, the box ends.** bwrap's outer process exits with its status, and `--die-with-parent` then takes
  bwrap's first process; the kernel kills everything in a PID namespace when its first process exits. (Measured:
  without `--die-with-parent`, an orphan outlived the command by 300 ms.)
- **A running box keeps its box process.** A newer `noclip-box` takes effect when that box next starts. The hub speaks
  the running box's version, or tells the user the box needs a restart.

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
- **Protocol.** Length-prefixed frames, with the protocol version in the first frame both ways. Operations:
  - start a process (an argument list, environment and working folder);
  - write to its input;
  - read an output stream from a byte offset;
  - signal it;
  - resize a terminal;
  - list processes and exits;
  - stop the box.

  File operations for Files and Changes are processes the hub starts the same way, such as `git diff`, or small
  built-in operations.
- **Output.** Each stream goes to a journal. The hub records the offset it has consumed, and after a restart it reads
  on from there.
  - **Measured** with a prototype relay: it replayed 3,326 bytes
    exactly from the consumed offset after its client was killed.
  - **Still needed:** journal limits, detectable gaps when a journal rotates, and a disk-full policy. Output the
    hub hasn't confirmed is kept; when space runs short the box process stops reading (the agent then blocks) rather
    than drop bytes, and reports any gap it can't avoid.
  - **Pipe sizes.** All of a user's pipes share one budget: 16,384 pages, 64 MiB here
    (`/proc/sys/fs/pipe-user-pages-soft`). Past it, new pipes get two pages and can't grow. Boxes run as the user's
    ID, so pipes keep the default 64 KiB, or a modest size, never the 1 MiB maximum.
- **Input.** The box process is the only writer to each agent's input, and the hub serialises what it sends.
  - The box process accepts a whole frame before writing any of it, and finishes short writes.
  - It remembers each request's ID and outcome across reconnects, so the hub can ask what happened.
  - "Written to the pipe" is not "the harness took it"; the hub's adapter decides the second.
  - A write whose fate is unknown is never sent again. The hub reconciles it from the journal or marks the turn
    unknown.
  - If an input stream's framing is ever in doubt, that stream stops and the user is offered recovery.
- **Versions.** A box process keeps running across hub deploys, so a newer or older hub meets an older or newer box
  process. Both state their versions, and the hub speaks the box's, or tells the user the box needs a restart.
  - **Measured** with the prototype relay: a version mismatch was reported cleanly while the old relay and its children
    stayed alive.
  - Rollback works the same way.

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
| The user logs out | Without linger, the user's service manager stops the hub and every box. With linger, they keep running. |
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

### A network namespace per box (next in line)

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
- **Blocking the LAN** can be done inside the box's network namespace, with no admin. **Measured:** as root in an
  unprivileged user and network namespace, `nft` added a table, an output chain and a reject rule for
  `192.168.0.0/16`.
  - The rules need every private range (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, link-local), IPv6's
    `fc00::/7` and `fe80::/10`, and the host's own addresses. This computer's LAN is `10.20.30.0/24`, so a
    `192.168.0.0/16` rule alone would miss it. `fc00::/7` also contains the tailnet's `fd7a:115c:a1e0::/48`, so a
    rule for the LAN alone must leave that out.
  - The rules must be set before agents start, by a step that holds capabilities in the namespace that owns the
    network.
  - Agents, in a nested user namespace without capabilities, then can't change them. The nesting is pasta's namespace
    outside and bwrap's inside (**guess**; prototype).
- **The tailnet.** The same rules can cover `100.64.0.0/10` and `fd7a:115c:a1e0::/48`. Whether they should is open.
  Blocking them would also keep a box off the host's own services on its tailnet address.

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
12. **Folders mounted read-only.** The box can read anything the user can read in them, including secrets the user
    keeps there. The user picks the folders; the box can't write to them.
13. **The messaging command's identity** holds only within the box, by design.
14. **Agent HTML.** The frame's sandbox gives it an opaque origin. Its content policy blocks remote loads, but a
    sandboxed frame can still navigate itself, so "no network" isn't promised.
15. **The hub's binary.** Never mounted; the box-side programs have a folder of their own.

## Escape tests

A hostile script runs inside a real box, started the way the app starts one, not inside the test rig's stricter
sandbox. Each test asserts failure:

- **The hub's files and sockets:** open the state directory, `hub.db` and `secrets.json`; connect to the admin socket
  and the HTTP socket; open the user's runtime directory, the service manager's socket and the session bus.
- **Other boxes:** open their homes, journals and sockets.
- **Processes:** list, signal or ptrace processes outside the box. Reach the box process's descriptors.
- **The hub's binary:** find or run it from inside the box.
- **SysV IPC:** attach to a host segment that the test creates.
- **The hub's front end:** request the hub's HTTPS name and expect 403.
- **The writable mounts:** write to the read-only mounts, and through them.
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

**Guessed, for the prototype:**
- the unit template;
- what `/etc` needs;
- the pasta-outside, bwrap-inside nesting with nft;
- journal limits;
- size: the relay part was estimated at 540–850 lines, tests included.

## Prototype plan (about a day)

1. A box unit that starts bwrap with the mounts above and a minimal box process. The box process starts a harness
   and journals its output.
2. Restart a stand-in hub during output, and during a pending approval. Check catch-up, and that nothing is sent
   twice.
3. Kill the box process: the whole box must go. Stop the unit: the home must stay.
4. Log out with and without linger, in the test accounts.
5. Run the escape tests above against the box.
6. Break the hub's connection mid-frame, lose an acknowledgement, fill the journal, and roll the hub back during
   output. Check the agent's identity, byte continuity, and that each input is sent once.
7. If time allows, the network namespace: pasta with the flags, DNS, and one nft rule.

Through the prototype's life, count how often `noclip-box` changes. If it keeps changing after it settles, revisit
updating it in place (Later).

## Later

- **Updating the box process in place.** `noclip-box` re-execs its new version, keeping its process ID, children and
  pipes (measured in a small test). It needs a state hand-over format, and a new version that starts and then fails
  takes the box with it. Revisit if box restarts for updates become a nuisance.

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

- **May setup turn on linger?** The measurements are above.
- **Should LAN blocking also cover the tailnet**, once boxes have their own network?
- **How a new box gets harness logins and git credentials.** The Terminal approach needs each
  harness to log in without a browser on the hub's computer, which is unchecked per harness.
