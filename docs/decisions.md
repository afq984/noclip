# noclip decisions

## Reading this file

- Unmarked text is confirmed by the owner.
- **Proposed** marks text an agent drafted that the owner hasn't confirmed. Agents don't build on it. The owner removes
  the mark to confirm it.
- "Priority: low" repeats a priority the owner gave.
- Items are named, not numbered: "(Boxes)" means the decision called Boxes.

## Purpose

noclip is a web app (PWA), served by the hub, for working with coding agents from a phone or a desktop.
Agents work in **boxes**: isolated places, each with its own files and processes. In a box, agents of any harness
(the programs that run agents, such as Claude Code, Codex and Antigravity) work together on what the user gives them.
After setting noclip up once, the user doesn't need a terminal, except to recover noclip itself (Recovery).

The operations commonly used with a coding agent work through noclip, for several agents at once. "Common" is judged
against coding agents and AI chat apps in general, so sending an image counts.

Terms:
- **The user** runs noclip and works with it, and is the only one who acts with the user's authority (Authority).
- **The owner** decides what noclip is, which is what this file says. The user and the owner are often the same
  person.
- **The hub** is noclip's server. It serves the web app and holds noclip's own records.
- **The host** is the computer the hub runs on. **The hub's account** is the Linux account the hub runs as.
- **A client** is the web app on a paired phone or computer.
- **An agent** is a harness process noclip runs in a box. **A session** is a conversation as its harness
  stores it. An agent works on one session at a time, and may move to a new one, as Claude Code does on `/clear`.

## What the user gets

### Standards

Every feature meets these.
- **Phone.** Good phone support.
- **Desktop.** Good desktop support. That covers normal text operations such as double- and triple-click selection,
  efficient use of space, a self-explanatory interface and intuitive navigation.
- **Slow connections.** Usable over a slow connection between the hub and the client. **Proposed:** That means the hub's
  live traffic to the client. The app's one-time download, its fonts and first setup matter less.

### Features

- **Boxes.** The user creates, sets up and deletes boxes from the app, choosing which harnesses each box runs and which
  host folders it can read. The app asks before deleting a box's own data.
  - **Logins, for now.** A new box gets a copy of each of its harnesses' login files from the hub's account, and the
    user can copy them again. Anything in the box can use those accounts. A copy may log out another copy when its token
    refreshes. Nothing else is copied: no SSH keys, git credentials or harness settings, and copies never go back.
  - **Asking for the models.** So that New agent offers the models there are, noclip asks the harness itself: Claude
    Code, Codex and Antigravity. For that it makes a brief private copy of the harness's login file from the hub's
    account, and deletes it once the harness has answered or was given up.
  - **Proposed: what that copy is.** It's in memory and readable only by the user. Claude Code's and Codex's copies
    can't renew the login. Antigravity's can, as its login lasts only an hour. Nothing goes back to the user's home.
- **Agents.** Every agent in every box, showing which ones need the user, switching between them, and finding a
  session. Managed agents are told apart from the ones the user watches directly. Agents of different harnesses work
  together in one box. The user starts an agent in a box, choosing its harness, folder, mode and model.
  Agents start agents in their own box, with the user's settings (Launching and hosting).
- **Agent view.** Opening an agent shows its conversation: what it was asked, what it did and said, and what
  it is doing now. The user writes to the agent, images included, answers it, and interrupts a turn there; the session
  carries on after an interrupt. The view draws on the harness's own session record, and the live events from its
  interface fill in the turn in progress (Harness interfaces).
- **Questions.** The user answers an agent's questions from the agent's view, typed answers included. Plan
  approvals count as questions. Answers are selected, then sent (Look and feel).
- **Approvals.** Agents in a box start in their harness's mode that doesn't ask before acting, since an
  approval inside a box is a convenience, not a boundary (Boxes). Answering approvals from the app: Priority: low.
- **Notifications.** Web Push tells the user when an agent needs them. Its payload is end-to-end encrypted, so no plain
  text reaches the browser's push service, and the browser is already trusted (No extra trust). Priority: low.
