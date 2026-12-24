import type { Agent } from "../shared/protocol.ts";
import { takesAgents } from "./agent-start.ts";
import { boxOf, boxOffer } from "./boxes.ts";
import type { HubStore } from "./model.ts";

/** Live chat's line, as chat-controls.ts words it. */
export type ChatLine = { word: string; text: string; attention: boolean };

/**
 * The turn Stop is for, where it takes Send's place: a live agent's open turn, with nothing typed
 * and nothing holding the composer. A suspended or stopping agent keeps its turn, but takes no
 * Interrupt (api.md §2.9).
 */
export function turnToStop(model: HubStore, a: Agent, held: string) {
  return takesStop(a, held) &&
    !model.draft.trim() &&
    !model.boxFiles.of(model.draftKey).length
    ? a.turn
    : undefined;
}
/** The same, whatever is typed: the user can get at Stop. */
export const takesStop = (a: Agent, held: string) =>
  !!a.box &&
  !!a.turn &&
  a.driver?.state === "live" &&
  !a.driver.reason &&
  !held;

/**
 * The one line under the composer's field, and its button if it has one. Several can be true at
 * once; the first of these is shown:
 *
 * 1. The hub refused what was just sent: its sentence, as an alert. "Stop agent" under way, or
 *    why it was refused, comes next.
 * 2. Stop: "Stopping…", or why it failed (`stop`). Where Stop stands (`turn`, from turnToStop) and
 *    has nothing to say, there is no line at all: it never meets 3 or 4.
 * 3. **Resume**, for an ended box or host agent the hub offers it for, where the box takes work (so
 *    never while the agent is stopping). Beside it: what became of the last tap, or else `hint`.
 *    A refusal of the hub's stands above the field instead (`above`).
 * 4. **Start box…**, for an agent whose box is stopped and can be started. Beside it: `hint`.
 * 5. Live chat's line.
 * 6. `hint`: why nothing can be sent (`held`, in the order boxHold has), or how Send will go.
 *    Where what's typed waits behind a plan or the like (`waitStop`), Stop is beside it.
 */
export function composerLine(
  model: HubStore,
  a: Agent,
  {
    hint,
    held,
    turn,
    stop,
    waitStop,
    whole,
    chat,
  }: {
    hint: string;
    held: string;
    turn?: string | undefined;
    stop?: string | undefined;
    waitStop?: string | undefined;
    /** The hint is a sentence that mustn't be cut. */
    whole?: boolean;
    chat?: ChatLine;
  },
) {
  if (model.sendNote) return { show: "refused", text: model.sendNote } as const;
  // Ending the whole agent goes before anything of its turns.
  const ending = model.agentStops.of(a);
  const state = a.driver?.state;
  if (ending?.trouble && state !== "stopping" && state !== "stopped")
    return { show: "refused", text: ending.trouble.text } as const;
  if (model.agentStops.underWay(a))
    return { show: "hint", text: "Stopping…", whole: true } as const;
  if (stop) return { show: "hint", text: stop, whole: true } as const;
  // How Send will go is no news while the button is Stop.
  if (turn) return;
  const box = boxOf(model, a);
  if (a.driver?.resume && takesAgents(model, box)) {
    const resume = model.boxResumes.of(a);
    const trouble = resume?.trouble;
    // A refusal is long: it stands above the field, and the line keeps to what's short. "Resume
    // anyway" has nothing to say beside it.
    if (trouble?.code)
      return {
        show: "resume",
        text: trouble.code === "scan_incomplete" ? "" : hint,
        above: trouble.text,
        resume,
      } as const;
    return { show: "resume", text: trouble?.text ?? hint, resume } as const;
  }
  // The host starts itself; a box is the user's to start, in its sheet.
  const off = !!model.boxSupport?.off;
  const offer =
    box && !model.boxAsks.stopped(box) ? boxOffer(box, off)?.button : undefined;
  if (box && box.kind !== "host" && offer === "Start")
    return { show: "start-box", text: hint, box: box.box } as const;
  // A box or the host that's stuck is stopped from here too, in the same sheet. One that still
  // takes messages keeps the line for how Send will go.
  if (box && offer === "Stop…" && !takesAgents(model, box)) {
    const stopping = model.online && model.boxAsks.pending(box) === "stop";
    const text = stopping ? "Stopping…" : model.boxAsks.failure(box) || held;
    const host = box.kind === "host";
    return { show: "stop-box", text, box: box.box, host, stopping } as const;
  }
  if (chat) return { show: "chat", chat } as const;
  if (waitStop && hint) return { show: "wait", text: hint } as const;
  if (hint)
    return { show: "hint", text: hint, whole: !!held || !!whole } as const;
  return;
}
