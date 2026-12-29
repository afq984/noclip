# Build and verification

Run `bazel test //...` on Linux x86_64 to verify changes. Bazelisk reads `.bazelversion`;
no system Go, Node, npm, JDK, C compiler, or herdr installation is needed.
The Go module is `github.com/afq984/noclip`. The Bazel module is `noclip`.
Bazel and the remote-shell protocol assume Bash/sh and basic Unix utilities;
a literal glibc-only userland is not supported.
The pinned Node binary also needs the host's `libstdc++.so.6` and `libgcc_s.so.1`.
Browser tests additionally need Chromium's host shared libraries listed below.
The default test suite also needs `/usr/bin/bwrap` (bubblewrap), `/usr/bin/strace`,
and unprivileged user, mount, PID and network namespaces for the real-agent test.
The box escape tests (`//internal/box/escape`) also start bubblewrap, and the box
unit's test runs `systemd-analyze`. The box launcher runs util-linux `/usr/bin/unshare`,
`/usr/bin/pasta` (passt) and `/usr/bin/nft` (nftables), which need `/dev/net/tun` and
nftables in the kernel. The box tests also run `/usr/bin/setpriv`, `/usr/bin/ip` and
`/usr/bin/nsenter`, and start boxes in unprivileged network namespaces of their own,
where they create dummy and veth interfaces.
The box network rules' test (`//internal/box/netrules`) runs iproute2's `/usr/bin/ip`,
`/usr/bin/nft` (nftables) and `/usr/bin/nsenter` in unprivileged user and network
namespaces, where it creates dummy and veth interfaces.
The Codex settings test builds local repositories, submodules and worktrees with
`/usr/bin/git` (including `git worktree add --orphan`). The box DNS test uses
`/usr/bin/getent` from glibc to check name service lookups. The two-file presentation
test uses GNU diffutils (`diff`). The default suite needs neither jj nor an installed
Codex. Checks named `TestInstalledCodex…` require an explicit test selection and
`/usr/bin/codex`.
The gate also needs OpenSSH (`sshd`, `ssh`, `ssh-keygen`).
Browser tests also need fonts that the system's fontconfig can find, at least a
sans-serif and a monospace face. The app ships its interface font only; code and
terminal text use the system's. On Arch Linux, `noto-fonts` and `ttf-liberation` are
installed on the development machine.

- `bazel run //:gazelle` regenerates every Go package's BUILD file.
- `//:gazelle_test` fails on stale/missing BUILD files. Gazelle's upstream test
  reads the checkout and is deliberately unsandboxed and never cached.
- `//internal/transport:sshd_test` runs the isolated real-sshd smoke test in the
  gate. The daemon uses stdio through an SSH ProxyCommand.
- `bazel build //cmd/coord` builds the native coordinator.
- `bazel build //:coordinators` produces static Linux amd64 and arm64 binaries
  through rules_go platform transitions. `bazel cquery //:coordinators
  --output=files` lists their paths. `//cmd/noclip` embeds this filegroup under stable
  names using a generated `embedsrcs` target.
- `//tools/coordcheck:coordcheck_test` checks both ELF architectures and rejects
  dynamic loaders/segments as part of `bazel test //...`.
- Bazel supplies the coordinator and herdr test binaries from runfiles.
- `bazel run //internal/transcript:transcript_test -- -test.run=^TestGoldensAndSuffixP2$ -update`
  regenerates transcript event goldens.
- `bazel run //tools/fixturegen` regenerates frontend fixtures.
  `//tools/fixturegen:fixturegen_test` checks them in the gate.

## noclip binaries and startup

`bazel build //cmd/noclip` produces a noclip binary with both static coordinators embedded.
`.bazelrc` supplies the `bazel` Go build tag; Gazelle uses the same tag. On startup,
the hub writes private content-addressed copies below its state directory. Transport
probes the target's `uname -sm`, selects linux/amd64 or linux/arm64, uploads on a
cache miss and negotiates protocol 3. A per-connection marker separates up to 64 KiB
of login shell stdout from each probe and the coordinator stream.
Both binary hash and reported architecture
must match. Closing stdin lets an operation already typing finish (12 s grace).

