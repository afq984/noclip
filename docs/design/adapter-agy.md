# Antigravity agents

> **Draft, not approved.** The owner decided the access that Antigravity has on the host, and that noclip asks nothing
> about a folder for now (28 December 2026). The rest is the team's design. **Measured** marks what was run with
> Antigravity 1.6.4 against a stand-in for its provider.

One agent is one `agy acp --stdio`, a child of the box as Claude Code is, and what [box-hub.md](box-hub.md) says of
processes, output, inputs and records holds for it. The codec is
[`internal/hub/boxes/agy`](../../internal/hub/boxes/agy/README.md), which says how the protocol and the conversation's file
are read. The hub's side is `internal/hub/boxes/agy.go` and `agylinks.go`.

**Where they run.** On the host, with the program at `~/.local/bin/agy` and its own login and settings, and in a box that
has Antigravity. There it is the host's program, read-only, with a home of the box's own, so it's started with
`AGY_CLI_DISABLE_AUTO_UPDATE`: only the host's updates itself. noclip never logs in. Without a login Antigravity refuses
the session with "Authentication required" (**measured**), and the page shows that as the reason why the agent didn't
start.

**Its login in a box** is a copy of the host's, made with the box and again when the user asks ([api.md](api.md), Copying
logins again). Nothing else of `~/.gemini` is copied, and nothing goes back. All of this is **measured** with made-up
logins against a stand-in for the provider, 1.6.4 and 1.6.6 alike, and to be checked again after an update:

- The login is `antigravity-oauth-token-unified` with an empty `antigravity-oauth-token-unified-session` beside it, in
  `~/.gemini/antigravity-cli`. An older version's is `antigravity-oauth-token` alone, and later ones go on with it. The
  empty file decides: with it only the first counts, without it only the older one. So a copy leaves the box with exactly
  the files that the host has, and with a whole login also when it's cut off.
- A login that Antigravity keeps in a keyring isn't found, and the app says that there's none to copy.
- A start in a box, a Resume too, is refused with a line that says so if it has no login there and no `settings.json`,
  which can name another way to log in (`agy.LoggedOut`). What the hub can't tell it doesn't refuse.
- A running agent keeps the login that it began with, also after a new one is copied in. It needs a Stop, and the next
  message then resumes it with the new one. So its report has `rereadsLogin` false.
- When the provider refuses the login, the turn ends with Antigravity's words for it and nothing else in the protocol. The
  error's step in the conversation's file has a code, 401 or 16, and is there before the turn's result comes. So after a
  turn that failed the hub reads that one step, and with such a code it's the login rejection of api.md. A hub that isn't
  running just then, or is connecting to the box again, doesn't look later; the next refused turn tells.

**Model and effort.** The list is in the answer that opens a session. It has a model once for each effort
("big-1-low"), and the session's options have the names without one, so the hub shows each model once, with its
efforts. It's saved in `harness_lists` for the next agent, as Codex's is. An agent that runs since before the hub read
it can pick once another one was started or resumed. Where nothing is picked, the user's own default holds.
The hub also asks an Antigravity of its own (api.md, "Asking a harness for its models"). It has no built-in list: without
its server or a login it tells none.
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

**Messages during a turn.** Each new `session/prompt` takes effect at the next model invocation. A running tool or
text stream continues. ACP immediately replies `end_turn` to the previous prompt, even across several consecutive
messages (**measured** with 1.6.4 and 1.6.7). The hub counts that reply as delivery. Only the newest result settles
waits and can send a turn-end notice. A natural finish racing a successful write looks the same, so the hub groups
the prompts when the newer write was saved first. A pending model or effort change, a question or its answer in
progress, or an Interrupt holds further messages until the turn ends.

**When it asks.** `ask_question` ends the turn, and the next prompt is the answer, whatever it says. The question and its
choices are in the protocol and in the conversation's file before the answer (**measured** with 1.6.4 and 1.6.6), and
the page has them from the file, also after a restart of the hub ([ux.md](ux.md), 5.1).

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
by what the turn did and checks its text. When several messages share a file position, the rows must match the
messages in order. This can take until the turn ends. Until then the first row with the words of
the message counts as it, so the page has the message once and as its sender's. Where the hub can't tell, the row says
"sender unknown", as for a message typed in the program's own terminal.

**Updates and going back.** Before reverting to a hub without mid-turn delivery, let active steers finish. An older
hub can suspend an agent on an unread early reply and show superseded messages as unconfirmed. A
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
