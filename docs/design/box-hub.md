# Boxes in the hub

> **Draft.** The hub keeps the records needed to reconnect to a [box](boxes.md) without
> repeating a start, losing a question or sending a prompt twice.

## What the hub keeps

Before sending Create, the app saves a fresh key. The hub saves the requesting device
and key with the original label and set of harnesses. A retry returns the current box,
even after a rename. Refuse a changed request under the same device and key. Only the
caller that inserted the box may prepare its home and copy logins. Deleting the box
releases the key, so a later retry creates a new box.

Each box keeps its ID for life. Generate 128 random bits, check the store and host
paths for collisions and create the box directory exclusively. The hub keeps settings
revisions and a record of each instance. It installs the versioned box program before
atomically publishing the settings that name it. Those settings include the hub's
effective state folder and other paths to protect.

The hub creates the data folder and home before copying logins, and the journal
and runtime folders before first launch. After each exclusive creation, sync the
parent and check that the opened folder is empty and does not predate creation.
Save its inode and birth time in `box_folders`, keyed by box and role. Finish
the save even if the request is cancelled. Renew the runtime proof on exclusive
recreation after a reboot.
Never issue proof for an existing folder, even after a crash. If birth time is
unavailable, warn with the path and leave the folder unproven.

Before requesting a start, the hub freezes the desired settings revision for that
launch. Later edits apply to the next launch. A replacement found on the same unit
keeps the frozen revision until the unit stops. The hub retains past revisions and
retired instance IDs until the user deletes the box.

Within an instance the hub records the ID, intended job and outcome of each start. For
each child it keeps input IDs and outcomes, separate stdout and stderr positions, and
the harness events needed for delivery or recovery. These include pending approvals and
stop reasons that the harness may omit from its own session record.

An agent's name is a label, kept apart from the request that started it so that the user can
change it later. The records refuse to mark the box `host` as `deleting`, to record its home as a
folder noclip made, and to hold a login helper or copy for it: its home is the user's own.

The session belongs to the harness in the box. The hub's session list is a cache.
Stopping a box preserves its home and records. Only the user can confirm deletion.
After confirmed unit exit, walk from trusted directory descriptors, child first,
without following links or crossing mounts. Require matching roots, role, inode
and birth time, including for an interrupted creation. Compare the device with
the trusted parent's at deletion. Device numbers can change across reboots, so
the hub does not save them. If proof is missing or differs, keep the folder and
the box record and show the user the path. Delete records only after cleanup.

## Invariants

- **One router per box.** The manager takes one exclusive lock per trusted runtime
  root before startup checks. Hold it until all clients have closed and workers have
  joined. The hub pins each private socket by box ID. Everything on it is box data.
  A router can address, watch and start agents only in its own box. Resolve the sender
  by process and the target by local agent ID in the same running instance. Recheck
  both jobs and the router before dispatching delayed work.
- **Save before sending.** One issuer serialises all starts in a box, helpers included.
  Save the instance, job and increasing start ID before sending. Serialise writes per
  child and save each request and input ID first. Keep login bytes out of hub records.
  Commit each outcome before advancing its sequence.
- **One driver per session.** A repeated start request from the same source returns
  its saved job. Reject changed intent under that key. Reserve a known session within
  its box and harness as soon as the start is saved or the session becomes known.
  Keep the claim through uncertainty until the hub confirms the driver ended or never ran.
- **One answer per question.** A held message has no input ID. Dispatch assigns one
  and, for an answer, claims the open question in the same transaction. Release the
  claim only if no bytes were written and the question is still open.
- **Query, never resend.** Resolve a lost reply by its saved ID. A completed pipe write
  establishes that bytes were sent. Only a harness acknowledgement establishes delivery,
  and only a turn result establishes completion.
- **Commit before acknowledging.** Commit events, recovery state and both consumed byte
  positions together. Only then let the box release those prefixes. Leave incomplete
  frames available for replay. Drain both streams through EOF, even after exit.

## Recovery order

1. Before serving, compare the hub's effective paths with each active box's published
   settings. If any differ, refuse to serve and name the units the user needs to stop.
   Leave running boxes alone.
2. Keep each router closed to new work while reconnecting with the recorded instance.
   A connection loss leaves turns pending. An incompatible protocol calls for a restart
   by the user. On confirmed replacement, retire the old instance and mark outstanding
   operations unknown. Never carry process numbers, start IDs, input IDs or offsets over.
3. On the same instance, query every outstanding start and write, helpers included.
   A cancelled first query leaves the obligation intact. Continue draining known children
   while waiting so a full output journal cannot block input recovery.
4. Restore drivers and pending questions, catch up from both committed positions and
   confirm them even on idle streams. Admit work only after recovery is durable. If a
   driver or box died without a turn result, show **Outcome unknown** and offer **Resume**
   through the harness. Never run two drivers on the same session.
5. **Caught up** means read as far as the box had come when a pass began, so a box opens
   while its agents write. What they wrote since is read next, without waiting for news.
   A full output journal still needs a pass that finds nothing new, since only that tells
   a stall. So an agent that prints without any pause keeps its box closed: a known limit.
