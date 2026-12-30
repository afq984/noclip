import { time } from "./presentation.ts";
import { html, nothing } from "lit";
import { driverNote } from "../shared/box-status.ts";
import type { Agent } from "../shared/protocol.ts";
import { homeRelative, newAgent, newDraft } from "./agent-start.ts";
import { messagesWait } from "./agent-stop.ts";
import { beforeSendResumes, boxOf } from "./boxes.ts";
import { reportOf } from "./harness.ts";
import { startTakesFiles } from "./box-files.ts";
import { copiesLogins, neverCopied } from "./box-login.ts";
import type { HubStore } from "./model.ts";
import { canStartAgents } from "./new-agent.ts";
import { stepIcon } from "./icons.ts";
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
  if (d.cutOff) return cutOff(model, a, d);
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

function cutOff(model: HubStore, a: Agent, d: NonNullable<Agent["driver"]>) {
  const ended = d.state === "failed" || d.state === "stopped";
  const early = d.state === "failed";
  const head = !ended
    ? "noclip is stopping this agent"
    : early
      ? "Stopped by noclip before it was ready"
      : "Stopped by noclip";
  const why =
    d.cutOff === "protocol"
      ? "it couldn't read the agent's output"
      : d.cutOff === "limit"
        ? "it fell too far behind the agent's output"
        : "";
  const line = d.cutOff === "protocol" ? d.badLine : undefined;
  const next = d.checkingResume
    ? "Checking if it can be resumed…"
    : d.missingRecord
      ? "Its own record of this conversation is gone, so it can't go on from here."
      : !d.resume || beforeSendResumes(model)
        ? ""
        : "A message starts it again in this conversation.";
  return html`<section class="start-failed turn-failed" data-testid="cut-off">
    <p class="start-failed-head">${head}${why ? ": " + why : ""}.</p>
    ${
      ended
        ? html`<p>
              ${early ? "A running command may have been cut off." : "Some of its work may be done, and a running command may have been cut off. The last of what it wrote may be missing."}
            </p>
            ${next ? html`<p>${next}</p>` : nothing}`
        : nothing
    }
    ${
      line
        ? html`<details>
            <summary class="btn btn-quiet">
              <span class="closed">Show the line</span
              ><span class="opened">Hide the line</span>
            </summary>
            <p>
              ${line.kind === "invalid" ? "This isn't valid JSON. It begins:" : line.kind === "oversized" ? "This line is too long: at least " + Math.floor(line.bytes / 1000000) + " MB. It begins:" : "This doesn't fit what came before. It begins:"}
            </p>
            <pre>
${line.prefix.replace(/[\x00-\x1f\x7f-\x9f\u202a-\u202e\u2066-\u2069]/gu, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"))}${line.more ? "…" : ""}</pre>
          </details>`
        : nothing
    }
    ${ended && !d.resume && !d.checkingResume && canStartAgents(model) ? html`<button type="button" class="btn btn-quiet" data-once @click=${() => startAgain(model, a)}>Start again…</button>` : nothing}
  </section>`;
}

export function closedQuestions(m: HubStore) {
  return m.agent?.driver?.closedQuestions?.map(
    (q) =>
      html`<div class="plan-row" data-testid="closed-question">
        <div class="step step--said">
          ${stepIcon(q.kind === "plan" ? "plan" : "question")}<span class="tool"
            >${q.kind === "ask" ? "Question" : q.kind === "plan" ? "Plan" : "Asked for something"}</span
          >
        </div>
        <div class="refused">
          ${q.parts.map(
            (part) =>
              html`<p class="as-written">${part.question}</p>
                ${
                  part.options?.length
                    ? html`<ul>
                        ${part.options.map((o) => html`<li>${o.label}${o.description ? html`<span class="muted"> · ${o.description}</span>` : nothing}</li>`)}
                      </ul>`
                    : nothing
                }`,
          )}
          <p class="muted">Not answered: the agent was stopped.</p>
        </div>
      </div>`,
  );
}

/** The hub reports the last turn's rejection, even after reconnecting. */
export function loginNotice(model: HubStore) {
  const a = model.agent;
  if (
    !a?.loginRejectedAt ||
    a.status === "working" ||
    a.status === "blocked" ||
    a.questions?.length ||
    messagesWait(model, a)
  )
    return nothing;
  const box = boxOf(model, a);
  if (!box || box.kind === "host") return nothing;
  const name = reportOf(model, a.kind)?.name ?? a.harnessName;
  const copied = box.loginCopied?.[a.kind ?? ""];
  // A login copied since: the next message shows whether it is taken. An agent that keeps the one it
  // began with has to be stopped first.
  if (copied && copied > a.loginRejectedAt)
    return html`<p class="system-note" data-testid="login-copied" role="status">
      ${name} login copied at ${time(copied)}.
      ${reportOf(model, a.kind)?.rereadsLogin ? "Send your message again." : a.driver?.state === "stopped" ? "Send a message." : "Stop the agent and send a message."}
    </p>`;
  return html`<section
    class="start-failed turn-failed"
    data-testid="login-rejected"
    role="status"
  >
    <p class="start-failed-head">
      Box ${box.label}'s ${name ? name + " " : ""}login was rejected.
    </p>
    ${
      // Of another account, for one: a running agent may keep to the one it began with.
      copied
        ? html`<p>If you just copied it, stop the agent and send a message.</p>`
        : nothing
    }
    ${
      a.kind && copiesLogins(model, box) && box.harnesses.includes(a.kind)
        ? html`<button
            type="button"
            class="btn btn-quiet"
            @click=${(event: Event) =>
              event.currentTarget!.dispatchEvent(
                new CustomEvent("box-sheet", {
                  detail: { box: box.box, copy: a.kind },
                  bubbles: true,
                }),
              )}
          >
            ${neverCopied(model, box, a.kind) ? "Copy login…" : "Copy login again…"}
          </button>`
        : nothing
    }
  </section>`;
}
