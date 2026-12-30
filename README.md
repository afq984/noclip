# noclip

noclip is a self-hosted web app for working with coding agents from a phone or a desktop. Its hub runs on your
own Linux computer, starts the agents, and keeps them running while you're away.

Agents run in one of two places:

- **Host:** directly on the computer, as you, with your files and your logins. Claude Code, Codex and Antigravity.
- **A box:** a sandbox with its own files, processes and network. The same agents, each with a copy of your login.

noclip is early software, built from source.

## What works

- **Agents:** start one in a folder with a first message, rename it, stop it. A message to a stopped agent resumes it.
  The list shows which need you. They keep running when the hub restarts.
- **Conversations:** read answers and tool steps as they happen, interrupt a turn, and write while the agent works. Your
  message goes in between two steps, or after the turn for Antigravity. You can answer questions from Claude Code and
  Antigravity, and pick each agent's model and effort.
- **Files:** attach pictures and text files, browse folders from a conversation, open files and comment on their lines.
- **Boxes:** create, start, stop and delete them from the app, choose their agents, and bind-mount folders of the host,
  read-only or read-write. Codex and Antigravity in boxes haven't been tried with a real login yet.
- **Agents together:** agents can start and message others, in a box only those of the same box, and present a diff for
  you to comment on.
- **History:** read earlier conversations, also those from a terminal on this computer. Of these you can continue Claude
  Code's, on Host. To read one from a stopped box, start the box.
- **Notifications:** Web Push when an agent needs you or finishes. The tests don't cover delivery to real phones.

## What doesn't work yet

- Approvals: every agent acts without asking first.
- Answering questions from Codex: noclip shows them, but declines them.
- A terminal in the app, and viewing PDFs or rendered HTML.
- More than one user, starting agents on other computers, and hubs on anything but Linux x86-64.

[docs/decisions.md](docs/decisions.md) says what noclip is meant to become.

## Risks

- **Host agents have full access.** They can do anything your account can, without asking, including deleting your
  files, using your logins and controlling noclip itself. They are off until you turn them on.
- **A folder can run programs.** On Host, only start agents in folders you trust: Claude Code and Antigravity run the
  hooks and MCP servers that a folder's files name, without asking. So does Codex, unless you marked the folder
  untrusted, but it runs hooks only once you approved them in its terminal.
- **Boxes guard against accidents. Don't use them to run code you know is hostile.** They share the computer's kernel.
  An agent in a box can't use files you didn't give the box or reach your local network. It can reach the public
  internet, and use and send away anything in the box or mounted into it.
- **A bind mount is the real folder.** A box can use the sockets in it, even read-only. With read-write, it can change
  scripts and git hooks that you or your Host agents run later.
- **A box gets a copy of the login of each agent you pick for it.** Anything in the box can use it, and either copy may
  be logged out when the other renews it.
- **A paired device acts as you.** Revoke a lost one: `noclip devices list` shows its ID for `noclip devices revoke ID`.
  That may not be enough. Whoever held it could have had a Host agent do anything your account can, or changed your
  files through a read-write bind mount. So also stop agents and revoke devices you don't know, check
  `~/.ssh/authorized_keys` and what starts by itself, and replace your logins and keys. Only reinstalling the computer
  removes all doubt.

See also what noclip [promises and doesn't](docs/decisions.md#security-promises).

## Set up

You need:

- Linux x86-64 with systemd, and [Bazelisk](https://github.com/bazelbuild/bazelisk) installed as `bazel`. Bazel downloads
  the compilers.
- The agents you want, installed and logged in: Claude Code at `~/.local/bin/claude`, Codex at `/usr/bin/codex`,
  Antigravity at `~/.local/bin/agy`.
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

`setup` installs `~/.local/bin/noclip` and its systemd user units, and has them keep running after you log out. Put
`~/.local/bin` on your `PATH`.

**2. Write the settings** in `~/.config/noclip/noclip.toml` (create the folder with `mkdir -m 700 -p ~/.config/noclip`).
Write paths in full:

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

## Development

`bazel test //...` checks everything. [docs/build.md](docs/build.md) lists the system packages it needs. Design notes are
in [docs/design/](docs/design/), many of them drafts.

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
