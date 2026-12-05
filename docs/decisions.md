# noclip decisions

This file records what noclip is for and the decisions its owner has confirmed. The owner is the person noclip is
built for, and the goals call the owner "you". noclip's server is called the hub. The order is:
- the purpose and the goals;
- the features;
- the decisions, each after the ones it depends on;
- UI details and scope.

Each decision names the goals it serves, its basis (derived, evidence or arbitrary) and, unless it is derived, when
to revisit it. The rules for all of this are in the last section.

## Purpose

noclip lets you work with your coding agents from your phone or your desktop. The operations you commonly use with a
coding agent work through noclip, for several agents at once and across harnesses: the programs that run the agents,
such as Claude Code, Codex and Antigravity. "Common" is judged against coding agents and AI chat apps in general, so
sending an image counts.

## Goals

- **G1-Phone.** Good phone support.
- **G2-Desktop.** Good desktop support. That covers normal text operations such as double- and triple-click
  selection, efficient use of space, a self-explanatory interface and intuitive navigation.
- **G3-Slow connections.** Usable without a fast connection.
- **G4-Several agents.** Working with several agents at the same time is practical: seeing which ones need
  attention, switching between them, and finding a session.
- **G5-Cross-harness.** Agents of different harnesses can work together.
- **G6-Isolation.** You can run an agent isolated, so that it reaches only what you give it, and noclip still works
  with it.
- **G7-Security.** A reasonable security story and architecture.
- **G8-No extra trust.** Using noclip means trusting its code and nothing new besides what you already run, such as
  the OS, the network, the browser and the harnesses. Your data stays on computers you run, and you decide what is
  kept and when it is deleted. For example, noclip works without the remote-control relay that comes with agent
  subscriptions.
- **G9-Cheap to maintain.** noclip costs little to keep working. Adding or updating one harness is cheap and doesn't
  touch the others.
- **G10-Correct by construction.** The engineering is correct by construction rather than by diligence, as far as
  practical. That includes security.
- **G11-Leverage the platform.** Use what the platforms noclip runs on and talks to already provide. Every feature has
  a cost and must justify it, and one that replaces or shadows what a platform gives costs more. For example, noclip
  is conservative with keyboard shortcuts.

## Features

The owner asked for or accepted each of these. Where a decision below covers a feature, the feature points to it.

- **Agent list.** Every agent on every machine (B5-Machines), showing which ones need you. Web Push (B3-Web Push) tells
  you when one does. You can mark an agent as managed by another agent, and managed agents are told apart from the ones
  you watch yourself. (G4-Several agents)
- **Transcript.** Each agent's session, rendered for reading, with chat messages in place (B13-Chat in place). Not
  yet for Antigravity. (G1-Phone, G2-Desktop)
- **Chat.** You and an agent message each other through noclip's channel, with images. It is off by default (B9-Chat
  opt-in), and not yet available for Antigravity. Agents use the same channel to message each other. (G1-Phone,
  G2-Desktop, G5-Cross-harness)
- **Approvals and questions.** Answer them from a card, including typed answers (B11-Approvals). Stop a turn.
  (G1-Phone, G2-Desktop)
- **Screen and keystrokes.** The TUI's screen and a key pad, for anything noclip hasn't built and for recovery
  (B1-TUI). (G1-Phone, G2-Desktop)
- **Per-harness capabilities.** The UI offers only what works for each agent's harness, going by flags the hub sends,
  never by harness name. (G2-Desktop, G9-Cheap to maintain)

## Decisions

### B1-TUI: agents run in their own TUI, which noclip tolerates

Each agent runs in its harness's terminal UI (TUI). That is tolerated, not a goal:
- noclip can't start a session yet (see Not building (yet));
- harnesses are likely to ship new features in their TUI first;
- the TUI is the way back when noclip breaks or lacks a feature.

noclip builds its own path for what is used often, and reaches the rest through the TUI's screen and keystrokes.

- **Serves:** G1-Phone, G2-Desktop, G9-Cheap to maintain.
- **Basis:** derived from noclip not starting sessions, and from the observation (2026-11) that TUIs get features
  first.