- **Box tools.** A box has tools besides its agents. A tool opens by itself or beside a conversation.
  - **Files.** Browse a box's files and view Markdown, text, images and PDF in the app. HTML shows in a sandboxed
    frame (Agent content). Upload and download. File links in messages open here.
  - **Terminal.** A terminal into the box, running inside it, for anything noclip hasn't built, including features
    only a harness's own terminal app has. It isn't the way back when noclip breaks (Recovery).
  - **Changes.** An agent presents changes to the user, such as the diff of two files, a raw diff, or how a
    change evolved in jj. The user comments on lines and sends the comments to the agent as one review. A comment
    stays attached to the revision it was made on and follows its line as the change evolves, as in Gerrit; where the
    match is uncertain, it shows its original context instead. The agent chooses what to present. Never computed on
    every turn.

### Look and feel

noclip takes T3 Code's design tokens and measurements as its base, re-implemented in noclip's own web
components. noclip's flavor on top:
- **Select, then Send.** An answer to a question or approval is selected, then sent, so a stray tap, or a card that
  appears under the user's finger, doesn't answer it.

Agents tune sizes and spacing. Changing the base or the flavor needs the owner.

### Not building (yet)

Two labels.
- **Not wanted** means agents are likely to propose it and the owner doesn't want it. Each says why.
- **Later** means the owner sees a use. Each says what would bring it forward.

Revisit any item when its reason stops holding, or when the owner becomes convinced otherwise.

**Not wanted**
- **Per-turn diffs, PR flows and worktrees as the unit of work.** They favour one git repository per session, and work
  against polyrepo workspaces and jj. Accommodating every workflow looks very expensive to maintain. A per-turn diff
  also costs the server on every turn; Changes covers the need. Agents may still use worktrees inside a box.
- **A read-only client.** It is probably cheap to maintain, but the owner doesn't expect to use it, and doesn't want to
  build something that isn't exercised in the field.

**Later**
- **A way for agents to answer each other's approvals through noclip.** As a security check it would add nothing,
  since agents in one box can already act for each other (Boxes). As a convenience for a managing agent, it waits for a
  need.
- **Boxes on other computers.** Another box implementation (Boxes), such as one that reaches another
  computer over ssh. Revisit when one computer isn't enough, or when running several hubs gets annoying.
- **Messaging between boxes.** Don't design it until a need shows, and don't make it hard to add:
  addressing an agent stays separate from being allowed to message it.
- **Credentials kept out of boxes.** Harness logins live in each box. Injecting them from outside may become a box
  setting. Priority: low.
- **Voice input.** The better of the platform's dictation and a harness's own voice input wins (Principles). Revisit
  when the owner uses voice input.
- **Per-box settings:** credentials, network (such as offline, or extra destinations), CPU, memory and GPU
  access. Until then every box gets the same defaults.
- **Viewing a box's running web app.** Wanted, and a separate discussion. It needs an origin of its own, with
  no hub credentials.
- **Bind mounts.** **Proposed** (the owner: "I think we should use plain bind mounts. The feature should be called bind
  mounts rather than shared folders so it's clear about the implications (and the fact that it doesn't work on
  non-container boxes).", "I think rw is fine.", "I think we can show a restart is required is OK."): The user gives a
  container box folders of the host as bind mounts, each read-only or read-write, and read-only unless the user says
  otherwise. A mount gives what the folder holds as it is: its files, the mounts inside it, and its sockets, FIFOs and
  file locks, through which a box can reach the programs on the host behind them. noclip's own files, other boxes'
  files, GnuPG's folder and the ssh-agent's can't be mounted, and for now neither can a folder that lies in another of
  the box's bind mounts. A change to the list takes effect when the box next
  starts. Its agents fetch anything else they need into the box.
- **Running an agent outside every box** waits for a need.
- **Agents the user trusts less,** such as a weaker model. Probably a box of their own with approvals on.
  Decide when needed.
- **A separate user ID per box.** Hardening (Boxes). Revisit when an escape test fails in a way a separate ID
  would have stopped.
- **A harness's own relay and automatic reviewer,** shown and perhaps turned off in the app. Priority: low.

## Principles

These hold for every change.

- **Correct by construction.** The engineering is correct by construction rather than by diligence, as far as
  practical. That includes security: Security promises lists what noclip promises, why each holds and the test that
  checks it.
- **Cheap to maintain.** noclip costs little to keep working. Adding or updating one harness is cheap and doesn't touch
  the others.
