# noclip

noclip is a self-hosted web app for working with coding agents from a phone or a desktop. You run its hub on your own
Linux computer. The hub starts the agents, keeps them running while you're away, and serves the app, where you read
what they do and send them more work.

Agents run in one of two places:

- **Host:** directly on the computer, as you, with your files and your logins. Claude Code, Codex and Antigravity.
- **A box:** a sandbox with its own files, processes and network. Claude Code only, for now.

noclip is early software for one user, and you build it from source.

## What works

- **Agents:** start one in a folder with a first message, stop it, write to it to resume it, rename it. Several run side by side, and
  the list shows which ones need you. Agents keep running when the hub restarts.
- **Conversations:** read answers and tool steps as they happen, interrupt a turn, and write while the agent works. Your
  message goes in between two steps, or after the turn for Antigravity. You can answer questions from Claude Code and
  Antigravity, and pick each agent's model and effort.
- **Files:** attach pictures and text files, open the files an agent names, and comment on their lines.
- **Boxes:** create, start, stop and delete them from the app, and bind-mount folders of the host into them, read-only or
  read-write.
- **Agents together:** agents can start and message other agents, in a box only those of the same box, and present a diff
  for you to comment on.
- **Host only:** you can browse folders from a conversation, read earlier conversations of Claude Code, Codex and
  Antigravity from the same computer, and continue those of Claude Code.
- **Notifications:** Web Push when an agent needs you or finishes. The tests don't cover delivery to real phones.

## What doesn't work yet

- Codex and Antigravity in boxes.
- Approvals: every agent noclip starts acts without asking first.
- Answering a question that Codex asks through its interface: noclip shows it, but declines it.
- Browsing a box's files. You can open the ones an agent names.
- A terminal in the app, and viewing PDFs or rendered HTML.
- More than one user, starting agents on other computers, and hubs on anything but Linux x86-64.

[docs/decisions.md](docs/decisions.md) says what noclip is meant to become.

## Risks

- **Host agents have full access.** They can do anything your account can, without asking, including changing or deleting
  your files, using your logins and controlling noclip itself. They are off until you turn them on.
- **A folder can run programs.** On Host, only start agents in folders you trust: Claude Code and Antigravity run the
  hooks and MCP servers that a folder's files name, without asking. Codex uses the folder's settings, MCP servers
  included, unless you marked the folder untrusted, but runs its hooks only once you approved them in Codex's terminal.
- **Boxes guard against accidents. Don't use them to run code you know is hostile.** They share the computer's kernel. An
  agent in a box can't use your other files or reach your local network, but it can reach the public internet, and it can
  use and send away anything you put in the box.
- **A bind mount is the real folder.** Through it a box can also use the sockets in the folder, even when it's
  read-only. With read-write, it can change scripts and git hooks that you or your Host agents run later.
- **A box gets a copy of your Claude Code login.** Anything in the box can use it, and either copy may be logged out when
  the other renews it.
- **A paired device acts as you.** Revoke a lost one with `noclip devices revoke ID`.

[Security promises](docs/decisions.md#security-promises) lists what noclip promises and what it doesn't.

## Set up

You need:

- Linux x86-64 with systemd, and [Bazelisk](https://github.com/bazelbuild/bazelisk) installed as `bazel`. Bazel downloads
  the compilers.
- The agents you want, installed and logged in: Claude Code at `~/.local/bin/claude`, Codex at `/usr/bin/codex`,
  Antigravity at `~/.local/bin/agy`.
- For boxes: bubblewrap, passt, nftables, util-linux, `/dev/net/tun` and unprivileged user namespaces.
  `/etc/resolv.conf` must be a [supported layout](docs/build.md#host-resolver-for-boxes).
- An HTTPS address for the app. These steps use [Tailscale Serve](https://tailscale.com/kb/1312/serve).

**1. Build and install,** from a checkout of this repository, as your own user:

```sh
bazel build //cmd/noclip //web/lit:dist
mkdir -p ~/.local/share/noclip-web
cp -rL --no-preserve=mode bazel-bin/web/lit/dist/. ~/.local/share/noclip-web/
bazel run //cmd/noclip -- setup
```

`setup` installs `~/.local/bin/noclip` and its systemd user units, and asks systemd to keep them running after you log
out. The commands below assume that `~/.local/bin` is on your `PATH`.

**2. Write the settings** in `~/.config/noclip/noclip.toml` (create the folder with `mkdir -m 700 -p ~/.config/noclip`).
Paths must be written out in full:

```toml
public_url = "https://<name>.<tailnet>.ts.net"
listen = "unix:/home/<you>/.local/state/noclip-web/hub.sock"
assets = "/home/<you>/.local/share/noclip-web"
tailscale_logins = ["you@example.com"]   # who may open the app
push_subject = "mailto:you@example.com"  # for notifications

# Lets agents run on Host, with full access to this computer.
# host_agents = true
```

**3. Start the hub** and publish it on your tailnet. Leave Tailscale Funnel off: it would open the hub to the internet.

```sh
systemctl --user enable --now noclip.service
tailscale serve --bg unix:$HOME/.local/state/noclip-web/hub.sock
```

**4. Pair a device.** Open the address on another device in your tailnet, since the hub refuses the computer it runs on
when `tailscale_logins` is set. On an iPhone, add the page to the Home Screen first and pair there. Then enter the code
that this prints, within 10 minutes:

```sh
noclip pair
```

**To update,** build and copy the web files again, run `setup` again, then `systemctl --user restart noclip.service`.
Agents keep running.

**If something is wrong,** try `noclip doctor` and `journalctl --user -u noclip.service`.

## Agents in herdr

noclip began as a way to watch agents in [herdr](https://herdr.dev) terminal panes, on this computer and on others over
SSH. That still works, and is separate from Host and boxes. See [Agents in herdr](docs/build.md#agents-in-herdr).

## Development

`bazel test //...` checks everything. It needs a few system packages, listed in
[docs/build.md](docs/build.md). The design notes are in [docs/design/](docs/design/), many of them drafts. Start with
[boxes](docs/design/boxes.md) and the [hub's API](docs/design/api.md).

## License and acknowledgements

noclip is under the [MIT License](LICENSE). It includes or builds on:

- **[collie](https://github.com/AltanS/collie)** (MIT, Copyright (c) 2026 Altan Sarisin): Markdown parser
  (`web/lit/markdown.ts`), screen and transcript fixtures (`testdata/collie/`, `internal/transcript/testdata/collie/`),
  and design ideas.
- **[T3 Code](https://github.com/pingdotgg/t3code)** (MIT, Copyright (c) 2026 T3 Tools Inc.): design tokens and
  measurements, re-implemented in `web/lit/tokens.css` and `web/lit/style.css`. Its palette steps are those of
  [Tailwind CSS](https://github.com/tailwindlabs/tailwindcss) v4 (MIT, Copyright (c) Tailwind Labs, Inc.).
- **[Inter](https://github.com/rsms/inter)** 4.1 (SIL Open Font License 1.1, Copyright (c) 2016 The Inter Project
  Authors): the UI font, in `web/lit/fonts/`.
- **[Unicode](https://www.unicode.org/)** 16.0.0 data (Unicode License v3, Copyright © 1991-2026 Unicode, Inc.):
  character tables in `internal/coordapi` and `internal/screen`. See [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).

The licenses of collie, T3 Code, Tailwind CSS and Inter are in `web/lit/public/` and ship with the app.