- **Not decided:** whether noclip should read and drive agents through a harness's app-server or SDK instead of its
  hooks and transcripts, as it does today. An app-server is an alternative if it proves cheap to maintain and gets
  new features soon after the TUI does. Measured so far: Codex's TUI already runs on its app-server and shows a
  session driven from outside live. Antigravity 1.5.23's idle TUI also shows a turn started over ACP, its prompt and
  reply, live. Whether the TUI's own process runs that turn isn't known yet.
- **Revisit when:** noclip can start sessions, or TUIs stop getting features first.

### B2-Web app: the client is a web app (PWA)

One codebase publishes to phones and desktops on every platform, with no app store review or fees and no native
toolchains.

- **Serves:** G1-Phone, G2-Desktop, G9-Cheap to maintain.
- **Basis:** derived from G9-Cheap to maintain: it is the cheapest way to publish across platforms.
- **Revisit when:** real phones hit PWA limits that break G1-Phone.

### B3-Web Push: notifications use Web Push

Web Push is how a web app is notified while it is closed. Its payload is end-to-end encrypted, so no plain text
reaches the browser's push service, and the browser is already trusted (G8-No extra trust).

- **Serves:** G1-Phone, G4-Several agents.
- **Basis:** derived from B2-Web app.

### B4-Access: devices reach the hub over Tailscale, and only paired devices are accepted over the network

A paired device is a phone or computer that the owner has paired using a one-time code
from `noclip pair` on the hub. It then proves itself with its own key on every connection. Attachment downloads and
uploads, which the browser makes outside that connection, use short-lived links bound to the device and checked
against revocation.

- **Serves:** G7-Security, G8-No extra trust.
- **Basis:** derived for paired devices. Tailscale is arbitrary: it is the network the owner already uses, so it adds
  no new trust, and it supplies the HTTPS that a web app needs.
- **Revisit when:** the owner moves to another network.

### B5-Machines: noclip reaches each machine over ssh, and each machine is one trust domain

In noclip, as in herdr, a machine is anything ssh logs in to: a computer, another Unix user on it, or a sandbox behind a
ProxyCommand. Two accounts on one computer are two machines. The hub runs on one always-on machine. Over ssh, with the
owner's ssh config, it starts a coordinator on each other machine: noclip's per-machine helper, which lives only as long
as its connection. On the hub's own machine, the coordinator is started directly. herdr (B7-herdr) runs the agents on
each machine. Machines need no noclip daemon, no open port beyond ssh's, and no enrolment.

Each machine is one trust domain. Agents on a machine aren't isolated from each other, or from noclip's processes
there: the hub on its machine, and the coordinator on each machine.
- An agent on the hub's machine can act as the owner.
- An agent on another machine can speak for any agent on that machine, but no further: the hub trusts a coordinator
  only for facts about its own machine.

So run agents you don't fully trust on a machine of their own. Isolation is what machines are for. Reaching other
computers comes free with ssh, so it is a nice-to-have.

- **Serves:** G6-Isolation, G7-Security, G9-Cheap to maintain, G11-Leverage the platform.
- **Basis:** mostly arbitrary. Among the reasonable ways to isolate, the owner finds it simpler and more secure than
  the sandboxes built into harnesses. ssh follows from G11-Leverage the platform: it already logs in to every kind of
  machine.
- **Revisit when:** a better workflow for isolating agents appears.
- **Open:** a sandbox on the same computer needs its own design for which workspace files it can see.

### B6-Machine boundary: across machines, noclip connects agents only to you

noclip carries nothing from an agent on one machine to an agent on another. Across machines, an agent can message
only the owner. So noclip's channel never becomes a path for code or prompts from one trust domain into another.
noclip uses your ssh config as it is and makes no attempt to harden it: forwarding that the config enables, such as of
an ssh agent, reaches the machine too.

- **Serves:** G6-Isolation, G7-Security.
- **Basis:** derived from B5-Machines.
- **Revisit when:** the owner becomes convinced that agents on different machines need to work together, and a
  design for it exists.

### B7-herdr: herdr runs the agents' TUIs on each machine