- **No extra trust.** Using noclip means trusting its code and nothing new besides what the user already runs, such as
  the OS, the network, the browser and the harnesses. noclip's own records stay on computers the user runs, and the user
  decides what is kept and when it is deleted. For example, noclip works without the remote-control relay that comes
  with agent subscriptions.
- **Every feature has a cost.** Every feature must justify its cost, and one that replaces or shadows what a
  platform gives costs more. Prefer what the browser, the OS, the network and the harnesses already give, and where
  two give the same, such as voice input, use the better one. For example, noclip is conservative with keyboard
  shortcuts.
- **One source of truth.** Each piece of data has one source of truth (Data).
- **Observed facts.** noclip records what it observes. It doesn't take an agent's word for a fact, and it
  doesn't guess one from a transcript. (Messages lists the facts.)

## Security promises

These are the promises noclip makes. Each holds by construction, and a test in the gate checks it.
noclip promises only what it controls: a harness's own sandbox, settings and the servers it opens are the harness's,
so noclip contains harnesses in boxes rather than relying on them. Hardening beyond these promises is a feature like
any other, and must justify its cost.

Isolation runs one way. It keeps a box from reaching out. It doesn't keep the host from reaching in: noclip itself
reaches into boxes as the hub's account, and so can any other program that runs as that account or with administrator
rights on the host.

| Promise | Holds because | Checked by |
|---|---|---|
| Only paired clients act as the user over the network. | Every connection proves a paired device's key, and pairing needs a one-time code from the host (the access design note). | `internal/hub/auth/auth_test.go` |
| Nothing in a box can use a file outside the box that wasn't given to that box. That includes the hub's state, configuration, binary and web assets, the Unix sockets the hub listens on, the runtime directory of the hub's account, and other boxes' files. Nothing in a box can see, signal or trace a process outside the box. | Each box has its own mount and PID namespaces, and only what is given to a box is mounted in it (Boxes). | Escape tests (One gate) |
| A box reaches outside services only at public internet addresses, IPv4 or IPv6. It never reaches a private or special-purpose address range, or another box. It never reaches the host's own addresses, its loopback included, or the networks the host is directly on, as they were when the box started. Its DNS traffic on port 53 goes only to the host's resolver. | Each box has its own network namespace. pasta carries its traffic out, and rules the box can't change, loaded before anything in it runs, refuse every other destination (Boxes). | `internal/box/escape` (`TestNetwork`, `TestGatewayLoopback`, `TestDNS`), `internal/box/netrules` (`TestStandIn`), `internal/box/launch` (`TestNetworkChain`) |
| An agent can't use noclip to message, watch or start an agent in another box. | A box's messaging command reaches only its own box, and noclip routes each box's messages on their own (Messages). | `internal/hub/boxes/msgask_test.go` |
| Nothing a box produces runs as code on the hub's origin. | Files from a box are served in an opaque origin, and its HTML runs in a sandboxed frame (Agent content). | `internal/hub/api/chat_test.go` for attachments; file links and HTML need tests |
| Push payloads are encrypted end to end. | Each payload is encrypted to the browser's own key. | `internal/hub/webpush/webpush_test.go` |

**Not promised:**
- isolation between agents in one box: any of them can act for the others;
- protection for what a box is given, such as copied logins or a bind mount (**Proposed**): anything in the box can
  read it, use it and send it anywhere the box can reach;
- network isolation from public addresses the host gains after a box starts, such as on a network it
  joins, until the box restarts;
- network isolation from public-addressed networks the host reaches through a router or VPN;
- secrecy of the host's private names: through the host's resolver and `/etc/hosts`, a box can learn LAN
  and tailnet names and their addresses;
- protection from a stolen client until it is revoked;
- protection from Tailscale's coordination server without Tailnet Lock;
- protection from kernel bugs.

## Decisions

Each decision closes off an option someone will reasonably propose again. It gives the choice, why, and when to revisit
it.

### Trust

#### Boxes: agents run in boxes, each one trust domain

A box is a concept, not one mechanism. It is a place where agents run, with its own files and processes, that keeps
every box promise (Security promises). noclip ships one implementation by default. Another, such as a virtual machine,
a container or another computer reached over ssh, is acceptable when it keeps the same promises. An implementation
counts as a box once it passes the escape tests (One gate).

