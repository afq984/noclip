import type { EventID, Page, TranscriptEvent } from "../shared/protocol.ts";
import type { BoxMessage } from "./box-send.ts";
import { compareEventIDs, type HubStore } from "./model.ts";

/** Whether the conversation shows the user's message itself, or one has, so that the app's copy
 * goes. */
export const shows = (
  model: HubStore,
  events: TranscriptEvent[],
  m: BoxMessage,
) =>
  model.boxSends.wasShown(m) ||
  (!!m.state?.promptUid && events.some((e) => e.uid === m.state!.promptUid));

/** Whether it was answered in a conversation that a /clear has ended since: the new one doesn't
 * have it, and it isn't to come back below that. One still waiting is not answered. */
export const clearedAway = (page: Page | undefined, { state: s }: BoxMessage) =>
  s?.state === "done" &&
  s.outcome === "delivered" &&
  s.at < (page?.cleared?.at ?? 0);

/** Whether the agent may have been given it. */
const maybeIn = ({ state: s }: BoxMessage) =>
  s?.state === "sending" ||
  (s?.state === "done" &&
    ["delivered", "unknown", "unconfirmed"].includes(s.outcome));

/** The rows of the conversation on screen that may be a message whose copy the app still shows
 * below them, as the hub doesn't know yet who sent them: the first that came after each. Such a
 * row is one line until it's opened. When the copy goes, it's like any other. */
export function copied(model: HubStore): Set<EventID> {
  const rows = new Set<EventID>();
  const events = model.page?.events ?? [];
  for (const m of model.boxSends.of(model.agent)) {
    const { after } = m;
    if (
      !after ||
      !maybeIn(m) ||
      shows(model, events, m) ||
      clearedAway(model.page, m)
    )
      continue;
    const row = events.find(
      (e) =>
        e.kind === "user" &&
        e.from &&
        !e.from.agent &&
        !e.from.mixed &&
        !rows.has(e.id) &&
        compareEventIDs(e.id, after) > 0,
    );
    if (row) rows.add(row.id);
  }
  return rows;
}
