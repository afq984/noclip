import type { Agent, BoxHarness } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";

/** What a hub from before `places` leaves unsaid of a harness it can start: its agents start
 * wherever a box lists it, with a model to name, and take messages during a turn. */
const unsaid = {
  places: ["host", "box"],
  models: true,
  midTurn: true,
} satisfies Partial<BoxHarness>;

/** What the hub reports that noclip can do with each harness's agents (api.md). What isn't there
 * isn't offered: the app goes by this, and by no harness's name. */
export const reports = (model: HubStore): BoxHarness[] =>
  (model.boxSupport?.harnesses ?? []).map((h) =>
    h.agents && !h.places ? { ...h, ...unsaid } : h,
  );

export const reportOf = (model: HubStore, kind: string | undefined) =>
  reports(model).find((h) => h.kind === kind);

/** Whether a message to this box agent goes in between two steps of its turn, or after it. */
export const goesInMidTurn = (model: HubStore, a: Agent | undefined) =>
  !!reportOf(model, a?.kind)?.midTurn;