Every implementation gives noclip the same few things:
- it starts and stops an agent's process, with the agent's input and output reaching noclip, and keeps the agent
  running while the hub restarts;
- it runs noclip's box process inside the box, so every file and repository operation noclip runs for the user, such
  as Files, Changes and the terminal, runs inside the box;
- it keeps a home that survives restarts;
- it is created and deleted from the app.

Whatever the implementation, a box holds one or more agents, of any harness, sharing its files. Its files can hold any
number of repositories, so polyrepo work and jj need nothing special. noclip doesn't create worktrees or tie a session
to one repository. Agents may use worktrees inside a box.

A box is one trust domain. Anything in it can act for any agent in it, for example by editing a harness's settings or
writing to another agent's input. So an approval inside a box is a convenience, not a boundary. Nothing in a box can act
as the user in noclip (Authority). **Proposed:** Each box has a network of its own,
which reaches only the public internet (Security promises).

The hub treats everything in a box as untrusted. It takes input from a box only through the channels noclip supports. It
never uses that input as code, configuration or authority outside the box.

**The default implementation** creates and runs boxes on the host without administrator rights, so the app can create a
box by itself. How it works, and why, is in the box design note.

- **Why:** agents run code that nobody has read, and a harness's own sandbox may be off or may fail, so the kernel keeps
  each box in. The default implementation needs no administrator rights, so noclip can't become a way to gain them:
  whoever takes over noclip gets only what the hub's account already has. A box is defined by its promises, so a virtual
  machine or another computer can replace the default without changing the rest of noclip.
- **Revisit when:** a box can't be expressed through the few things above. Only the owner relaxes a promise.

#### Authority: only the user acts with the user's authority

Only the user can send as the user or grant authority, such as answering approvals, linking agents, changing a box
or choosing an agent's settings. They do it from a paired client, or from the hub's account outside every
box. No agent in a box can do either. An agent may message another agent in its box when the user has linked the two,
when it started the other, or when it replies in a thread between them. Within a box, these rules prevent mistakes,
not attacks (Boxes).

#### Agent content: nothing a box produces runs on the hub's origin

Files from a box are served in an opaque origin. Agent-written HTML shows in a sandboxed frame and may run scripts
there, under a content policy that blocks remote loads. A box's own web server isn't shown on the hub's origin.

- **Why:** a script on the hub's origin acts as the user.
- **Revisit when:** the owner wants to see a box's running web app (Later).

### Architecture

#### Web app: the client is a web app (PWA)

It is the cheapest way to publish everywhere: one codebase reaches phones and desktops on every platform, with no app
store review or fees and no per-client native toolchains.

- **Revisit when:** real phones hit PWA limits that break the Phone standard.

#### Harness interfaces: noclip drives agents through each harness's structured interface

noclip drives each agent through its harness's own structured interface. It doesn't use third-party adapters, read
screens or type keys. The harness's own session record stays the record. A harness qualifies when its interface can
start and resume sessions, send prompts, stream turn events, interrupt a turn, carry approvals and questions, and keep
a session record its own terminal app can open. Which interface each harness uses, and what noclip accepts about each,
is in the harness design note.

noclip never runs two drivers on one session, and stops its own before the user takes a session over in a terminal. A
terminal the user starts by hand isn't noclip's to stop.

- **Why:** typing into a TUI breaks on drafts, dialogs and layout changes, keeping up with each TUI is costly, and
  hooks can't wake an idle agent on every harness. The interfaces carry turn events, interrupts, approvals and
  questions. Third-party adapters add a runtime, release churn and another party in the prompt path.

#### Launching and hosting: noclip starts every agent, and agents outlive the hub

A structured session exists only while something keeps its process alive. So noclip starts agents, in a box, and hosts
them outside the hub's own process: a hub deploy or crash doesn't stop them. A running box outlives the hub and any
single agent.

noclip runs the harnesses installed on the host, and a box's settings say which ones the box gets. noclip doesn't
bundle, download, install or update harnesses.
- **Why:** the user's install is already trusted and keeps itself up to date. Distributing harnesses would make noclip
  a supplier of agent binaries.

An agent may start agents only in its own box. The new agent gets the box's settings, in its parent's mode or a
stricter one; where "stricter" can't be established across two harnesses, noclip refuses. The parent chooses only the
harness, the model and its effort from the box's list, then sends its task as a message. System prompts, harness settings,
automatic reviewers and relays are never the parent's to set.