6. **One supervisor for each box that may run**, so that no box waits for another. It
   opens the box, and after any trouble opens it again: at once, then after 1, 2, 4 … 60 s.
   The delay starts over after the box was open for 10 s.
   A Start or Stop wakes it, which doesn't disturb an open box, and cuts short an opening
   under way. After a Stop it checks that the unit is gone. It ends with its box, while
   holding the mutex that a wake takes, so that no Start is missed. At shutdown the hub
   first refuses box calls and ends the supervisors, then lets HTTP drain, then waits for
   the box calls still under way.

## Reading an open box

While a box is open, its supervisor runs the **live loop**. One pass visits each agent once,
saves what it wrote, and then does what the pass showed:

- An agent that ended and is read to the end is released. One whose output is faulted isn't,
  while its box stays open.
- An agent whose input stopped, or whose close is still owed, gets its input closed.
- An agent that never had an Initialize gets one. That runs beside the loop, so an agent that
  doesn't read holds up nobody.
- An agent's oldest held message goes in, beside the loop, once `claude.Eligible` says that
  Claude Code can take it. Saving a message wakes the loop. Held messages whose run ended or
  is suspended, or whose device was unpaired, are discarded with that reason.
- A write that the last hub left open is asked about, beside the loop. Opening the box
  asks once and doesn't wait, since an agent that doesn't read could keep it closed for all.
- After any failed call, a paused router or a journal that stays full, the loop ends, and
  the box is opened again.
- **One agent's error is its own.** An error in reading or tending one agent that isn't the box's (a lost or silent
  connection, a call given up, records that changed under the reader) opens the box again the first time, which settles
  what it left. If that agent fails again the box stays open, the agent is logged once and tried again each pass. After
  5 s of that it gets an `unfollowed` fault on stdout: nothing more of its
  output is read, its page shows `output_unusable`, and it takes only what stops it. Like any faulted output, it is
  released once it has ended, with what was unread saved.
- Opening a box with a full journal waits until its agents pause, to tell whether a line is
  stuck there. If they don't pause for 5 seconds, the box opens all the same, and the log says
  so. Its loop then finds a stuck line once they do.

**When it reads:** at once if the pass left more, else when the box reports news, when a wake
says that records changed, or after a second. The wait has a connection of its own, since it
would hold up any other call on a shared one. Between passes the loop pauses 20 ms for each
box whose agents write, and at least 50 ms, so that busy boxes leave the database to others.

**Time limits:** a box has 10 s to answer, and a visit may hold its place among all boxes for
10 s. The time spent waiting for a place doesn't count.

**What it tells,** in order for each box and only after saving: each live frame, that an agent's
process is gone, and that an agent's record changed. Receivers only queue. What was read
while a box was being opened isn't told, so they read again after each opening. Opening reads
only a little over 512 KiB of each agent. The loop reads what is left and tells of it like of
anything new, however old it is.

## Migration rule

The last good hub must be able to open the live store after rollback. Additive extensions
get their own markers. An addition to the hub's own tables is a numbered file of its own,
`migrations/ext_NNNN_….sql`, listed with its marker in `store/extensions.go`; it adds tables, never
changes one the last good hub reads, and leaves `user_version` alone. The box tables use `meta['box_schema']`, initially `1`, and leave
the base schema and `user_version` at 12. Advance the base version only when the last
good binary can read the new version. Restoring an older database could lose evidence
of requests already sent and events already acknowledged.

Ordinary `store.Open` leaves a base-only store without box tables or a marker.
When the hub serves boxes it calls `store.OpenWithBoxes` to install both in one
transaction. Both paths check an existing extension and refuse partial, conflicting
or newer definitions without changing the box records.

## Records for the first Claude Code driver

### Failures to test first

Use one live store, a real box client and a peer that counts frames. Kill the hub on
each side of a commit, send, reply and confirmation. Keep the box running. These are
acceptance tests for the transactions below.

- **Live rollback.** Interrupt installation before the marker. Retry, leave a pending
  start and write, a session claim and a checkpoint, then run the pre-box store and
  machine operations. Reopen with the new hub. All evidence survives and recovery
  sends only queries for those IDs.
- **Startup cuts.** Retry a Create before and after saving its generated ID. Lose
  the start reply, restart after binding the child, then lose the initialize write
  reply. Race a held prompt with success arriving before the pipe outcome. A wrong
  ID, error, exit or silence must never enable the prompt. After a committed Create
  fails, retry the same key, then try a new key with the spent agent ID. Replay a
  lone error result after startup status changes. It must still be a startup error.
- **Duplicate prompt.** Race two submissions, lose the write reply and restart after
  settlement but before output. Count one request, one input ID and at most one
  write. Change the line encoder and retry with the same payload. Return the saved
  operation. Changing the payload or job under that key must fail.
- **Queue after restart.** With 11 MiB written and queued, race an 11 MiB head and a
  smaller follower without advancing stdout. Neither can pass. Observe cancellation
  of the first prompt twice across a restart. Only its space returns. Also cancel a
  started prompt late, refuse and discard before start, omit lifecycle frames from
  launch and lose the capability mid-run. Only a matching boundary permits progress.
