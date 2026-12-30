# Antigravity agents

> **Draft, not approved.** The owner decided the access that Antigravity has on the host, and that noclip asks nothing
> about a folder for now (28 December 2026). The rest is the team's design. **Measured** marks what was run with
> Antigravity 1.6.4 against a stand-in for its provider.

One agent is one `agy acp --stdio`, a child of the box as Claude Code is, and what [box-hub.md](box-hub.md) says of
processes, output, inputs and records holds for it. The codec is
[`internal/hub/boxes/agy`](../../internal/hub/boxes/agy/README.md), which says how the protocol and the conversation's file
are read. The hub's side is `internal/hub/boxes/agy.go` and `agylinks.go`.

**Where they run.** Only on the host, with the program at `~/.local/bin/agy` and its own login and settings. noclip
never logs in, and reads or copies nothing of the login. Without one Antigravity refuses the session with
"Authentication required" (**measured**), and the page shows that as the reason why the agent didn't start.

**Model and effort.** The list is in the answer that opens a session. It has a model once for each effort
("big-1-low"), and the session's options have the names without one, so the hub shows each model once, with its
efforts. It's saved in `harness_models` for the next agent, as Codex's is. An agent that runs since before the hub read
it can pick once another one was started or resumed. Where nothing is picked, the user's own default holds.
`turn_models` and `turnmodels.go` do the rest, with what is Antigravity's own (all **measured**):

- **A change holds from the next turn on,** and is taken at any time. It writes none of the user's settings.
- **It's a request of its own, `session/set_model`, and the next prompt has to wait for the answer.** Written together,
  12 of 30 turns still had the model before; after the answer 100 of 100 had the new one. So the hub sends it when a
  message is about to go and no turn is open, and the message stays on hold until it's answered (`tellModel`).
- **A new process has the default again,** also after `session/resume`. So the hub names the model that was used last once
  more, before the first message after a Resume.
- **A model that it doesn't offer any more is refused.** Then the message isn't sent, with the reason `model_gone`, as it
  would go to another model than the user picked. The pick stays, and the next message tries it again.

A hub from before this doesn't tell an agent its model, so after going back a resumed one has the default.

**What they may do.** A new agent has full access to this computer, as those of Claude Code and Codex have there, and
doesn't ask first: `--dangerously-skip-permissions`. Its start is saved with the mode `fullAccess`. One saved with
`default`, as an earlier version did, keeps that at every Resume: it asks for what the user's own settings don't allow,
noclip refuses that and shows it, and the turn then ends (**measured**). It can't start other agents, as they would have
more access than it has.

**A folder's own programs run at the first message, and nobody is asked.** In a folder that has them, Antigravity starts
the MCP servers of `.agents/mcp_config.json` and the hooks SessionStart, PreInvocation and Stop, also where its terminal
would have asked whether to trust the folder (**measured**). There is no setting against it that works. So to start an
agent in a folder is to trust what is in it. New agent says so while Antigravity is picked for the host
(`folderPrograms` in [api.md](api.md)). It says the same of Claude Code and [Codex](adapter-codex.md).

**When the model can't answer.** With an error that may pass, as a used-up quota (429) or an overloaded provider (503),
Antigravity asks again up to eight times, which takes about two and a half minutes. The page shows each error as it
comes, and Interrupt works meanwhile. With others, as a login that is refused, the turn ends at once (**measured**).
Either way Antigravity reports a turn like any other and says the error as its last message. The hub knows it by its
form, a whole message that begins with ⚠ on a line of its own, as the words differ: with a Google login a used-up quota
is "RESOURCE_EXHAUSTED (code 429): …" and a login that ran out "Authentication expired. Please log back in." So the turn
counts as failed: no push says that the agent is done, and an agent that waits for this one gets the error, not a
result. Should a later version of Antigravity write it otherwise, the turn would count as done and the error would still
be on the page.

**Who sent a message.** Antigravity's file doesn't say, so the page takes it from the hub, which finds each message's row
by what the turn did. That takes until the first word or call of the answer. Until then the first row with the words of
the message counts as it, so the page has the message once and as its sender's. Where the hub can't tell, the row says
"sender unknown", as for a message typed in the program's own terminal.

**Updates and going back.** An agent runs on through both, also in the middle of an answer or with a question open. A
version that doesn't offer Antigravity still shows its agents and can stop them, but it writes to none and resumes none:
the page says that it can't with this version. What was sent before waits, and goes out once when a version that offers
them is back; the question can be answered then. An agent saved with `default` still asks after an update, after the way
back and after each Resume (**measured**, by the arguments of its processes and by commands that it had to ask for).

**After a Resume** Antigravity puts a message of its own before the next one, that its subagents and background tasks
were stopped. The page has it as "System" (**measured**).

**How full the context is** isn't shown. Antigravity reports the tokens in use and a window, in `usage_update`, but not
where it compacts by itself, and that is far below the window. **Measured** against the stand-in, with its dummy key:
the window was 1,048,576 for all models tried, and it compacted between 255,702 and 255,956 tokens (24%) with five of
them and between 511,755 and 512,010 (49%) with a sixth. Its terminal shows that point as the server's default, so with
a login it may be another. The figures would make sense once Antigravity reports it in the protocol.

**What stays on the computer.** Antigravity keeps each conversation, in plain text, below `~/.gemini/antigravity-cli`.
