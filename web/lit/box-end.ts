import { html, nothing } from "lit";
import { driverNote } from "../shared/box-status.ts";
import type { Agent } from "../shared/protocol.ts";
import { homeRelative, newAgent, newDraft } from "./agent-start.ts";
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
  const files = sent.flatMap((m) => m.files ?? []);
  model.navigate(newAgent);
  // Its × leads back to this conversation.
  history.replaceState({ ...history.state, over: true }, "", location.href);
  const start = model.agentStart;
  // It says where the failed one's message is, if this device has one.
  const said = !!(text || files.length);
  // A start on its way keeps the form as it was asked.
  if (start.waiting || start.saving) return start.keepDraft(said);
  // What the form holds already gets no other agent's words, files or choices. Its own are
  // those an earlier "Start again…" of this one put there.
  const theirs = new Set(files.map((f) => f.blob));
  const other =
    (!!model.draft.trim() && model.draft !== text) ||
    model.boxFiles.of(newDraft).some((f) => !f.blob || !theirs.has(f.blob));
  start.keepDraft(other && said);
  if (other) return;
  start.choose(model, {
    place: { box: a.box!.box, folder: homeRelative(a.cwd ?? "") },
    harness: a.kind,
  });
  // A pick made since for these words stays. Else the failed one's comes with them.
  const uses = start.usedBy(a.box!.box, a.term);
  const picked = a.kind ? start.picked(a.kind)?.model : undefined;
  if (uses && !(model.draft.trim() && picked)) start.use(model, uses);
  if (text) model.setDraft(text);
  // The files come too: the uploads stay when a start fails. Where the start takes none, it says
  // that theirs have to be attached again.
  const takes = startTakesFiles(model);
  if (takes) model.boxFiles.putBack(model, newDraft, files);
  start.saveDraft(model);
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
  // The harness wrote `error`, or `original` where there is one: it's shown as text, and decides
  // nothing.
  return html`<section class="start-failed" data-testid="start-failed">
    ${
      unready
        ? html`<p class="system-note">Stopped before it was ready.</p>`
        : html`<p class="start-failed-head">
              ${a.harnessName ?? "The agent"} didn't
              start${d.error ? "" : " and gave no reason."}
            </p>
            ${
              d.original
                ? html`<p>${d.error}</p>
                    <details>
                      <summary class="btn btn-quiet">
                        <span class="closed">Show original</span
                        ><span class="opened">Hide original</span>
                      </summary>
                      <pre>${d.original}</pre>
                    </details>`
                : d.error
                  ? html`<pre>${d.error}</pre>`
                  : nothing
            }`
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