herdr, a terminal multiplexer for agents, runs the agents' TUIs. The coordinator uses it through one package, for four
things: which process belongs to which pane, agent status, screen reads and keystrokes. The channel uses herdr only to
identify agents, so that channel messages don't depend on a TUI (B8-Channel), and a dependency test enforces that.
noclip's list of machines can come from herdr's machine profiles or from noclip's own config.
noclip doesn't run TUIs itself, because that would add a long-lived noclip process to install, update and trust
on each machine, and would make recovery depend on noclip (B1-TUI). herdr itself isn't a goal.

B5-Machines and this decision were chosen together and lean on each other, so challenge them together.

- **Serves:** G9-Cheap to maintain, G10-Correct by construction, G11-Leverage the platform.
- **Basis:** derived from B1-TUI and G11-Leverage the platform: use an existing TUI host, behind one interface.
  Choosing herdr is arbitrary: it was already in use.
- **Revisit when:** herdr can't run on a machine that noclip must support, or drops or moves a method noclip uses, or
  a second TUI host is actually needed.

### B8-Channel: messages go through noclip's own channel, not typed into a TUI

Messages between you and an agent, and between agents, go through noclip's channel: the `noclip msg` command, which
agents run, plus the harnesses' hooks. Typing a message into a TUI breaks on drafts, suggestions, open dialogs and
changes to the TUI's layout.

Limitations accepted for now:
- an idle Codex or Antigravity agent isn't woken by a new message, and reads it at its next turn;
- Codex sessions on the shared app-server daemon, and Antigravity run with `--sandbox`, have no channel;
- a Codex agent is refused until its mode is known, which is after its first prompt;
- Antigravity has no owner chat (not yet).

- **Serves:** G5-Cross-harness, G10-Correct by construction.
- **Basis:** evidence: typing failed in live use (2026-11), for example when the TUI's suggestion was sent instead
  of the text.
- **Revisit when:**
  - a harness version can wake an idle agent. A probe in the gate (B14-Bazel) checks this whenever a pinned harness
    version changes (not yet);
  - the idle-wake limitation blocks real work;
  - a harness drops hooks;
  - herdr offers a way to type a message with better guarantees than keystrokes.

### B9-Chat opt-in: chat is off until you turn it on for an agent