- **Stop race.** Compete with held and fresh prompts. Crash after the final interrupt
  settles and before close. Repeat with a blocked writer, while initializing,
  and when ready before the first `system/init`. Only the last of those three
  gets an interrupt, without queue cancellation. No later input is allocated.
  Interrupt T, let U start before the line arrives, then observe U abort.
  Keep T as the intent. Withhold the result after a question withdrawal and
  verify the question stays closed across restart.
- **Broken result.** Corrupt A's result before B's start and result in one read.
  Lose the commit reply. B cannot finish A. Repeat with split and truncated lines,
  a refused session change, sixteen 16 MiB partial lines and a full box journal.
  Another box must progress and the user must be able to stop the stalled child.
- **Reset before Attach or Resume.** Scan an empty registry, commit a refused
  reset and try both operations on another agent's session. Restart and repeat.
  Refuse even with a scan override. Repeat after an unexpected session change.
  Allow another box throughout and recheck normal eligibility after the
  suspended driver ends.
- **Release evidence.** Lose each final confirmation and the forget reply. Try
  pending input, an unknown exit and a descendant holding a pipe open. Retire a
  mixture of ended, starting, live and uncertain drivers. No early or double release.
- **Resume twice.** Attach an external session, restart and Resume twice, checking
  the actual stock text on each run. Repeat after Create. Fail an intermediate
  attempt before start and separately before readiness. Race stale and current
  requests. Also retire an idle agent with no session file. No attempt can erase
  an earlier unknown outcome.
- **Old holds.** Replace a job on the same instance, then reuse a process number
  after retirement. Old holds remain visibly unsent and discardable. A dispatched
  input with unknown outcome must never appear in that list.

### Keys and transactions

The router owns every durable step. The adapter builds commands and lines, judges
eligibility and decodes bytes from explicit inputs. It has no store, clock or socket.
Box output reports observations. Only authenticated user intent supplies authority
([decisions on authority, messages and data](../decisions.md)).

All operational keys include the router's box. **Job** identifies one immutable start.
**Child** binds that job and start ID to an instance and process number. **Request**
is the authenticated source and retry key, separately for starts and inputs. Reserve
a separate hub source for initialization. **Event** adds stream, absolute frame end
and ordinal to the child. A turn key is local to its job.

Use one start slot per box including helpers and one write slot per child. After
waiting, recheck admission and register the call against the same router. Hold the
slot through outcome commit. Each save or settlement is one transaction. Check the
instance, job and prior state inside it. Only one pending start per instance and one
pending write per child are allowed. Run socket calls outside transactions and
admission locks. On disconnect or uncertain commit, bar admission, join outstanding
calls and reload. Only the caller with a definite fresh allocation may send.

| Step and key | Preconditions | Atomic writes | Observed reply | On restart |
|---|---|---|---|---|
| **Install** · store | Box service requested, base 12, empty extension or exact known definitions | Create all box objects and marker together | Commit or reject the whole change | Retry an absent installation. Preserve and refuse partial or unfamiliar schemas. |
| **Reserve** · start request | Check intent first. In the issuer slot check running instance, launch revision, next ID, free session and agent. For Attach and Resume exclude any unreleased session move in this box. | In `Start`'s save callback verify instance and ID. Save intent, job, pending start, counter and starting driver with its claim together. | Failed save sends nothing. A duplicate returns its saved operation. | Query the saved start. Never issue it again. |
| **Bind** · instance and start ID | Exact pending job | Save outcome. On success bind the child and zero its counters and positions. For this agent set startup to waiting and make the driver live. | `notStarted` releases the claim. `unknown` keeps it reserved. A lost reply leaves the start pending. | `QueryStart` until settled. No higher start while pending. |
| **Initialize** · hub key `init:<job>` | Bound live child, waiting, input open, no suspension or prior allocation | Save the request and first pending input together. Whichever of Settle and Observe supplies the last readiness fact also marks ready and clears the matching Resume card. | Require both `written` and a committed successful control response for this job's assigned initialize ID while still eligible. | Allocate only if absent after reconciliation. Query if pending. If written, await the receipt. |
| **Hold** · prompt request | Bound live job, open input, no stop or suspension. May still be initializing. | Save job, kind, user payload digest, encoded line, length, order and correlation ID. No input ID yet. | Return held or the existing disposition. | Recheck the oldest hold of each live job. |
| **Dispatch** · child and request | Re-evaluate the queue in the write slot using the latest `system/init`. Ordinary Interrupt requires the expected open turn and a ready driver. | Assign the next input ID, advance the counter and mark dispatched with one pending write. Save Interrupt's intended turn and line. | Write once after commit. The control reply reports only the control outcome. | Query every assigned pending ID. Only a message goes back on hold, and only after the box answered `notWritten`. |
| **Settle** · child and input ID | Exact pending input and request binding | Record the pipe outcome, drop the body and retain identity, digest, length and receipts. On uncertain framing also record close due. | `written` means sent. `notWritten` means no bytes, and none later under this ID. In the same commit a message then goes back on hold with its line and loses its input row, while its run takes input and the answer has no error. Otherwise, or after three cut writes in a row, it is discarded with a reason. Nothing else is written again. `unknown` can include a runnable line missing LF. | Query on missing outcome. Close if due and drain even after an unknown write. |
| **Stop** · child and user request | Recheck binding even during recovery. Try the slot without waiting. Check cancellation support in the latest `system/init`. | Save Drain or Stop, bar allocations and mark close due. Only Stop may reserve one final interrupt in that same commit. | Record cancellation facts separately. Successful `CloseInput` marks input closed. | Query any pending write alongside repeatable close. Never allocate a replacement interrupt. |
| **Observe** · child and event | Match active binding, both old positions and exact decoder state | Save complete prefixes' events, decisions, matches, both new positions and next state together. Publish after commit. | A matching withdrawal closes the displayed question. Only a matching result closes a turn. Confirm committed prefixes by reading again. | Reload both positions. Exact replay verifies events and state and reuses saved decisions without repeating effects. |
| **Suspend** · child, stream and byte range | Lost continuity or refused effect on a verified job | Preserve prior facts. Record the fault, affected interval and dispatch bar with any safe progress. | Show the stall and unresolved turn. Keep draining safe streams. | Respect the bar even if the original conflict has disappeared. Allow cleanup. |
| **Release** · child and driver job | Known exit and every input settled. Require confirmed drain or the loss path below. | Record forget due before calling it. End only the matching driver and retain its Resume target. | Successful forget or subsequent confirmed absence completes pending forget. | Retry pending cleanup. Earlier disappearance keeps the claim. |
| **Retire** · instance | Confirmed unit death or verified replacement, old calls joined | Retire once. Settle pending operations as unknown, preserve observed results and unresolved origins, end every remaining driver of this instance and release its claims together. | Connection loss alone changes no ownership. | Skip ended rows. No old operation crosses into a new instance. |
| **Resume** · agent and start request | Same checks as Reserve plus the latest attempt and original target below | As part of Reserve replace just the expected ended driver. Carry the target through startup. | Only the new job's readiness dismisses its card. | Return the saved attempt on retry. Preserve the target through failure. |
| **History** · original job and request | Join via the immutable start even after driver replacement | Explicit discard changes only a held row and clears its body. | Show obsolete holds as not sent, separate from dispatched outcomes. | No automatic transfer. Sending again requires a new request. |
| **Reconnect** · box and recorded instance | Fresh client on the verified socket, ordinary admission closed | Bind a new instance only after a verified handshake for that launch. Commit each reconciliation under its original key. | Require successful Hello and a complete watch. | Recover independently. Open admission only after settlement and catch-up. |