Every agent noclip starts, whoever starts it, gets noclip's stock start-up text. It says how to use the box's messaging
command, who started the agent, if anyone, and that the user may talk to the agent directly. A parent's task then
reaches the new agent as an ordinary message (Messages). So an agent-started agent is an ordinary session, and the user
can take over its conversation. How each harness receives the text is in the design notes.

- **Why:** the user may want to take over an agent-started agent's conversation. So the agent must know from the start
  that someone besides its parent may write to it, and its session must be one the user can carry on.

noclip drives the agents it starts. Other sessions in a box's harness stores show in the list, and can be resumed.

noclip never treats a turn as finished because a connection vanished, and never replays a prompt it isn't sure was
delivered. A hub restart loses no turn, since the hub catches up from the box. A turn whose box process or harness died
shows as unknown, with the harness's resume offered.

- **Why:** agents that died with the hub would lose their turn on every deploy, and a blind retry can do the same work
  twice.
- **Revisit when:** a harness's interface can reattach to a running session by itself.

#### Messages: the user talks to agents directly; the bus is for agents

The user's conversation with an agent is the agent's own session, through its harness's interface. There is no
separate chat with the user. Agents reach the user through their output, their questions and approvals, and
notifications.

Agents message other agents in their box with the box's messaging command: send, reply, a turn-end notice carrying the
final output, and watches with a deadline, under a loop bound. The command is a small program of its own, separate
from the hub, with no hub commands. A message reaches an agent as a prompt, framed so it can't pass as the user's.

noclip records these facts as it observes them, never as an agent declares them or as a transcript suggests:
- who sent a message: from the identity noclip gave the agent at launch;
- that it was delivered: from the interface's own acknowledgement, such as a Codex turn ID. Where an interface gives
  none, as with an ACP prompt call, noclip records only that it sent it;
- that a turn ended: from the interface's turn result.

Whether a message was read isn't observable, so noclip doesn't claim it.

A message that arrives while an agent is busy, from the user or from another agent, goes in at the earliest point the
harness allows without interrupting the turn. Otherwise noclip holds it until the turn ends. The app shows which.

- **Why:** typing a message into a TUI breaks on drafts, suggestions, open dialogs and layout changes. A separate chat
  channel would duplicate the conversation the harness already keeps.
- **Revisit when:** a harness's interface can't deliver what its TUI can.

#### Recovery: the way back when noclip breaks doesn't depend on noclip

When noclip itself is broken, the user gets back in from a shell on the host, outside noclip: stop any live driver,
resume in each harness's own app, and roll back to the last good hub binary. So the hub's protocol with boxes is
versioned, and the hub's data stays readable by the last good binary.

- **Why:** the owner develops noclip with agents that noclip hosts, so a bad deploy would otherwise cut off the agents
  that would fix it. A terminal inside the app needs a working hub.

### Engineering

#### One gate: `bazel test //...`

`bazel test //...` is the only gate: a change is verified when it passes, so which tests gate a change isn't left to
memory. It should always be fast and correct, and when it isn't, that is a bug in the Bazel build.

- **Pinned:** Bazel pins the toolchains (a C toolchain included), the harnesses and the browser. The
  pinned harnesses are for tests only. A new development computer is easy to set up: it needs only what
  `docs/build.md` lists, and that list stays short.
- **Sandboxed and race-checked:** the gate runs with Bazel's sandbox on, and runs Go's race detector. A test that
  can't run sandboxed carries a tag that gives its reason. Turning the sandbox off for everything is a bug.
- **Size budgets:** tests cap how much data a page sends (Slow connections).
- **Host dependencies:** besides what Bazel pins, the host provides only basics, listed in `docs/build.md`, that don't
  differ across computers in ways that matter. Tests may use them and stay in the gate.
- **Opt-in tests:** a test is left out of the gate only when it needs more than that, and it says why. A probe that
  only logs what it measures doesn't qualify: it asserts the recorded results and joins the gate.
- **No second way:** nothing outside Bazel is documented as a way to build, test or regenerate files, plain
  `go test ./...` included. A second path needs evidence that the gate can't do the job, because an unchecked path
  isn't correct by construction.