Chat is new, and the TUI is the fallback (B1-TUI), so each agent starts with chat off. With chat on, the composer (the
text box under an agent's view) sends through the channel, except in the Log and Screen views: Send follows the view,
and those views show the TUI. With chat off, it types a prompt into the TUI, as you would at its terminal. The
composer's safeguards, such as not typing while a dialog is open, stay proportionate: a safeguard gets lighter when it
causes development pain.

- **Serves:** G1-Phone, G2-Desktop, G9-Cheap to maintain.
- **Basis:** derived from B1-TUI.
- **Revisit when:** chat proves reliable enough to be on by default.

### B10-Channel facts: set by noclip or the owner, not declared or guessed

Who sent a message, where its text begins and ends, whether it was delivered and read, and which agents may message
each other are all set by noclip or the owner.
- **Not declared:** the sending agent doesn't state them, as a sender flag would. A declared fact goes wrong when an
  honest agent reuses a command it read in another agent's transcript.
- **Not guessed:** noclip doesn't work them out from what an agent appears to have done, for example deciding that a
  message was read because a `noclip msg` call shows up in a transcript. A guessed fact goes wrong when a transcript
  row is late or missing.

One rule infers a fact on purpose. An agent's final output in a turn becomes its reply to the messages it read in that
turn: yours, and those from agents waiting for a reply. Agents often answer in their output instead of through the
channel. The output comes from the harness's Stop hook, not from the transcript.

An agent may message the owner when its chat is on. It may message another agent only when the owner has linked
the two, one managing the other, or when it replies in a thread between them. Links join agents on one machine
(B6-Machine boundary).

Only the owner writes as the owner or grants authority, such as approvals: from a paired device (B4-Access), or from
the hub's own machine. Because a machine is one trust domain (B5-Machines), agents on the hub's machine can do the
same. Agents on other machines can't act as the owner, though they can answer the dialogs of agents on their own
machine.

- **Serves:** G5-Cross-harness, G10-Correct by construction.
- **Basis:** derived. Messages need a channel (B8-Channel). Setting these facts costs little, and declaring or
  guessing them is wrong by construction. How noclip sets them is a working decision.
- **Revisit when:** a feature needs the channel to be a security boundary, such as agent-to-agent messaging across
  machines (B6-Machine boundary).

### B11-Approvals: answered through the harness's hook where the terminal allows it, by keystrokes otherwise

When an agent needs permission to run a tool, or asks you a question, its TUI shows a dialog, and noclip shows the
same request as a card. noclip answers it in one of two ways:

- **Hold, the structured path:** the harness's hook waits for noclip's answer and returns it directly. This is the
  reliable path, and it allows answers that keystrokes can't give, such as a denial with a reason.
- **Keystrokes:** noclip types the answer into the TUI's dialog, after checking that the screen still shows that
  dialog. This depends on the dialog's layout, so it is less reliable. It is the default for tool approvals on a
  harness whose dialogs hide during a hold.

On some harnesses, such as Codex, a held tool approval hides its dialog from the terminal until the hold ends, and the
terminal must keep working (B1-TUI). So a harness holds tool approvals by default only when every dialog stays live and
answerable at the terminal during a hold, which today is Claude Code. You can change a harness's default, and one
agent's switch overrides it. A question's dialog stays live during a hold, so questions hold wherever the harness has a
hook for them, which today is Claude Code only. Antigravity holds nothing yet. When a hold ends without an answer from
noclip, for example on a timeout, the dialog goes back to the terminal and to its card.

- **Serves:** G1-Phone, G2-Desktop, G10-Correct by construction.
- **Basis:** derived from G10-Correct by construction for preferring hooks, and from B1-TUI for keeping the terminal
  working. Arbitrary for how the harness default and the agent switch combine. Which dialogs stay live and answerable
  during a hold is evidence from Claude Code 2.1.332 (2026-12-05), Codex 0.167.0 and Antigravity 1.5.23.
- **Revisit when:** a pinned harness version changes which of its dialogs stay live during a hold.

### B12-Source of truth: each piece of data has one source of truth

Transcripts and screens belong to their machines. Chat messages, their attachments, and the send and read positions the
hub records (B13-Chat in place) belong to the hub. Where All places a message is derived from those. Anything the hub
holds that comes from another source is a cache: it can be rebuilt, it may expire, and it is never authoritative. A
cached copy becomes a record once its source is gone.

- **Expiry:** caches and operational logs may expire. A record that is the only copy of something the owner keeps,
  such as chat messages and their places, attachments, or History's session records, is not deleted automatically.
- **Queued text:** text that the composer is waiting to type into a TUI may be lost on a restart, since you can send
  it again. The hub's copy, kept for up to 24 hours, is a cache.

- **Serves:** G8-No extra trust, G10-Correct by construction.
- **Basis:** derived.

### B13-Chat in place: the transcript with chat in place, in three views

The transcript and the chat are two sequences. Each is in order as its own writer sees it: the harness writes the
transcript, and the hub records the chat. Their clocks differ, so there is no single true order across them. The All
view (below) merges the two, and the merge is best effort. Placement is presentation, not a channel fact (B10-Channel
facts).

- **All:** the agent's transcript, with every chat message of this conversation merged in. The merge guarantees:
  - **Order:** the transcript keeps its order, and each sender's messages keep theirs.
  - **Nothing dropped:** every message of this conversation appears in All. An owner message that the agent hasn't
    read, or never will, stays at the end with its delivery state and controls. With no readable transcript, All
    lists the messages as Chat does.
  - **Known anchors hold:** when the hub knows where in the transcript a message was sent or read, the message sits
    there. Where an anchor conflicts with order, for example when an agent reads your messages out of order, the
    anchor wins.

  Between anchors, a message may be placed by any reasonable rule, including by time. A reply that the agent gives
  in its normal output instead of through the channel is picked up by a hook and marked in place.
- **Chat:** your messages with this agent, from the hub's store, so it is always complete.
- **Log:** the plain transcript.
- **Switching:** moving between All and Chat keeps the reading position by message id, when both views hold the
  message. Show in context jumps from Chat to the message's place in All.

- **Serves:** G1-Phone, G2-Desktop, G10-Correct by construction.
- **Basis:** arbitrary for showing chat in place: it is an experiment. Derived from G10-Correct by construction and
  B12-Source of truth for the guarantees.
- **Open:**
  - how much misplacement between anchors is tolerable;
  - which anchors the probes can establish about which came first, such as the turn a message was read in.

  A placed message may move as more of the transcript loads, until that becomes a problem.
- **Revisit when:**
  - the owner reads mostly in Chat, or stops using Show in context;
  - a desktop Chat column beside the transcript is wanted.

### B14-Bazel: one way to build and test

`bazel test //...` is the only gate: a change is verified when it passes. It should always be fast and correct, and
when it isn't, that is a bug in the Bazel build.

- **Pinned:** Bazel pins the toolchains (a C toolchain included), the harnesses, herdr and the browser. A new
  development computer is easy to set up: it needs only what `docs/build.md` lists, and that list stays short.
- **Sandboxed and race-checked:** the gate runs with Bazel's sandbox on, and runs Go's race detector. A test that
  can't run sandboxed carries a tag that gives its reason. Turning the sandbox off for everything is a bug.
- **Size budgets:** tests cap how much data a page sends. (G3-Slow connections)
- **Host dependencies:** besides what Bazel pins, the host provides only basics that don't differ across computers in
  ways that matter, such as glibc and OpenSSH. Tests may use them and stay in the gate.
- **Opt-in tests:** a test is left out of the gate only when it needs more than that, and it says why. A probe that
  only logs what it measures doesn't qualify: it asserts the recorded results and joins the gate.
- **No second way:** nothing outside Bazel is documented as a way to build, test or regenerate files, plain
  `go test ./...` included. A second path needs evidence that the gate can't do the job, because an unchecked path
  isn't correct by construction.
- **Contributors:** supporting a contributor's preferred tooling isn't worth its maintenance.

- **Serves:** G3-Slow connections, G9-Cheap to maintain, G10-Correct by construction.
- **Basis:** derived from G10-Correct by construction: with one gate, which tests gate a change isn't left to memory.
  Choosing Bazel among the tools that can pin all of this, such as Nix, is arbitrary. It was picked (2026-11) for
  one entry point across languages, pinned dependencies when moving computers, and parallel tests.
- **Revisit when:** Bazel's rules for a needed language fall behind.

## UI decisions

Unless an item says otherwise, its basis is arbitrary: a judgment of taste, to be tuned once it is used. Tuning an
item, such as a size or a spacing, is a working decision. Changing what an item says needs the owner. Most items come
from the owner's design reviews of 2026-11-08 to 11-10 and of 2026-11-26.

**Layout**

- **Transcript first.** An agent's view opens on its rendered transcript. The screen is secondary. (G1-Phone,
  G2-Desktop)
