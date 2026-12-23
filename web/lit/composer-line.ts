import type { Agent } from "../shared/protocol.ts";
import { takesAgents } from "./agent-start.ts";
import { boxOf, boxOffer } from "./boxes.ts";
import type { HubStore } from "./model.ts";

/** Live chat's line, as chat-controls.ts words it. */
export type ChatLine = { word: string; text: string; attention: boolean };

/**
 * The one line under the composer's field, and its button if it has one. Several can be true at
 * once; the first of these is shown:
 *
 * 1. The hub refused what was just sent: its sentence, as an alert.
 * 2. **Resume**, for an ended box or host agent the hub offers it for, where the box takes work (so
 *    never while the agent is stopping). Beside it: what became of the last tap, or else `hint`.
 * 3. **Start box…**, for an agent whose box is stopped and can be started. Beside it: `hint`.
 * 4. Live chat's line.
 * 5. `hint`: why nothing can be sent (`held`, in the order boxHold has), or how Send will go.
 */
export function composerLine(
  model: HubStore,
  a: Agent,
  { hint, held, chat }: { hint: string; held: string; chat?: ChatLine },
) {
  if (model.sendNote) return { show: "refused", text: model.sendNote } as const;
  const box = boxOf(model, a);
  if (a.driver?.resume && takesAgents(model, box)) {
    const resume = model.boxResumes.of(a);
    const text = resume?.trouble?.text ?? hint;
    return { show: "resume", text, resume } as const;
  }
  // The host starts itself; a box is the user's to start, in its sheet.
  if (
    box &&
    box.kind !== "host" &&
    boxOffer(box, !!model.boxSupport?.off)?.button === "Start"
  )
    return { show: "start-box", text: hint, box: box.box } as const;
  if (chat) return { show: "chat", chat } as const;
  if (hint) return { show: "hint", text: hint, held: !!held } as const;
  return;
}