### Installation and compatibility

The **first box-aware deployment waits for the whole first slice**. Land all
definition changes in 4b.1, 4b.2, 4c and 4d before starting part 6. Each part edits
unreleased box schema 1 in place, updates the box SQL golden once and extends
the rollback fixture. Keep base SQL byte-identical to version 12, `user_version`
at 12 and `meta['box_schema']` at `1`.

Test the pre-box version-12 fallback on one database, one writer at a time.
Populate the new fields through `OpenWithBoxes` fixtures. Exercise the pre-box path with
`openBase` and the existing store tests. Run the machine tests on populated
`StoreWithBoxes` fixtures too. Finish each with a fresh `Open` and compare all
box records, including pending IDs, claims, events and checkpoints.

An older development schema with marker 1 fails the definition check at startup.
Only for disposable development data, stop the hub and test boxes, back up the
store, drop the box tables and remove the marker together, then reopen. This
discards all box history. Never do this on a deployed store.

First box-aware deployment freezes these definitions, including indexes. Ship a compatible
reader before enabling new writes or moving either version. For independent additions
prefer separately marked `driver_*` tables with box-scoped foreign keys and cascading
deletion. Keep their indexes off frozen tables. Preserve jobs with missing required
metadata or unsupported state and suspend them. Never reconstruct intent from defaults.

### Changes to box schema 1

These are the complete definition changes for this slice. Names in parentheses
denote composite keys. Child means `(box, instance, process)`. All new job
references include `box` and point to `box_starts(box, job)`. Keep the existing
box deletion cascades. Check cross-row conditions on the transaction's connection.