- **No side terminal column on the desktop.** The screen swaps with the transcript instead. (G2-Desktop)
- **Reading column.** Desktop text keeps to a column of limited width, because long lines are hard to read. Basis:
  evidence: the line lengths typography recommends. (G2-Desktop)
- **Dense, not wordy.** Where a common UI pattern carries the meaning, the text goes. Density and a self-explanatory
  interface often don't conflict. (G2-Desktop)

**Look**

- **Light theme first.** Colours come from theme tokens, so other themes stay possible. Dark mode isn't a focus.
  (G2-Desktop)

**Answering**

- **Select, then Send.** A dialog option is chosen first and then sent with Send. No option is answered by a double
  tap, so a stray tap can't widen a permission. Basis: derived from G7-Security, so this isn't tuned away.
  (G1-Phone, G2-Desktop, G7-Security)
- **Typed answers.** Questions accept a typed answer, in a field that looks like a field. Not yet for questions read
  from the screen with multi-select, previews or notes, such as Codex's. (G1-Phone, G2-Desktop)
- **No quick replies.** Nothing needs them. (G9-Cheap to maintain)
- **A request card collapses to a bar,** so you can scroll back and the composer stays visible while an approval or
  question is open. (G1-Phone)
- **Keystrokes live in the Screen view,** the view of the TUI's screen. Two keys appear elsewhere: a Stop button on
  the row that shows the agent working, and an Esc button on a card read from the screen. (G1-Phone, G2-Desktop)

