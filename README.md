# noclip

**noclip** (`github.com/afq984/noclip`) is a self-hosted hub, with one stateless coordinator per machine, for TUI coding agents running in [herdr](https://herdr.dev) panes. It renders transcripts, turns approval and question dialogs into structured Ask cards, and falls back to terminal screen snapshots with a keypad. It also supports aimed prompt sending (queued while an agent works, held while offline), a local agent-to-agent message channel, and Web Push notifications. The client is a PWA for phone and desktop, built for slow links.

## Status and requirements

noclip is early software for a single owner.

- **OS and architectures:** Linux. The hub binary, Bazel builds, and default test suite target Linux `x86_64`. Bazel embeds static Linux `amd64` and `arm64` coordinator binaries; the `arm64` binary is cross-built and ELF-checked in tests, not executed on `arm64` hardware. Target machines need `/bin/sh` and basic Unix utilities, plus OpenSSH (`ssh`) for remote machines.
- **herdr:** the herdr TUI, installed separately. The version the tests pin is in `MODULE.bazel`; `herdr-core` (`hc`) is a separate product and is not supported.
- **Agents:** Claude Code, Codex CLI (embedded and shared app-server daemon modes), and Antigravity CLI (agent channel). Real-agent tests pin versions in `MODULE.bazel`. Transcript fixtures also cover some older releases.
- **Agent channel:** Agents can message other agents only on the same machine. When an agent's chat is on, it can message the owner from any machine.
- **HTTPS:** deployed behind **Tailscale Serve** forwarding to a private Unix socket. The PWA requires a secure browser context (`https://` or loopback).

### Not supported yet

- Multi-user hubs, macOS, Windows, and `herdr-core`.
- Messaging through the shared Codex app-server daemon, and owner chat or approval holds for Antigravity.
- Ask buttons for multi-select, preview-select, Claude plan feedback, permission amend notes, and pre-filled Codex question notes (these fall back to Screen + Keys).
- Codex child-thread stream discovery, earlier segments of `history_base` rewinds, Claude `continued-in` chains, and image transfers (images appear as placeholders).
- Multi-root `CLAUDE_CONFIG_DIR` / `CODEX_HOME` discovery from `/proc/<pid>/environ`.
- Verification on physical phones (real APNs/FCM delivery and iOS Home Screen keyboard/resume behavior) and automated Firefox or WebKit tests (browser tests run on Chromium only).
- Sandboxes on the hub's computer that see only part of the workspace. A separate Unix account reached over SSH is a separate machine.

## How it works

```text
Phone / Desktop Browser (Lit PWA, IndexedDB cache, Service Worker)
        |  HTTPS + one permessage-deflate WebSocket (/v1/ws)
        v
Tailscale Serve  (*.ts.net TLS, strips/sets Tailscale-User-Login)
        |  private Unix socket (0600)
        v
noclip serve     (Go hub + SQLite metadata/queue + Web Push)
        |  herdr machine list --json + noclip.toml + Local
        |  ssh <target> coord --stdio  (or local sh -c)
        v
coord --stdio    (stateless static Go binary cached per machine)
        |  local herdr Unix socket + ~/.claude / ~/.codex JSONL
        |  private agent.sock (0600, one per machine)
        v
herdr        -->  PTY panes (Claude Code, Codex, Antigravity)
```

- **Browser:** Lit PWA over HTTPS and one compressed WebSocket (`/v1/ws`, subprotocol `hub.v1`). Transcripts page in bounded 64 KiB frames and cache in IndexedDB; the service worker handles Web Push and offline shell loading.
- **Hub (`noclip serve`):** serves the PWA, authenticates paired devices, stores SQLite state (devices, push rules, send log/queue, conversation sightings, and channel state), and sends RFC 8291 Web Push notifications. It builds the machine catalog from Local, `herdr machine list --json`, and `[[machines]]` entries in `noclip.toml`. Coordinators handle access to herdr sockets.
- **Coordinators (`coord --stdio`):** stateless static Go binaries embedded in Bazel-built `noclip`. The hub uploads them by SHA-256 to `~/.cache/noclip/coord-<sha>` on each machine and runs them over stdio with no daemon or listening port. Each coordinator parses transcripts and ANSI screens on the machine, serializes aimed terminal input (`input.send`) under a per-terminal `flock`, and serves the machine's `agent.sock`.
- **herdr and agents:** herdr manages the PTY panes, status events, ANSI screen reads, and text/key delivery. Transcript files stay on each machine.

Design documents live in [docs/design/](docs/design/): [api.md](docs/design/api.md),
[transcript-events.md](docs/design/transcript-events.md), [integrations.md](docs/design/integrations.md),
[channel.md](docs/design/channel.md), [boxes.md](docs/design/boxes.md) (a draft),
[harnesses.md](docs/design/harnesses.md) (a draft), [ux.md](docs/design/ux.md),
[frontend-contract.md](docs/design/frontend-contract.md), [ui/design.md](docs/design/ui/design.md),
and [docs/working-decisions.md](docs/working-decisions.md).
The purpose, features, principles, security promises and confirmed decisions are in
[docs/decisions.md](docs/decisions.md). That file states what noclip is; this README describes what runs today, herdr
included.

## Security model

- **Owner-only access:** the state directory (`0700`), `hub.db` (`0600`), `secrets.json` (`0600`), admin socket (`0600`, same-UID `SO_PEERCRED` check), and HTTP Unix socket (`0600` in a non-group/world-writable parent) keep other local Unix accounts out. Residual risk: processes under the same Unix UID still share host trust boundaries (the herdr socket, `hub.db`, config files, admin socket, and `ptrace`).
- **Device pairing and auth:** `noclip pair` mints a single-use 8-character code (10-minute expiry, 5 tries, stored as HMAC-SHA256 in SQLite, rate-limited to 10 claims/minute). The browser generates a non-extractable WebCrypto ECDSA P-256 keypair in IndexedDB and signs a per-connection nonce on `/v1/ws`. Attachment fetches and uploads use short-lived, device-bound links checked against device revocation. `Host` (`421`) and `Origin` (`403`) checks apply, and revoking a device closes its active sockets (`4403`).
- **Tailscale login gate:** setting `tailscale_logins` requires a `unix:` listen address and an `https://` `public_url` at startup. Every HTTP request and WebSocket upgrade must match `Tailscale-User-Login` (ASCII case-insensitive, without trimming) or receives `403`. Tailscale Serve strips client-supplied `Tailscale-User-*` headers; same-machine and tagged-device requests carry no login header and are rejected. Keep Tailscale Funnel off (the hub cannot detect it, though device auth still holds).
- **Content Security Policy:** every response sends `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'`, along with `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, and `Cache-Control: no-store` on `/v1/*`. Agent text renders as DOM text nodes, never `innerHTML`.
- **Storage:** Transcript and screen text are never stored at rest on the hub. Queued sends and unread channel bodies are wiped from SQLite on completion or read (`PRAGMA secure_delete=ON`).
- **Kernel-attributed agent channel:** each coordinator's `agent.sock` (`0600`) checks `SO_PEERCRED` (same UID) and `SO_PEERPIDFD` where supported. It walks `/proc/<pid>/stat` parent chains to a foreground Claude, Codex, or Antigravity process in a herdr pane, verifies monotonic `starttime` and executable `dev:ino`, then re-validates after the walk. The kernel supplies the sender identity. The channel refuses nested agent subprocesses (`nested_agent`) and requires hooks to be direct children of the pane's agent process. Managed-by links grant messaging addresses only.
- **Fail-open hooks:** Claude, Codex, and Antigravity hooks exit `0` with no output when `HERDR_PANE_ID` is unset or a request fails. The connect timeout is 200 ms. Antigravity uses 2 s for SessionStart, turn-start PreInvocation and Stop, and 500 ms for later PreInvocation calls. The Antigravity terminal sandbox hides the agent socket. The hub refuses channel traffic to agents using it and returns a retryable refusal when it cannot determine their mode.

## Quick start

1. **Build with Bazel (via Bazelisk).** Bazelisk reads `.bazelversion`; no system Go, Node, npm, or C compiler is needed.

   ```sh
   bazel build //cmd/noclip //web/lit:dist
   install -m 0755 "$(bazel cquery //cmd/noclip --output=files)" /path/to/bin/noclip
   ```

   `//cmd/noclip` embeds the static `linux/amd64` and `linux/arm64` coordinators. `//web/lit:dist` writes the PWA assets to `bazel-bin/web/lit/dist`. You can also invoke commands directly with `bazel run //cmd/noclip -- ...`.

2. **Write a minimal `noclip.toml`** (default path `$XDG_CONFIG_HOME/noclip/noclip.toml`):

   ```toml
   public_url = "https://<name>.<tailnet>.ts.net"
   listen = "unix:/path/to/private/noclip.sock"
   tailscale_logins = ["owner@example.com"]
   push_subject = "mailto:owner@example.com"
   ```

   `listen` must be an absolute path of at most 107 bytes under a directory that is not group- or world-writable (missing parents are created `0700`, the socket `0600`). `push_subject` (`mailto:` or `https:`) is required for Web Push delivery and may be omitted if you do not use push. You can set `assets = "/path/to/web/lit/dist"` in `noclip.toml` instead of passing `--assets`, and `coordinator_args = ["--herdr-session", "<session>"]` to target a named herdr session.

   Add a `[[machines]]` table for each SSH destination you want to configure directly:

   ```toml
   [[machines]]
   id = "build"
   name = "Build machine"
   target = "builder@build-host"
   ```

   Configured entries take precedence over herdr profiles with the same ID and connect when herdr discovery fails. IDs use ASCII letters, digits, dots, underscores and hyphens. The IDs `.`, `..` and `local` are reserved.

3. **Start the hub** (with `herdr` running on the hosts you want to watch):

   ```sh
   noclip serve --config /path/to/noclip.toml --assets "$PWD/bazel-bin/web/lit/dist"
   ```

   State defaults to `$XDG_STATE_HOME/noclip` (`--state`) and the admin socket to `$XDG_RUNTIME_DIR/noclip/admin.sock` (`--admin`). Run `noclip doctor` to inspect the running hub and connected machines.

4. **Expose the socket over HTTPS with Tailscale Serve** (keep Funnel off):

   ```sh
   tailscale serve --bg unix:/path/to/private/noclip.sock
   ```

5. **Pair a device:**

   ```sh
   noclip pair
   ```

   This prints JSON containing `url` and an 8-character `code` valid for 10 minutes. Open the URL from a remote untagged device on your tailnet (on iOS, add it to the Home Screen before pairing so Web Push works) and enter the code. Manage paired devices with `noclip devices list` and `noclip devices revoke <id>`.

6. **Optional: install hooks on each machine whose agents use the channel.**

   ```sh
   noclip integrations install --claude --dry-run
   noclip integrations install --claude
   noclip integrations install --agy --dry-run
   noclip integrations install --agy
   ```

   Both commands install a launcher at `$XDG_DATA_HOME/noclip/agent-bin/noclip` (pointing to the running executable, or `--bin PATH`) and back up existing files. Claude uses `SessionStart`, `PermissionRequest`, `PostToolUse`, `UserPromptSubmit`, and `Stop` in `$CLAUDE_CONFIG_DIR/settings.json` (or `~/.claude/settings.json`). Antigravity uses `SessionStart`, `PreInvocation`, and `Stop` in the `noclip` key of `~/.gemini/config/hooks.json`. For channel access, launch `agy` or `antigravity` with the terminal sandbox disabled.

   Use `noclip integrations status --claude` or `noclip integrations status --agy` to inspect hooks. Use `noclip integrations uninstall --claude` or `noclip integrations uninstall --agy` to revert them. Add `--dry-run` to preview the changes. Use `noclip agents manage <pane-or-terminal> --by <pane-or-terminal>` to link two panes for `noclip msg`.

## Development

`bazel test //...` is the single command to verify the repository. It runs race-instrumented Go tests, `//:gazelle_test`, coordinator ELF checks (`//tools/coordcheck:coordcheck_test`), the OpenSSH transport smoke test, TypeScript 7 + strict `lit-analyzer` + Prettier checks, web unit and server tests, Chromium Playwright acceptance and E2E suites, and the default real-agent regression targets.

- Host test requirements include Linux `x86_64`, OpenSSH (`sshd`, `ssh`, `ssh-keygen`), `libstdc++.so.6` and `libgcc_s.so.1` for Node, Chromium's host shared libraries, `/usr/bin/bwrap`, `/usr/bin/strace`, and unprivileged user, mount, PID, and network namespaces. [Build and verification](docs/build.md)
- Pass `--test_tag_filters=-browser` to skip Chromium tests.

### Real-agent harness and manual tests

`//cmd/noclip:real_agent_test` (Claude Code and the agent channel) and `//cmd/noclip:real_agent_codex_test` (Codex CLI) run in `bazel test //...`. Each re-execs inside `/usr/bin/bwrap` with private user, mount, PID, IPC, UTS, and network namespaces, the pinned herdr and agent CLIs as runfiles, local loopback Go stubs for the Messages and Responses APIs, and `/usr/bin/strace` asserting no non-loopback traffic. The harness uses its pinned CLIs and stub credentials.

Opt-in tests excluded from `bazel test //...`:

- `bazel test //cmd/noclip:real_agent_channel_probe_test` (`tags = ["realagent", "manual"]`): Claude hook and wake probes.
- `bazel test //cmd/noclip:real_agent_cli_probe_test` (`tags = ["realagent", "manual"]`): Claude and Codex integration probes.
- `bazel test //internal/transcript:drift_test --test_env=NOCLIP_DRIFT_TEST=1 --test_output=all` audits local transcripts for unmapped record types after agent upgrades. Add `--test_env=DRIFT_STRICT=1` to fail on unknown names or types.

See [docs/build.md](docs/build.md) for build targets, pins, caches, and Chromium host libraries, and [docs/design/](docs/design/) for architecture and protocol documentation.

## License and acknowledgements

- **noclip** is licensed under the MIT License; see [LICENSE](LICENSE).
- **[collie](https://github.com/AltanS/collie)** (MIT, Copyright (c) 2026 Altan Sarisin): Markdown parser (`web/lit/markdown.ts`), screen and transcript fixtures (`testdata/collie/`, `internal/transcript/testdata/collie/`), and design ideas (Ask protocol, composer/outbox, and UX patterns).
- **[T3 Code](https://github.com/pingdotgg/t3code)** (MIT, Copyright (c) 2026 T3 Tools Inc.): design tokens and measurements, re-implemented in `web/lit/tokens.css` and `web/lit/style.css`. Its license ships as `web/lit/public/T3CODE-LICENSE`. The palette steps are those of [Tailwind CSS](https://github.com/tailwindlabs/tailwindcss) v4 (MIT, Copyright (c) Tailwind Labs, Inc.), which T3 Code builds on; its license ships as `web/lit/public/TAILWIND-LICENSE`.
- **[Inter](https://github.com/rsms/inter)** 4.1 (SIL Open Font License 1.1, Copyright (c) 2016 The Inter Project Authors): the UI font, self-hosted as `web/lit/fonts/InterVariable*.woff2`. Its license ships as `web/lit/public/INTER-LICENSE`.