| Table | Columns or index | Constraint and meaning | Part |
|---|---|---|---|
| `box_starts` | `operation`, `requested_folder`, `folder`, `requested_mode`, `mode`, `requested_model`, `model` | For Claude Code agents require create, attach or resume, an agent, a session and resolved choices. Null requested fields preserve omissions. An explicit default can be a resolved choice. Helpers have no agent choices. | 4b.1 |
| `box_starts` | `starter`, `stock_version`, `snapshot_policy`, `accept_incomplete_scan` | Require the trusted original starter, positive text version, default or off policy and a boolean scan override for these agents. Create uses default, Attach uses off and Resume copies the origin's policy. | 4b.1 |
| `boxes` and `box_requests` | `boxes.last_request_id`, `box_requests.hub_id`, unique `(box, hub_id)` | Require a nonnegative counter starting at zero and a positive signed 64-bit ID on every request. Increment and insert together. Refuse overflow. The ID is also the order. | 4b.2 |
| `box_requests` | `line_id`, `line_version`, `line_bytes` | All three present for a generated CLI line, all absent otherwise. Require a UUID, nonempty encoding name and positive byte count including LF. Keep metadata after settlement or discard. | 4b.2 |
| `box_requests` | Checks on existing `body` and `body_sha` | Store the exact line while held or pending and check its length. Require a 32-byte user payload digest for prompts even when the body is gone. Keep both fields null for login. | 4b.2 |
| `box_requests` | Unique index `box_request_line` on `(box, job, line_id)` | Only where `line_id` is present. Reserve this field for hub-generated IDs. Keep the existing source and key uniqueness. | 4b.2 |
| `box_requests` | Extend `state` with `local`. Reuse `kind` and `turn`. Add `cancel_queued`. | Only Drain and Stop can be local, without a line or input. Drain is always local. A dispatched Stop requires the boolean cancel choice. All others leave it null. Require a matching `box_inputs` row exactly for dispatched requests on write and reload. | 4b.2 |
| `box_requests` | Unique index `box_final_interrupt` on `(box, job)` | Only for a dispatched Stop. Transition from open to closing and reserve this input in one commit. | 4b.2 |
| `box_starts` | `expected_job`, `origin_job`, `origin_turn` | Resume requires both job references. Other operations leave the triple null. The existing `session` completes the target. A null turn with an origin job means idle. | 4c |
| `box_drivers` | `resume_job`, `resume_turn` | Existing `job` is the latest attempt. No target means both new fields null. A turn requires an origin job, which requires the existing session. For Resume compare both jobs, session and nullable turn against the same ended driver. | 4c |
| `box_processes` | `startup` | For this driver, waiting → ready or failed. Other children have null startup. The ready flag is `startup=ready`. Set it and clear only the matching Resume target together. | 4d |
| `box_processes` | Reuse `adapter_version` and `adapter_state` | Decoder state alone remembers whether a turn has ever opened. Version 1 includes the current turn, its init status, process advertisements and open question IDs. No extra column. | 4d |
| `box_processes` | Reuse `input_state` | `closing` means close due for Stop, Drain, uncertain framing and an input the box has stopped. Both closing and closed bar allocation. | 4b.2 |
| `box_processes` | `suspended_bytes`, `suspended_digest`, `bad_start`, `bad_end`, `bad_count`, `bad_code`, `bad_move` | Charge individual event rows after suspension. Store the last batch digest and one run of later damaged frames. Keep evidence of a session move until release. | Streaming |
| `box_events` | `decision`, `matched_hub_id` | Require `applied`, `refused` or `recorded` (no effect). Keep decoded fields immutable. Optional `(box, matched_hub_id)` references the unique request. Check its assigned child, job and kind. | 4d |
| New `box_stream_ranges` | Child, `stream`, `kind`, `start_offset`, `end_offset`, `code`, `reason` | Primary key (child, stream, kind). Child references `box_processes` with cascading deletion. Stream is stdout or stderr. Kind is fault or loss. Require a reason code, bounded detail and nonnegative start. Exclusive end is at least start or null for unknown extent. | 4d |

Keep the first fault per stream, even if no bytes can advance. Its presence
is the durable suspension and bars new writes for the child. A separate loss
row per abandoned stream records explicit discard without overwriting the fault.
Both checks use the child key. Existing EOF, exit, forget and gap fields keep
their roles.

Use existing event kind, turn, question, correlation and versioned payload for
control outcomes, lifecycle facts, withdrawals, results and diagnostics. Emit one
observation per UUID in `system/init`'s `user_message_uuids` in order. Each gets its own
ordinal, turn and optional request match. Thus a merged turn can release several
prompts' space on its result without asserting delivery. On replay compare the
decoded facts and reuse the stored decisions and matches.

### Start intent and Resume

Look up the key before generating a session ID, scanning for a holder or applying
current defaults. Repeat the lookup under the issuer slot and enforce uniqueness at
save. Compare the user's original choices, including omissions. Reject changed
intent. An identical retry returns the original job even after it ends. Keep
generated values separate from the comparison.

`box_starts` keeps the operation, agent, harness, folder, requested and resolved mode
and model, original starter, stock text version, snapshot policy, session and Resume
target. Create generates a fresh UUID and uses `--session-id` with default
snapshotting. Attach names an external session and uses `--resume` with
`--system-prompt-snapshot off`. Pass stock text on every start. Resume uses
`--resume` and inherits the original starter and policy, including that flag on
every external attempt. A failed Create proves no session origin. Never infer
ownership from the existence of a start row. Only a ready Create establishes a
hub-created session. Start in the mode that doesn't ask. Resume uses saved
launch choices. Reported mode and model changes are display only for that job.

Create and Attach insert a driver under a new agent ID. Committing Reserve
spends the ID for the life of this box, even on `notStarted` or failed startup.
A failed save spends nothing. For a saved failure, retrying the same key returns
that attempt. A fresh Create needs a fresh ID. Only Resume can replace a driver.
Agent IDs are single-use. Each harness needs conditional Resume or fresh IDs.

For Attach and Resume scan inside the box before taking the start slot. Refuse a
known live holder, disclose an incomplete scan and require explicit user acceptance.
The scan is advisory. A terminal can start later. If a later scan finds another
holder, report the conflict without changing the saved outcome of the start.
Enforce the unique claim on box, harness and session at save.

