# Harnesses: which interface noclip drives

> **Draft, not approved.** This note says which structured interface noclip drives for each harness, and what noclip
> accepts about each. The rule is in the box decisions in [decisions.md](../decisions.md) (Harness interfaces): noclip
> drives each agent through its harness's own structured interface, never by reading screens or typing keys.

## Interfaces

noclip drives Claude Code through its stream-json interface, Codex through its app-server, and Antigravity through ACP.
How the hub drives Claude Code in a box is in [The Claude Code adapter](adapter-claude.md), and how it follows the others'
agents in [Codex agents](adapter-codex.md) and [Antigravity agents](adapter-agy.md).

Claude Code's Agent SDK drives the same binary over the same interface, but in Python or TypeScript, which would add a
runtime to every box.

## Accepted

- Claude Code's control messages are undocumented.
- Antigravity's replay of a session drops approvals and stop reasons, so noclip keeps a record of those (the box
  decisions: Data).
- A message sent mid-turn behaves differently on each harness (the box decisions: Messages).
- A feature only a TUI has means handing the session to the Terminal.

**Revisit when:** Claude Code's control messages change faster than is cheap to follow, or its Agent SDK comes to Go.
