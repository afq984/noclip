# noclip

noclip is a self-hosted web app for working with coding agents (Claude Code, Codex and Antigravity) from a phone or
desktop. Its hub runs on your Linux computer and keeps the agents running while you're away.

Agents run in two places:

- **Host:** directly on the computer, as you, with your files and logins.
- **A box:** a sandbox with its own files, processes and network.

noclip is early software, built from source.

## What works

- **Agents:** start one in a folder with a first message, rename it, stop it. A message to a stopped agent resumes it.
  The list shows which need you. They keep running when the hub restarts.
- **Conversations:** read answers and tool steps as they happen, interrupt a turn, and write while the agent works. Your
  message goes in between two steps, or after the turn for Antigravity and Codex's `/compact` and `/review`. You can
  answer questions from Claude Code and Antigravity, and pick each agent's model and effort.
- **Files:** attach pictures and text files, browse folders from a conversation, open files and comment on their lines.
- **Boxes:** create, start, stop and delete them and choose their agents; with Host agents on, also bind-mount host
  folders, read-only or read-write. Codex and Antigravity in boxes haven't been tried with a real login.
- **Agents together:** agents can start and message others, in a box only within it, and present a diff for you to
  comment on.
- **History:** read earlier conversations, also from terminals on this computer. Of these you can continue Claude Code's
  on Host, if no terminal or noclip agent has them. To read a stopped box's, start the box.
- **Notifications:** Web Push when an agent you started needs you or finishes a turn of a minute or more. Tests don't
  cover real phones.

## What doesn't work yet

- Approvals: agents run in modes that don't ask, and noclip refuses any permission request.
- Questions from Codex: noclip shows but declines them.
- A terminal in the app, and viewing PDFs or rendered HTML.
- More than one user, agents on other computers, and hubs on anything but Linux x86-64.

[docs/decisions.md](docs/decisions.md) says what noclip should become.

## Risks

- **Host agents have full access.** They can do anything your account can, without asking, even delete your files and
  control noclip. They are off by default.
- **A folder can run programs.** Only start Host agents in folders you trust: they run the hooks and MCP servers that a
  folder names, without asking. Codex doesn't if you marked the folder or one above it untrusted, and runs only hooks
  you approved in its terminal.
- **Boxes guard against accidents. Don't run code you know is hostile in them.** They share the computer's kernel. A box
  can't use files you didn't give it, or reach private addresses or the networks the computer was on when the box
  started. It can reach other public addresses, also on a VPN or a network joined later, and send away anything in it or
  mounted into it.
- **A bind mount is the real folder.** A box can use the sockets in it, even read-only. Read-write, it can change
  scripts and git hooks that run on Host later.
- **A box gets a copy of the login of each agent you pick for it.** Anything in the box can use it, and either copy may
  be logged out when the other renews it.
- **A paired device acts as you.** If you lose one, remove it from your tailnet and revoke it: `noclip devices list`
  shows its ID for `noclip devices revoke ID`. Whoever held it could do anything your account can with Host agents on,
  and use your boxes with their logins and mounts even without. So from a device you trust, stop agents and affected
  boxes, revoke unknown devices, check `~/.ssh/authorized_keys` and what starts by itself, and replace logins and keys.
  This may miss something.

See what noclip [promises and doesn't](docs/decisions.md#security-promises).

## Set up

You need:

- Linux x86-64 with systemd, and [Bazelisk](https://github.com/bazelbuild/bazelisk) installed as `bazel`.
- The agents you want, logged in: Claude Code at `~/.local/bin/claude`, Codex at `~/.local/bin/codex`, Antigravity
  at `~/.local/bin/agy`. Boxes need [these layouts](docs/design/boxes.md#mounts).
- For boxes: bubblewrap, passt, nftables, util-linux, `/dev/net/tun` and unprivileged user namespaces.
  `/etc/resolv.conf` must be a [supported layout](docs/build.md#host-resolver-for-boxes).
- An HTTPS address for the app. These steps use [Tailscale Serve](https://tailscale.com/kb/1312/serve).

**1. Build and install,** from a checkout, as your own user:

```sh
bazel build //cmd/noclip //web/lit:dist
mkdir -p ~/.local/share/noclip-web
cp -rL --no-preserve=mode bazel-bin/web/lit/dist/. ~/.local/share/noclip-web/
bazel run //cmd/noclip -- setup
```

`setup` installs `~/.local/bin/noclip` and its systemd user units, and tries to keep them running after you log out. If
it warns about linger, do as it says, or logging out stops the hub and boxes. Put `~/.local/bin` on `PATH`.

**2. Write the settings** in `~/.config/noclip/noclip.toml` (create the folder with `mkdir -m 700 -p ~/.config/noclip`).
Write paths in full:

```toml
public_url = "https://<name>.<tailnet>.ts.net"
listen = "unix:/home/<you>/.local/state/noclip-web/hub.sock"
assets = "/home/<you>/.local/share/noclip-web"
tailscale_logins = ["you@example.com"]   # who may open the app
push_subject = "mailto:you@example.com"  # for notifications

# Lets agents run on Host, with full access to this computer, and boxes get new bind mounts.
# host_agents = true
```

**3. Start the hub** and publish it on your tailnet. Leave Tailscale Funnel off: it opens the hub to the internet.

```sh
systemctl --user enable --now noclip.service
tailscale serve --bg unix:$HOME/.local/state/noclip-web/hub.sock
```

**4. Pair a device.** Open the address on another, untagged device in your tailnet. On an iPhone, add the page to the
Home Screen first and pair there. Then enter the code that this prints, within 10 minutes:

```sh
noclip pair
```

**To update,** build and copy the web files again, run `setup` again, then `systemctl --user restart noclip.service`.

**If something is wrong,** try `noclip doctor` and `journalctl --user -u noclip`.

## Development

`bazel test //...` checks everything. [docs/build.md](docs/build.md) lists the system packages it needs. Design notes,
many still drafts, are in [docs/design/](docs/design/).

## License and acknowledgements

noclip is under the [MIT License](LICENSE). It includes or builds on:

- **[collie](https://github.com/AltanS/collie)** (MIT, Copyright (c) 2026 Altan Sarisin): Markdown parser
  (`web/lit/markdown.ts`), transcript fixtures (`internal/transcript/testdata/collie/`), and design ideas.
- **[T3 Code](https://github.com/pingdotgg/t3code)** (MIT, Copyright (c) 2026 T3 Tools Inc.): design tokens and
  measurements, re-implemented in `web/lit/tokens.css` and `web/lit/style.css`. Its palette steps are those of
  [Tailwind CSS](https://github.com/tailwindlabs/tailwindcss) v4 (MIT, Copyright (c) Tailwind Labs, Inc.).
- **[Inter](https://github.com/rsms/inter)** 4.1 (SIL Open Font License 1.1, Copyright (c) 2016 The Inter Project
  Authors): the UI font, in `web/lit/fonts/`.

The licenses of collie, T3 Code, Tailwind CSS and Inter are in `web/lit/public/` and ship with the app.
