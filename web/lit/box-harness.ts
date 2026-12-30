import { boxReason } from "../shared/box-status.ts";
import type { Box } from "../shared/protocol.ts";
import { harnessName } from "./box-login.ts";
import { reports } from "./harness.ts";
import type { HubStore } from "./model.ts";

/** The hub gives a box more harnesses, and this box can have them. */
export const takesHarnesses = (model: HubStore, box: Box) =>
  !!model.boxSupport?.addHarness &&
  !model.boxSupport.off &&
  !box.kind &&
  !box.deletion &&
  box.phase !== "creating" &&
  box.phase !== "deleting" &&
  boxReason(box) !== "closed";

/** The harnesses this box hasn't: `next` are to come with its next start, the others could be
 * added. */
export function harnessesToAdd(model: HubStore, box: Box) {
  if (!takesHarnesses(model, box)) return [];
  const next = box.addedHarnesses ?? [];
  const others = reports(model)
    .filter((h) => h.places?.includes("box"))
    .map((h) => h.kind)
    .filter((kind) => !box.harnesses.includes(kind) && !next.includes(kind));
  return [...next, ...others].map((kind) => ({
    kind,
    name: harnessName(model, kind),
    next: next.includes(kind),
  }));
}