For an operator-provided configuration and PWA asset directory:

```sh
bazel run //cmd/noclip -- serve \
  --config /path/to/noclip.toml --assets /path/to/web/lit/dist
```

The default bind is `127.0.0.1:8787`; configure `public_url` for the HTTPS proxy's
origin. `listen = "127.0.0.1:0"` chooses a temporary port; `noclip doctor` reports the
actual `listen` address. State/admin flags may follow `serve` or precede the command.
The machine catalog merges Local, `herdr machine list --json`, and the `[[machines]]`
tables in `noclip.toml`. Add one table per configured machine:

```toml
[[machines]]
id = "build"
name = "Build machine"
target = "builder@build-host"
```

Each table requires a unique ID, a display name, and one SSH destination such as a
host alias or `user@host`. IDs use ASCII letters, digits, dots, underscores and
hyphens. The IDs `.`, `..` and `local` are reserved. A configured entry overrides the
herdr profile with the same ID. The hub still connects to configured machines when
herdr discovery fails.

Normal coordinator methods run without `--debug`. A non-default herdr session can be set
with root-level `coordinator_args = ["--herdr-session", "work"]` in noclip.toml.

### Settings, state and devices

`serve` reads `$XDG_CONFIG_HOME/noclip/noclip.toml` (`--config`). It keeps its state in
`$XDG_STATE_HOME/noclip` (`--state`) and its admin socket at
`$XDG_RUNTIME_DIR/noclip/admin.sock` (`--admin`). Besides the settings above:

- `assets` is the folder with the built web app. `--assets` overrides it.
- `host_agents = true` lets agents run on the host itself, outside every box.
- `push_subject` is a `mailto:` or `https:` address. Web Push needs it.

`noclip pair` prints JSON with the `url` to open and an 8-character `code`, valid for 10
minutes. `noclip devices list` lists the paired devices, and `noclip devices revoke ID`
revokes one. All three need a running hub.

### Agents in herdr