After a `/clear` Claude Code goes on in another session. In the commit that applies its
`session` event, move `session` on `box_starts` and `box_drivers` together, and keep the
one before in `agent_moves(box, job, n, session, before, at, named)`. If another driver
has the new session, an ended one too, refuse the frame and suspend this child alone. A
repeated save of that commit finds the new session and changes nothing. A repeated start
compares with the session it once asked for, the first `before`.

A refused `conversation_reset` or a different reported session leaves the live
process on a possibly unclaimed session. Observe saves a `reset` or `session_change`
fault and keeps the old claim. Inside Reserve's save transaction, join such faults
through their child and start to the driver still naming that job. **Refuse every
new Attach or Resume in that box** until all such drivers end, even if the
registry is empty or the user accepted an incomplete scan. Release or retirement
removes the block without deleting the fault. Other boxes can proceed.

Keep **two references** on `box_drivers`, the latest attempt and the outstanding
Resume target. Only a ready job sets a new target at release or retirement.
If job A ends with turn T open, its Resume target is (A, T, session). For an idle
agent use (A, no turn, session). After attempt B fails, the latest job is B and
the target still names A. Attempt C must compare both in Reserve, including the session and
nullable turn. Require the same box, agent and harness across attempts. Save both
expectations with C. Only one conditional update of the ended driver can win.
Failure before readiness leaves the target intact. Readiness clears it without
changing A's history. If no session file exists, show the failure and offer an
explicit fresh Create without replay.

### Startup and input order

Startup status tracks initialization alone. While waiting, require a live,
unsuspended child with open input and no exit to mark ready. A definite non-write,
unknown write, matching error response or exit before readiness fails initialization
and records close due. Closing early also ends the wait as failed. Silence offers
Stop and keeps waiting. Hold prompts from process binding until ready.

Only the decoder's saved state tells whether a turn has opened in this process.
A `result` with no open turn is a startup observation before the first turn and
an orphan thereafter. Replaying a frame with its original state gives the same
classification even if initialization has since succeeded or failed.

In the first save, advance a per-box counter and give the `box_requests` row its
unique hub ID and order. Check retries first, including after settlement. Compare
the original job, kind, target and payload digest. Return the saved disposition
without allocating again. Changed fields fail. Only the dispatcher advances a hold.
For prompts hash the user's ordered blocks with SHA-256. Length-prefix each
block's type, media type and exact text or image bytes. Exclude generated IDs,
wire encoding and the line terminator. On retry after an encoder change, return
the saved disposition without re-encoding.

Keep the child input ID and CLI line ID separate from the hub ID. For a line,
persist the encoding name (`noclip-claude-line/1`), exact UTF-8 length including
LF and the adapter's UUID derived from box, source and key. Require uniqueness for
these generated UUIDs within the job. Match receipts only to already assigned inputs
of the same job and kind. Use `command_uuid` for prompt lifecycle and `request_id`
for controls. Save the match with the event even if settlement comes later.
A receipt cannot authorize a user action.

Take the child's slot before reading the queue. In the allocation transaction read
the **first held prompt for this job** by hub ID. Recheck the live binding, ready
state, open input, absence of exit, stop, suspension, forget or pending write,
and the current checkpoint and turn. Compute eligibility from those rows on the
transaction's connection. A write can settle with no change to either stream
position. Recompute after any wait. Replace the idle-only check
for prompts with the rules below. A prompt names a job and has no assigned turn.
Keep all other input guards, including the separate question claim check.

For Dispatch and Stop read only this process's latest committed `system/init`
advertisements from the decoder state. The `initialize` reply establishes no
capabilities. Before the first `init` or after a flag disappears, treat it as absent.

1. Join this job's dispatched prompts to their input outcomes and matched events.
   Count each `written` line once until taken, definitively refused, cancelled or
   discarded before start, or released by the fallback below. Derive the sum from
   membership. Duplicate and late cancellations never return space twice.
2. Require at most **16 MiB** including the candidate. Never skip a large head.
   Check the separate **20 MiB** box limit after base64 and envelope, including
   the actual input ID. Use the largest possible ID when checking a hold for fit.
3. With an open turn or any outstanding prompt, require the latest `system/init`
   to advertise `msg_lifecycle_v1` and every outstanding prompt to have `queued`.
   An open turn needs its own `init`. Re-evaluate on each settlement and observation.
   Without that support send only when idle with no outstanding prompt.
4. Without `started`, an `init` naming the prompt in `user_message_uuids` and the
   matching turn's `result` can retire that prompt's byte count. Persist this
   association across checkpoints. This permits serial progress without asserting
   delivery. If no boundary can be established, show a stall and offer Stop.

`queued` acknowledges the prompt. `started` binds it to the turn and session it
actually joined. A turn opens on the first `started` or `init` while idle. Further
starts join it until `result`. Use the opening prompt ID or a stable opening offset
for a background turn. An echo, isolated `completed`, session file or silence proves
neither delivery nor a safe retry. Interpret a pipe outcome before any error.
With no outcome, only an explicit refusal of the write proves no bytes were sent.
Otherwise use `Query`. A refused query leaves the input pending. A confirmed missing
child makes it unknown and keeps the driver reserved.

