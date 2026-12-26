import { html, nothing } from "lit";
import { driverNote } from "../shared/box-status.ts";
import type { Agent } from "../shared/protocol.ts";
import { homeRelative, newAgent } from "./agent-start.ts";
import { startTakesFiles } from "./box-files.ts";
import type { HubStore } from "./model.ts";
import { canStartAgents } from "./new-agent.ts";
import { stoppedUnready } from "./driver-word.ts";

/** New agent with the failed one's place, and the words this device sent it. */
function startAgain(model: HubStore, a: Agent) {
  const sent = model.boxSends.of(a);
  const text = sent
    .map((m) => m.text)
    .filter(Boolean)
    .join("\n");
  model.agentStart.choose(model, {
    place: { box: a.box!.box, folder: homeRelative(a.cwd ?? "") },
    harness: a.kind,
  });
  model.navigate(newAgent);
  // Its × leads back to this conversation.
  history.replaceState({ ...history.state, over: true }, "", location.href);
  // Not over a start that is on its way. What was already written there stays.
  if (model.agentStart.waiting) return;
  // A pick made for words already there stays. Else the failed one's comes with its words.
  const uses = model.agentStart.usedBy(a.box!.box, a.term);
  const picked = a.kind ? model.agentStart.picked(a.kind)?.model : undefined;
  if (uses && !(model.draft.trim() && picked))
    model.agentStart.use(model, uses);
  if (text && !model.draft.includes(text))
    model.setDraft([model.draft, text].filter(Boolean).join("\n"));
  // The files come too: the uploads stay when a start fails. Where the start takes none, it says
  // that theirs have to be attached again.
  const files = sent.flatMap((m) => m.files ?? []);
  const takes = startTakesFiles(model);
  if (takes) model.boxFiles.putBack(model, newAgent, files);
  model.agentStart.leaveBehind(takes ? 0 : files.length);
}

/**
 * What stands at the end of a box or host agent's conversation about how its driver ended
 * (tasks/first-day-ux-2.md, choice 5).
 */
export function boxEnd(model: HubStore) {
  const a = model.agent,
    d = a?.box ? a.driver : undefined;
  if (!a || !d) return nothing;
  if (
    d.state === "stopped" &&
    (d.reason === "output_lost" || d.reason === "session_moved")
  )
    return html`<p class="system-note">${driverNote(d)}</p>`;
  if (d.state !== "failed") return nothing;
  const unready = stoppedUnready(a);
  // The harness wrote `error`: it's shown as text, and decides nothing.
  return html`<section class="start-failed" data-testid="start-failed">
    ${
      unready
        ? html`<p class="system-note">Stopped before it was ready.</p>`
        : html`<p class="start-failed-head">
              ${a.harnessName ?? "The agent"} didn't
              start${d.error ? "" : " and gave no reason."}
            </p>
            ${d.error ? html`<pre>${d.error}</pre>` : nothing}`
    }
    ${
      // One that was ready once is resumed, not started again.
      !d.resume && canStartAgents(model)
        ? html`<button
            type="button"
            class="btn btn-quiet"
            data-once
            @click=${() => startAgain(model, a)}
          >
            Start again…
          </button>`
        : nothing
    }
  </section>`;
}