## Nice to have

Nice-to-have features are features that no goal needs. A nice-to-have stays while it is harmless, meaning cheap to
maintain and not fighting another decision. When it stops being harmless, prefer removing it to fixing it. Raise the
removal first, since the feature may rest on a decision nobody recorded. Any agent may propose removing something it
finds no reason to keep.

- **Other computers:** agents on other computers, which come free with ssh (B5-Machines).
- **History:** a list of past sessions.
- **Harness sandboxes:** agents running inside the sandboxes built into their harnesses. noclip doesn't rely on these
  for isolation (B5-Machines).
- **Secret redaction:** known secret formats, such as API keys and tokens, are masked before text leaves the agent's
  machine.

## Not building (yet)

These are features noclip doesn't build yet. Some are common operations that the Purpose would include. Each item says
why not yet. Revisit when that reason stops holding, or when the owner becomes convinced otherwise.

- **Launching agents.** Agents can start agents through herdr, but noclip can't start one for you. This is wanted.
  What's missing is a design for starting an agent with a workspace.
- **Per-turn diffs, PR flows and worktrees.** They favour one git repository per session, and work against polyrepo
  workspaces and jj. Accommodating every workflow looks very expensive to maintain.
- **A way for agents to answer each other's approvals through noclip.** As a security check it would add nothing,
  since agents on one machine can already act for each other (B10-Channel facts). As a convenience for a managing
  agent, it waits for a need.
- **A read-only device scope.** It is probably cheap to maintain, but the owner doesn't expect to use it, and doesn't
  want to build something that isn't exercised in the field.

## How decisions are organised

There are three tiers.

1. **Goals:** what the owner wants noclip to achieve. They are confirmed by the owner and unlikely to change.
2. **Blessed decisions:** how noclip meets the goals, confirmed by the owner. Everything in this file after the goals is
   blessed, except what is marked Open or Not decided. These decisions may change when new evidence or technology
   appears.
3. **Working decisions:** like blessed decisions, but not confirmed with the owner. Most are made by the agents that
   work on this repository. They live in `docs/working-decisions.md`, and are recorded only when the evidence or
   technology at the time matters to the outcome.

Anything can be challenged, including a goal, for example when two goals conflict or when the reasoning has a
mistake. The lower the tier, the lower the bar. When a question has to go to the owner, the answer should land as a
missing goal or blessed decision, so that no working decision records "the owner's call". A choice that nobody would
challenge to make room for something else, such as using Go or TypeScript, isn't recorded.

**Goals strive to be timeless.** A goal says what, never how. It names no technology or mechanism, and it would
still hold if noclip were rebuilt on different technology. A goal that names one is a decision in disguise.

**Decisions strive to be minimal,** both in number and in length:

- **Few decisions.** Merge decisions that say the same thing. When several share a concept, state the concept once,
  at the highest tier it fits.
- **Short decisions.** A decision records the choice and why it was made, and nothing an agent wouldn't act on.
  Details such as numbers, names and mechanisms belong to the tier below, unless the detail is the point.
- **Justified exclusions.** A decision rules out an alternative only by naming the goal that the alternative fails.

**Not yet.** A decision that the code doesn't follow yet says so with "not yet" and what is missing, so that an agent
can tell a target from a description.

**Examples illustrate; they don't limit.** A list that follows "such as" or "for example" is never complete, and no
rule is narrowed to its examples.

Every decision states its basis:

- **Derived:** the only reasonable choice given the tiers above.
- **Evidence:** chosen because of a measurement, probe or observation, named with its date or version.
- **Arbitrary:** any reasonable choice works, and one was picked. Revisit if it gets in the way.

"Revisit when" names what would change the answer. A decision that fits none of the three bases is a flag: it goes
to the owner, or to a debate between agents arguing each side.
