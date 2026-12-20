# Boxes in the hub

> **Draft.** The hub keeps the records needed to reconnect to a [box](boxes.md) without
> repeating a start, losing a question or sending a prompt twice.

## What the hub keeps

Each box has a permanent ID, settings revisions and a record of each instance. The hub
installs the versioned box program before atomically publishing the settings that name
it. Those settings include the hub's effective state folder and other paths to protect.

Before requesting a start, the hub freezes the desired settings revision for that
launch. Later edits apply to the next launch. A replacement found on the same unit
keeps the frozen revision until the unit stops. The hub retains past revisions and
retired instance IDs until the user deletes the box.

Within an instance the hub records the ID, intended job and outcome of each start. For
each child it keeps input IDs and outcomes, separate stdout and stderr positions, and
the harness events needed for delivery or recovery. These include pending approvals and
stop reasons that the harness may omit from its own session record.

The session belongs to the harness in the box. The hub's session list is a cache.
Stopping a box preserves its home and records. Only the user can confirm deletion.
Walk from trusted directory descriptors without following links or crossing mounts.
Leave anything uncertain for the user. Delete the hub's records, including events,
with their box.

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

## Migration rule

The last good hub must be able to open the live store after rollback. Additive extensions
get their own markers. The box tables use `meta['box_schema']`, initially `1`, and leave
the base schema and `user_version` at 12. Advance the base version only when the last
good binary can read the new version. Restoring an older database could lose evidence
of requests already sent and events already acknowledged.