### Interrupt and shutdown

Interrupt takes the write slot ahead of held prompts and rechecks its target after
waiting. Save that turn in `box_requests.turn` as user intent. The CLI interrupts
whatever turn is running when the line arrives. Show the receipt and each turn's
own result. If T finishes and U starts in transit, never credit U's abort to T.
Drain closes input, which can withdraw a question and run queued work.

Stop now tries the slot without waiting. Only an admitted, ready, writable child
with a free slot can get the final interrupt. Include `cancel_queued` only if the
latest `system/init` advertised `interrupt_cancel_queued_v1`. Before that first
frame an eligible child gets a plain interrupt. Queued work may still run.
During initialization skip the interrupt and close. Record a stop with no write
as a local request without an input ID.

Both Drain and Stop persist `input_state=closing` before releasing the slot or
issuing close. This bars every later allocation, including initialization and held
work. A previously assigned write may still run. Attempt the reserved interrupt
once, then close. Bound the wait. Use the independent control connection for
close even if a write or query blocks. Keep named cancellations, `still_queued`,
already taken prompts and uncertain outcomes distinct. After a Stop, signal the
process group of an agent that stays: SIGTERM, then SIGKILL. A Drain sends none.
Neither a signal nor close proves exit.

### Streaming and recovery

One consumer per child reads both streams fairly. Pass the decoder the saved state,
bytes after the saved positions and an EOF indication per stream. Consume stderr as
bytes. Keep a split stdout line unconfirmed. At true EOF a nonempty suffix is a
truncated frame. Cap each line at 32 MiB including LF and encoded decoder state at
64 KiB. Keep bounded observations and a diagnostic tail. Forward live text only
after commit. Conversation content stays in the session file.

Version zero means no decoder state. Reject either a version without bytes or
bytes without a version. Suspend on an unsupported saved version. For a
`control_cancel_request` the decoder emits `withdrawn` with the request ID.
Match it against that child's open questions. Save the ID in `box_events.question`
and the matching turn in `turn`. At commit remove only that question from
**Needs you**, even without a result. Rebuild the same view from committed events on
restart. A matching result or a driver leaving live status also closes the display.
An Interrupt request alone proves no withdrawal. No question can be answered here.

Keep individual events immutable. Store the router's decision to apply or refuse
each effect under the event key in the same commit. For malformed or
truncated output, a session change or another logically refused effect, end the
batch at the offending frame. Commit its reason and decoder state at that boundary
with the suspension on the child. Keep the old claim. Suspend
turn-dependent effects and sends from that frame onward, including the rest of the
same read. Never let a later result settle the old turn. Replay compares the decoded
facts and preserves the original refusal. A stale binding or storage failure instead
rolls back the transaction and requires reload.

Keep the first fault's exact range and reason per stream. After suspension,
group later malformed or truncated lines, rejected advertisements, resets and
session changes into one run on the child. Count each damaged frame once,
including a move with several observations. Record the first reason and the
range from its first byte through the last damaged frame. Good lines in between
do not add to the count or split the run. A separate flag remembers any grouped
session move or reset for the box-wide Attach and Resume check. Keep the other
frames' facts and decisions, including matched receipts. Commit the run with both
positions and the decoder state. Compare the last suspended batch's SHA-256
digest of committed stdout and decoded events on replay without counting again.

Allow 128 KiB of individual event rows per child starting at the first refused
stdout frame, or from the next batch if another stream suspended the child
first. For each row, charge the lengths of its fields and payload, two copies
of the box and instance keys and 256 bytes for fixed fields and index overhead.
Live text and grouped frames use none of this allowance. The decoder state
keeps its separate 64 KiB bound. SQLite page allocation and
the write-ahead log vary independently of these record sizes.

If the next frame would exceed the allowance, leave the whole frame
uncommitted, even when the frame itself caused suspension.
Keep that first fault's exact range in either case. On reaching the allowance
or refusing a frame for space, persist the stall. Stop reading and confirming
stdout across restarts, continue stderr and expose Stop and explicit discard.
A capped child stays on the stalled list. The cap alone leaves admission open
for healthy agents in the same box. Unread bytes can still fill the shared box
journal. Other boxes keep working.

For a gap, regressing end, oversized line or unusable state, record a fault at the
last safe position without advancing it. Keep the affected range and reason even
when the far end is unknown. This slice never guesses where to restart parsing.
Continue safe streams. Show any unresolved turn as unknown.