- **Contributors:** supporting a contributor's preferred tooling isn't worth its maintenance.
- **Escape tests.** For each promise about what a box never reaches, a hostile script inside a real box tries
  it, and the test asserts that it fails. Every box implementation passes the same tests, run against the box as users
  get it.
- **Why Bazel:** among the tools that can pin all of this, such as Nix, it was picked for one entry point across
  languages, pinned dependencies when moving computers, and parallel tests.
- **Revisit when:** Bazel's rules for a needed language fall behind.

#### Data: who owns what

The hub's own records belong to the hub, such as paired devices, box settings and the events it
observed. Anything the hub holds that comes from another source is a cache: it can be rebuilt, may expire, and is never
authoritative. Where a cache and its source disagree, the source wins. A cached copy becomes a record once its source
expires on its own, but not when the user deletes the source. Caches and operational logs may expire. A record that is
the only copy of something the user keeps is not deleted automatically.

- Sessions belong to their box: they are the harness's own files there. noclip's list of sessions is a cache.
- A box's home is the user's data, so deleting it is the user's call.
- The hub keeps, as its own record, an event it observed on a harness's interface that the session
  record doesn't keep and that delivery or recovery depends on, such as Antigravity's approvals and stop reasons. It
  is deleted with its box.

#### Capabilities: the app follows what each session supports, never a harness's name

The hub's adapter for each harness reports what a session supports, from what the running interface advertises, such
as Claude Code's `initialize`, ACP's capabilities, and Codex's schema and request options. The app offers what the
report says and never branches on a harness's name (`web/lit/harness-kind.test.ts` checks this). Unknown means not
offered: where noclip can't tell whether a message would interrupt a turn, it holds the message until the turn ends.
Events the adapter doesn't recognise are shown, not dropped, and an agent's details show its harness's version.

A harness's report comes from inside a box, so it is display data, never a security fact.

- **Why:** adding a harness shouldn't touch the app, and agents did hard-code harness names before the test existed.

## Open questions for the owner

None open.

## How this file works

- **What gets recorded.** A decision goes here when it closes off an option someone will reasonably propose again, or
  when an agent would otherwise get it wrong. Everything else lives in the code, the tests and the design notes.
- **What a decision says.** The choice, why in plain words, and, where useful, when to revisit it. Any honest reason
  counts, including the owner's preference. A dated instruction from the owner counts; a remark that explores doesn't.
  Where a test checks a decision, say so.
- **Timeless.** The file says what noclip is, never what it was or what replaced what. Dates, versions, line
  numbers and words like "currently" go stale, and stay out.
- **What noclip doesn't do** is stated only where a capable reader would otherwise propose it.
- **Where an item goes.** Ask who notices when it breaks. If the user notices on screen, it is a feature; if
  any reasonable version would do and only the look differs, it is look and feel. If it holds for every change, it is a
  principle. If it picks one of several options a capable agent might choose, and changing it later is costly or moves
  a trust boundary, it is a decision. Anything else, such as a mechanism, a number or a measured version, goes to the
  design notes. Split an item that mixes kinds.
- **Moving an item doesn't change it.** Moving an item between sections keeps its text and its authority. A
  change to the text is marked Proposed.
- **The lists** (Features, Look and feel) say what is approved. Something unlisted isn't ruled out, but an agent asks
  the owner before building it.
- **Removal.** A feature whose upkeep means changing anything else in this file is a candidate for removal.
  Raise it with the owner first, since it may rest on a decision nobody recorded.
- **Who decides.** Agents decide what is reversible and within the confirmed items, and record choices worth keeping in
  the design notes (`docs/design/`). These go to the owner:
  - changing a confirmed item or one of the lists;
  - trusting a new outside party, or moving a trust boundary;
  - anything else that is hard to undo;
  - two principles or standards pulling apart on something that matters.
- **No clear winner.** First rule out any option that breaks a security promise or a standard. Where none of
  the rest clearly wins, take the most straightforward one.
- **A draft on a branch** is not confirmed because of where it sits.
- **Short and few.** Merge items that say the same thing. Leave out numbers, names and mechanisms unless they are the
  point. A standard or principle says what, never how: one that names a technology is a decision in disguise.
- **Examples illustrate; they don't limit.** A list that follows "such as" or "for example" is never complete.
- **Anything can be challenged,** a standard included. Raise it with the owner.
