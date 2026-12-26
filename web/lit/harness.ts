import type { Agent, BoxHarness } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

/** What the hub reports that noclip can do with the agents of a kind of harness (api.md). What
 * isn't there isn't offered: the app goes by this, and by no harness's name. */
export const reportOf = (
  model: HubStore,
  kind: string | undefined,
): BoxHarness | undefined =>
  model.boxSupport?.harnesses.find((h) => h.kind === kind);

/** Whether a message to this box agent goes in between two steps of its turn, or after it. */
export const goesInMidTurn = (model: HubStore, a: Agent | undefined) =>
  !!reportOf(model, a?.kind)?.midTurn;