Bound incomplete lines across the hub to 256 MiB. Reserve one full line's space
for a reader to make progress. Rotate fairly across boxes, evicting unconfirmed
suffixes and rereading from committed positions if needed. Yield on reaching the
available end. When the [box journal](boxes.md#output-and-changes) fills, first
drain and confirm all safe prefixes. If only incomplete data remains, more
reads cannot produce the missing byte. Expose the stalled child even during
recovery. With a verified binding allow Stop, close, signal and explicit discard
while ordinary admission stays closed. No new interrupt write during recovery.

Save the child's exit independently of the streams. A stream's EOF flag means a
successful `Read` with offset and consumed both equal to its committed final
position returned EOF. Retry lost confirmations even at an idle end. For a started
child on a current instance, both release paths require **known exit and settled
inputs**. A settled unknown write remains unknown.

- With both EOF confirmations and no loss, end the driver and mark forget pending
  together. Trailing output can still settle a turn after the exit was observed.
- Faulted output needs no user once the process is gone and both streams have ended: release it as discarded, and log
  the fault (api.md says what of its line). Output still open 10 s after the process is gone is read as far as it can
  be, and released so. What a command left behind writes later isn't the agent's; it gets a broken pipe.
- **Output is saved before it's given up.** Before such a release, what the box holds past each saved position is
  written to files in the hub's state folder and synced:
  `lost-output/<box>-<instance>-<process>-<stream>-<offset>`, each a piece of at most 16 MiB named by where it begins
  in the stream. Of each stream the first piece and the last two are kept, and the middle is dropped. All the files
  together take at most 4 GiB; the hub deletes none but those middles. The loss record's reason names the files and
  the bytes that aren't in them.
- **Others never wait for it.** At the 4 GiB, or when saving fails while the journal is full, bytes are dropped, and
  the log and the record say which. While the journal has room, an agent whose output can't be written isn't
  released, the log says so once, and each later pass tries again; but not one that lost some that way since the box was last opened.
- **A stream that is followed no further doesn't fill the journal.** When the journal is full, what it holds of such a
  stream is saved the same way, and the box drops it.
- An unknown exit keeps its reservation until retirement even if the box accepts
  forget. End the driver only after forget completes, when there was a loss.

On restart enumerate boxes independently. Verify the instance, reconcile pending
starts and writes and drain concurrently. Restore startup, barriers, turns and
holds. Reconfirm both committed positions. Catch up to a complete watch taken when
the last pass began, including rereading any unconfirmed suffix. A failed or cancelled recovery never
opens admission. Require the same client and instance, verified bindings, no
pending start or write and durable catch-up. Then issue a missing first
initialization only to the same eligible child with no such request.
Never adopt unknown children. A corrupt record or stalled recovery in one box
cannot prevent another box from reopening.

Answer attribution and multi-harness login refresh need separate records changes.
Here a reset that is no `/clear` suspends the job, questions are display
only and the router never starts a login refresh. The session picker for Attach
and controls for changing mode and model also wait.

### Implementation order

Estimates in production lines, happy path / budget, include SQL and build rules.
The records changes total 300 / 900 and the router and integration changes
1,040 / 3,120. Adapter work is separate. If the first slice needs to shrink,
defer caching incomplete lines between visits to a child. Use bounded scratch
space, yield at the available end and reread from the committed prefix on new
bytes or EOF. Keep fair scheduling and the full-journal test either way.

- **4b.1** saves start choices and compares original intent (80 / 240).
  **4b.2** adds request identity, order, line metadata, local controls and retry
  checks (95 / 285). **4c** adds the Resume references, makes Create and Attach
  insert only and conditions replacement on both references (65 / 195).
  **4d** adds startup, event decisions, matches and stream ranges (60 / 180).
  Each owns its schema golden and populated rollback check.
- **6a** serialises starts, applies lookup's `addressable` rule at save and
  settles lost replies (95 / 285). **6b** runs the holder check and prepares
  Create, Attach and Resume, including the same-box reset guard (50 / 150).
- **7a** owns input slots, query, settlement and helper cleanup (90 / 270).
  **7b** orders holds, allocates initialization, checks readiness on settlement
  and rechecks prompt eligibility (85 / 255). **7c** owns Interrupt intent,
  the stop barrier and close recovery (70 / 210).
- **8a.1** reads both streams and confirms committed prefixes (80 / 240).
  **8a.2** bounds memory, shares reads fairly, rereads evicted suffixes and
  tests a full journal (60 / 180). **8b** commits decoder state, observations,
  withdrawals, readiness, receipts and suspension (90 / 270). Test refused
  updates for a stale turn, non-live driver, helper and session conflict. Keep
  draining safe output. **8c** records exit, loss, forget and release (75 / 225).
- **9a** isolates each box's errors, reloads and rechecks stale records and
  reconciles pending operations (100 / 300). On a failed dial walk the private
  socket path again. If device or inode changed, detach, join and replace the
  router. Verify the instance before resuming. A new socket alone proves no
  retirement. **9b** recovers startup, checks admission, retires instances and
  lists old holds separately from runnable work (85 / 255).
- **13a** wires startup, preflight and shutdown (90 / 270). Explain a symlink
  anywhere in the runtime path. Test ownership and mount boundaries where
  available. **13b** exposes Resume, obsolete holds, question withdrawals and
  per-box recovery errors (70 / 210). Explain that an unknown start might still
  run and keeps its session and agent reserved. Update the recovery rules in
  [the user experience](ux.md) for verified cleanup during a stall.

Across **6a–9b** register every box client call through the router's `begin`,
including recovery calls. Never call the manager inside a store transaction.
Test that detach prevents new registrations and that the pin stays open until
the last worker joins.

**Part 12** keeps its separate lifecycle scope. Detach on recorded stop or
relaunch. Serialise launch attempts and reload and recheck stale errors. Test
that neither a late failure nor an old handshake can settle a newer attempt at
the same revision.