The hub can also show agents that run in [herdr](https://herdr.dev) panes, on its own computer
and on others it reaches over SSH. This is separate from Host and boxes. It needs the herdr
TUI on each machine, installed separately. `herdr-core` (`hc`) isn't supported. The tests pin
the herdr version in `MODULE.bazel`. Other machines need `/bin/sh`, basic Unix utilities and an
SSH login. They can be Linux x86_64 or arm64; the arm64 coordinator is only cross-built and
ELF-checked.

The hub finds machines as described above and runs a coordinator on each. With the agents'
hooks installed, agents on one machine can also message each other, and the user where the
agent's chat is on. Install the hooks on each machine whose agents use this:

```sh
noclip integrations install --claude --dry-run
noclip integrations install --claude
```

`--codex` and `--agy` do the same for Codex and Antigravity. `noclip integrations status` and
`noclip integrations uninstall` take the same options. For Antigravity, turn its terminal
sandbox off, as it hides the socket that the hooks use. `noclip agents manage PANE --by PANE`
links two panes for `noclip msg`. What gets installed is in [channel.md](design/channel.md),
[channel-v2.md](design/channel-v2.md) and [channel-agy.md](design/channel-agy.md).

Known limits are listed at the end of [integrations.md](design/integrations.md). Besides those,
messages don't go through Codex's shared app-server daemon, and Antigravity has no chat with the
user and no held approvals.

### Host resolver for boxes

Boxes support a readable regular file at `/etc/resolv.conf` or a symbolic link
there to systemd-resolved's stub file. The link must read exactly
`../run/systemd/resolve/stub-resolv.conf` or `/run/systemd/resolve/stub-resolv.conf`.
If the stub file exists, it must be a readable regular file. Links to
NetworkManager's `/run/NetworkManager/resolv.conf` and systemd-resolved's
uplink file `/run/systemd/resolve/resolv.conf` aren't supported yet.

`noclip setup` warns if the launcher would refuse the layout. It still installs
the binary and user units and requests linger. `noclip doctor` reports the same
check in `setup.resolver` and on the setup line of `noclip doctor -- --text`.
The value `ok` means the layout allows a box to start. DNS may still be
unavailable if the stub file is missing or the host has no IPv4 nameserver
(`internal/box/launch/network.go`, `CheckResolver` and `hostResolver`).

### Deploy behind tailscale serve

Use a private Unix socket and the owner's Tailscale login in noclip.toml:

```toml
public_url = "https://<name>.<tailnet>.ts.net"
listen = "unix:/path/to/private/noclip.sock"
tailscale_logins = ["owner@example.com"]
```

Start the hub with that configuration and the built Lit assets, then configure Serve:

```sh
tailscale serve --bg unix:/path/to/private/noclip.sock
```

The socket path must be absolute and at most 107 bytes. The hub creates missing parent
directories with mode 0700 and refuses a group- or world-writable parent. It creates
the socket with mode 0600, replaces stale sockets, refuses live sockets and non-socket
paths, and removes its socket on clean shutdown. `noclip doctor` reports `unix:/path`
and the number of configured logins, without disclosing them.

Measured with Tailscale 1.104.5 and `serve unix:/path.sock`: Serve sends `Host: localhost`,
`X-Forwarded-Host: <name>.<tailnet>.ts.net`, `X-Forwarded-Proto: https`, and
`X-Forwarded-For` containing the client's tailnet IP. The browser sends
`Origin: https://<name>.<tailnet>.ts.net`. Serve sets `Tailscale-User-Login`,
`Tailscale-User-Name` and `Tailscale-User-Profile-Pic` for untagged remote devices.
These identity headers are absent for requests from the serving machine itself
(regardless of local account) and from tagged devices. Serve strips client-supplied
`Tailscale-User-*` headers.

The private socket stops direct connections from other local accounts. The login
check stops other Tailscale accounts reaching the hub through its HTTPS name.
A non-empty `tailscale_logins` requires a Unix listener and an `https://` public URL;
every request requires an ASCII case-insensitive match, without trimming. Missing or
wrong logins receive 403, including same-machine and tagged-device requests. Refusals
log the presented login (or `none`) and `X-Forwarded-For`. Pairing and device signatures
still apply. The Lit app requires a secure browser context, including in mock mode;
localhost and 127.0.0.1 remain suitable for local development.

`--coord PATH` overrides the embedded coordinator for the hub's architecture.

`bazel test //cmd/noclip:noclip_test` verifies both embedded ELF architectures and starts
an actual hub process, two real coordinator processes and two isolated herdr servers.
It pairs/authenticates a Go WebSocket phone, opens a pid-discovered transcript,
watches a screen, answers a captured Claude Ask, checks stale text aims, exercises
working → blocked → idle queue release and operates the second machine independently.
Only machine-list discovery and the second host's SSH prefix are replaced. Tests
never inherit HERDR_* or live HOME/XDG paths. Use `--test_arg=-test.v` for end-to-end
latency samples. The same test covers assets and WebSocket startup of the shipped
binary.

## Real Claude Code regression

On Linux x86_64, with `/usr/bin/bwrap`, `/usr/bin/strace`, and unprivileged user,
mount, PID and network namespaces available:

```sh
bazel test //cmd/noclip:real_agent_test
```

This default test target pins official Claude Code 2.1.332 through Bazel and talks only
to a local Go Messages API stub. It starts real isolated herdr, hub and embedded
coordinator processes and pairs a Go phone. The harness runs inside the Bazel Linux
sandbox. Bubblewrap hides the host home, configuration, sockets and network.
Missing isolation support fails the test.
All listeners use port zero. No installed Claude binary or credentials are used.
The target covers generated dim suggestions, permission approval, question options
and typed answers, Stop during streamed output, queued text delivery, and backward
paging through sixty large real tool results. All are tagged `realagent` and run in
`bazel test //...` with the pinned CLI runfiles.
For stability checks, add `--runs_per_test=10 --nocache_test_results`.
The default target also covers the complete 643-byte wrapped question and its described options.
Request summaries appear in the test log. Each scenario saves its network trace,
ANSI screen, CLI debug log, bounded stub log, phone frames and hub log under
`test.outputs/TestRealAgent…/`. See [integrations.md](design/integrations.md#real-agent-test-harness)
for isolation details, stub behaviour, verified findings, and fixture limitations.

## The end-to-end test

`bazel test //web/verify:verify_test` runs the built hub, a host agent, the pinned Claude Code,
Codex and Antigravity and a real browser against a stand-in for their model APIs, through the built-in
steps of `.claude/skills/verify/steps.mjs` and those in `web/verify/steps` (`--test_arg=--step=NAME`
or `=FILE` tries some alone). Put your file outside `/tmp`, which the test cannot see, and use
`--nocache_test_results` because Bazel does not track edits to that file. It needs `/usr/bin/bwrap`, util-linux's `unshare`,
`mount` and `setsid`, iproute2's `ip`, unprivileged user, mount and network namespaces with
overlayfs, and the kernel's dummy network interface (the browser reports itself offline with
only loopback). noclip starts Codex from `/usr/bin/codex`, so the test puts the pinned one
there for itself; Codex needn't be installed. It runs as the user who runs
Bazel, so it starts inside a namespace where that user's home, runtime folder and buses are
absent and `systemctl` is a stand-in; it fails before starting anything if they are not. Each
of its parts is a shard. `//web/verify:systemctl_test` tests the stand-in. See the [verify skill](../.claude/skills/verify/SKILL.md)
for a focused run. This test omits real user units, linger, setup, updates and rollbacks.

The manual `TestUnit` in `//internal/box/live:live_test` requires a systemd user session
on an account where noclip is not installed. It starts a real unit and needs journal
access, DNS and an internet connection. See [the box tests](design/boxes.md).

## Pins and caches

Pins: [Bazel 9.3.1](https://bazel.build/release), rules_go 0.65.0, Gazelle 0.54.0
(latest stable, avoiding 2.0 beta), Go SDK 1.27.3 (matches `go.mod`'s Go 1.27).
The [herdr updater manifest](https://herdr.dev/latest.json) identifies 0.9.5's
[official Linux x86_64 binary](https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-linux-x86_64), pinned by `http_file` with SHA-256
`14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d`.
`MODULE.bazel.lock` records module resolution and SDK archive checksums.
`.bazelrc` enables pure Go builds and enables cgo and race instrumentation for Go
tests. The Linux x86_64 test toolchain uses pinned Chromium Clang and a Debian
sysroot via [toolchains_chromium](https://github.com/google/toolchains_chromium).
Standalone Go binaries, including both coordinator architectures, build in pure
mode without race instrumentation even when used by a test.
Bazel expands `~` in these path options (verified): output user root
`~/.cache/bazel`, disk cache `~/.cache/bazel/disk`, repository cache
`~/.cache/bazel/repository`.
Ignored `user.bazelrc` can override local paths. Output bases are distinct per checkout.

`MODULE.bazel` pins two versions of Claude Code, 2.1.332 and 2.1.355. The second is a
download of 166 MB, and 326 MB on disk, once for all checkouts: Bazel keeps it in the
repository cache. `//internal/hub/boxes:boxes_test`, `//internal/hub/boxes/claude:claude_test`
and `//internal/hub/boxes/claude/live:live_test` run their tests with the real program once
with each. `//cmd/noclip:real_agent_test` uses 2.1.332 only.

## Building inside a restricted sandbox

- When `~/.cache` is read-only, set `BAZELISK_HOME` to a writable directory.
- PTY tests need a writable `/dev/pts`.
- Use short Unix socket paths under `/tmp`.
- Bazel cross-builds and ELF-checks arm64 coordinators. Local PTY and SSH integration tests run amd64 coordinators.

## Web checks

The [BCR rules_js 3.6.0](https://registry.bazel.build/modules/aspect_rules_js/3.6.0)
and [rules_nodejs 6.7.7](https://registry.bazel.build/modules/rules_nodejs/6.7.7)
stack works with Bazel 9.3.1. Node 24.13.0 (including its bundled npm) and pnpm 10.34.9 are pinned in
`MODULE.bazel`. Bazel downloads npm tarballs using the translated lockfile's
integrities; tests neither install packages nor download browsers. Install hooks
are disabled explicitly in both rules_js and `web/pnpm-workspace.yaml`.
The native tsgo and esbuild executables come from their optional platform packages.
Per-package dependency stores preserve nested dependency versions (including
lit-analyzer's TypeScript), without global hoisting. The workspace package extensions
pin TypeScript 5.2.2 for lit-analyzer and ts-simple-type: both require it at runtime
but omit that dependency from their published manifests. The sync/check workflow
also fingerprints this package-extension configuration.

`bazel test //...` includes:

| Target | Verification |
| --- | --- |
| `//web:typecheck_test` | TS7 plus strict lit-analyzer (zero warnings, unknown events are errors) and Prettier through `scripts/typecheck.mjs`, including Lit, shared, client and acceptance sources. |
| `//web:unit_test` | Unit runner, restricted to shared and client. Its browser-signature cross-check uses a rules_go-built verifier, with no runtime Go invocation. |
| `//web/lit:unit_test` | Unit runner, restricted to Lit, including signal-store and push-reconciliation tests. |
| `//web:server_test` | Static server MIME types, SPA fallback and path/symlink containment. |
| `//web:acceptance_test` | Playwright scenarios against `//web/lit:dist`, including pairing, push entry, hostile markup, clipped output, hidden tabs, collapsible Ask cards, Stop, Screen Keys and 44 px touch targets. |
| `//web:keys_test` | The matrices (`web/acceptance/*.keys.spec.ts`): every control of the question and approval cards against every key, and two taps on every option of every card, at every size, by touch and mouse. The acceptance target leaves these files out. |
| `//web/client:e2e_test` | Client browser cases against `//cmd/noclip`, including real pairing, signatures, push, worker navigation and renewal. |
| `//tools/web:lock_test` | npm manifest/lock consistency and SHA-256 fingerprints of both lockfiles; reports the sync command on drift. |

`//web/lit:dist` runs `web/scripts/build.mjs` and produces the directory
`bazel-bin/web/lit/dist`, with `.gz` and `.br` siblings next to the original shell
assets. Deploy the whole directory so the hub can negotiate those representations.
`//web/client:dist` builds the client e2e harness with the same script.
Source files and npm dependencies are declared runfiles; the wrapper
makes a writable copy, materializes asset contents, and constructs CLI shims with
the pinned Node. Gazelle excludes `web` and `tools/web`; it leaves these BUILD files
alone.

For example, serve the generated Lit assets with an operator-provided configuration:

```sh
bazel build //web/lit:dist
bazel run //cmd/noclip -- serve \
  --config /path/to/noclip.toml --assets "$PWD/bazel-bin/web/lit/dist"
```

To change web dependencies, edit `web/package.json` and sync, or pass a package
operation to the sync target.

```sh
bazel run //tools/web:sync_deps
bazel run //tools/web:sync_deps -- install <package>
bazel run //tools/web:sync_deps -- uninstall <package>
```

The pinned npm updates `web/package-lock.json`. The pinned pnpm imports it, then
the sync records both lockfile fingerprints and the workspace configuration
fingerprint in `tools/web/deps.json`. Commit those files with `web/package.json`;
changing only scripts or app sources requires no sync.
The command accepts package names and specs after `install` or `uninstall`.
For changes such as moving a package to `devDependencies`, edit the manifest and run
the sync target without arguments.

Run `bazel test //web:acceptance_test //web:keys_test //web/client:e2e_test` for the browser
suites. Bazel builds the apps and supplies the pinned Chromium.

The acceptance and keys targets are sharded (`shard_count` in `web/BUILD.bazel`): each shard is
a separate run with its own server, directories and time limit, takes its share of the cases
with Playwright's `--shard`, and leaves its own log and outputs under
`bazel-testlogs/web/<target>/shard_<n>_of_<m>/`.

### Chromium host requirements

`http_archive` pins the full Linux x86_64 Chromium 158.0.8127.18 expected by
Playwright 1.65.0 (revision 1254), SHA-256
`c6cb06e1574ac2f6c5c38e31551157fbcaa67e6366c89974084553c5a5772592`.
The archive is about 198 MiB compressed. Both suites explicitly select its `chrome`
executable; headless-shell crashes on BadgeService in the client push test.
`PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1` is set and install hooks never run.

Both tests are tagged `browser` and stay in `//...`. To skip them:

```sh
bazel test --test_tag_filters=-browser //...
```

Before launching, the wrapper runs host `ldd` and names each `not found` library in
a clear error referring to this document. It also checks that Chromium's version
matches the installed Playwright manifest, catching stale archive pins. Install
these libraries through the host distribution. Direct requirements beyond glibc:

```text
libglib-2.0.so.0 libgobject-2.0.so.0 libgio-2.0.so.0 libnspr4.so
libnss3.so libnssutil3.so libsmime3.so libatk-1.0.so.0 libatk-bridge-2.0.so.0
libdbus-1.so.3 libcups.so.2 libxcb.so.1 libxkbcommon.so.0 libasound.so.2
libgbm.so.1 libX11.so.6 libXext.so.6 libcairo.so.2 libpango-1.0.so.0
libudev.so.1 libXcomposite.so.1 libXdamage.so.1 libXfixes.so.3 libXrandr.so.2
libatspi.so.0 libgcc_s.so.1
```

Example transitive libraries (the closure varies by distribution):

```text
libpcre2-8.so.0 libffi.so.8 libplds4.so libplc4.so libgmodule-2.0.so.0
libz.so.1 libmount.so.1 libsystemd.so.0 libavahi-common.so.3 libavahi-client.so.3
libgnutls.so.30 libXau.so.6 libXdmcp.so.6 libdrm.so.2 libpng16.so.16
libfontconfig.so.1 libfreetype.so.6 libXrender.so.1 libxcb-render.so.0
libxcb-shm.so.0 libpixman-1.so.0 libfribidi.so.0 libthai.so.0 libharfbuzz.so.0
libXi.so.6 libblkid.so.1 libleancrypto.so.1.9 libp11-kit.so.0 libidn2.so.0
libunistring.so.5 libtasn1.so.6 libhogweed.so.7 libnettle.so.9 libgmp.so.10
libbz2.so.1.0 libbrotlidec.so.1 libdatrie.so.1 libgraphite2.so.3 libbrotlicommon.so.1
```

HOME, XDG directories, reports and Playwright's cache are private to TEST_TMPDIR.
Chromium profiles/SingletonSockets and the hub admin socket use a private short
`/tmp/hbw-*` directory, removed on completion. Servers listen on port zero and keep
the listener open, so concurrent tests never reserve and release a guessed port.
The hub fixture retains isolated discovery/configuration; it never accesses the
user's herdr state or transcripts. Child process groups and fixture processes are
terminated on completion; failure reports/traces go to Bazel's undeclared outputs.

Chromium uses host shared libraries.
