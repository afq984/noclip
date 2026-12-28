# Antigravity agents

> **Draft, not approved.** The owner decided the access that Antigravity has on the host, and that noclip asks nothing
> about a folder for now (28 December 2026). The rest is the team's design. **Measured** marks what was run with
> Antigravity 1.6.4 against a stand-in for its provider.

One agent is one `agy acp --stdio`, a child of the box as Claude Code is, and what [box-hub.md](box-hub.md) says of
processes, output, inputs and records holds for it. The codec is
[`internal/hub/boxes/agy`](../../internal/hub/boxes/agy/README.md), which says how the protocol and the conversation's file
are read. The hub's side is `internal/hub/boxes/agy.go` and `agylinks.go`.

**Where they run.** Only on the host, with the program at `~/.local/bin/agy` and its own login and settings. noclip
never logs in, and reads or copies nothing of the login. A start can't name a model or an effort.

**What they may do.** A new agent has full access to this computer, as those of Claude Code and Codex have there, and
doesn't ask first: `--dangerously-skip-permissions`. Its start is saved with the mode `fullAccess`. One saved with
`default`, as an earlier version did, keeps that at every Resume: it asks for what the user's own settings don't allow,
noclip refuses that and shows it, and the turn then ends (**measured**). It can't start other agents, as they would have
more access than it has.

**A folder's own programs run at the first message, and nobody is asked.** In a folder that has them, Antigravity starts
the MCP servers of `.agents/mcp_config.json` and the hooks SessionStart, PreInvocation and Stop, also where its terminal
would have asked whether to trust the folder (**measured**). There is no setting against it that works. So to start an
agent in a folder is to trust what is in it. The same holds for Claude Code, not for Codex
([adapter-codex.md](adapter-codex.md)).

**What stays on the computer.** Antigravity keeps each conversation, in plain text, below `~/.gemini/antigravity-cli`.
