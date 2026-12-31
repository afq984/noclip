import "./comment-list.ts";
import { marked } from "./icons.ts";
import { boxMachine } from "../shared/box-address.ts";
import "./attachments.ts";
import { carryOpen, saidByUser } from "./own-fold.ts";
import { copyFailure } from "./box-files.ts";
import { html, nothing } from "lit";
import { boxDropped, boxRecoveryText } from "../shared/recovery.ts";
import type { Agent, TranscriptEvent } from "../shared/protocol.ts";
import { runOver, type BoxMessage } from "./box-send.ts";
import { clearedAway, shows } from "./box-copies.ts";
import { boxHold, talksTo } from "./boxes.ts";
import { heldFor } from "./catch-up.ts";
import { clears } from "./clear.ts";
import { endedAsking } from "./driver-word.ts";
import { commandOf, commandRefused } from "./commands.ts";
import { goesInMidTurn, reportOf } from "./harness.ts";
import type { HubStore } from "./model.ts";
import { time } from "./presentation.ts";

const twice = "Sending it again could deliver it twice.";

/** What to say of a message that needs the user: nothing while it's on its way. `risky` asks
 * before it goes again. A `fault` is something that went wrong, and is said in red: not so where
 * the agent merely ended or was stopped. */
type Trouble = { why: string; risky?: boolean; fault?: boolean };

export function trouble(
  model: HubStore,
  m: BoxMessage,
  events = model.page?.events ?? [],
): Trouble | undefined {
  if (m.notResumed) return { why: m.notResumed.text, fault: true };
  if (m.elsewhere)
    return m.posted
      ? {
          why: `May not have arrived: this device was paired again. ${twice}`,
          risky: true,
          fault: true,
        }
      : { why: "Not sent: this device was paired again." };
  if (m.rejected === "not_supported")
    return {
      why: "Not sent: this hub can't send to agents in boxes yet.",
      fault: true,
    };
  // The app's own refusal (box-send.ts). One posted before may have arrived.
  if (m.rejected === "no_changes")
    return m.posted && !m.unsaved
      ? {
          why: `May not have arrived: this hub can't take comments on changes. ${twice}`,
          risky: true,
          fault: true,
        }
      : {
          why: "Not sent: this hub can't take comments on changes.",
          fault: true,
        };
  if (m.rejected) return { why: `Not sent (${m.rejected}).`, fault: true };
  // Said elsewhere of a message's text, which isn't what was too much.
  if (m.files && m.state?.state === "done" && m.state.reason === "too_large")
    return { why: "Not sent: too much for one message.", fault: true };
  const s = m.state;
  if (!s) return;
  const failure = copyFailure(
    s.state === "done" ? s.reason : undefined,
    model.boxes.find((b) => b.box === m.box)?.label ?? m.box,
    "Not sent",
  );
  if (failure) return { why: failure, fault: true };
  const refused = commandRefused(
    s.state === "done" ? s.reason : undefined,
    m.text,
    model.agent?.harnessName ?? "the agent",
  );
  if (refused) return { why: refused, fault: true };
  // The line stands under the message itself, so that it's kept needs no saying.
  const why = boxRecoveryText(s).replace(/ Your text is kept\.$/, "");
  // After the user's own Stop there's no reason to give: they know it.
  const own = !!m.ownStop;
  if (boxDropped(s)) return own ? { why: "Not sent" } : { why, fault: true };
  if (s.state !== "done") return;
  // Kept only until the conversation shows it.
  if (s.receipt?.includes("started")) return;
  if (s.outcome !== "delivered") {
    const risky = s.outcome === "unknown" || s.outcome === "unconfirmed";
    const ended =
      s.outcome === "cancelled" ||
      s.reason === "agent_gone" ||
      s.reason === "run_changed";
    return own && ended ? { why: "Not sent" } : { why, risky, fault: !ended };
  }
  // Stop can reach us before the started receipt for a message already on screen.
  return runOver(model.agent, m) &&
    !shows(model, events, m) &&
    !clearedAway(model.page, m)
    ? {
        why: `The agent's run ended before it started on this, so it may not have worked on it. ${twice}`,
        risky: true,
      }
    : undefined;
}

/** How a message waits for its turn. Where each gets a turn of its own, the first of those that
 * wait says when that is, and how to have it go at once. */
export function waiting(model: HubStore, a: Agent | undefined, rid: string) {
  if (a && endedAsking(a))
    return "Waiting · goes in once the question is answered";
  const sends = model.boxSends;
  if (reportOf(model, a?.kind)?.midTurn)
    return goesInMidTurn(model, a) && !sends.aloneWaits(model, a, rid)
      ? "Waiting · goes in at a safe point"
      : "Waiting · goes in after this turn";
  const first = model.boxSends.of(a).find((m) => m.state?.state === "queued");
  return first && first.rid !== rid
    ? "Waiting"
    : "Waiting · goes in after this turn, or when you press Stop";
}

function progress(model: HubStore, m: BoxMessage) {
  const s = m.state;
  if (!s)
    return m.first || model.boxSends.sendingNow(model, m)
      ? m.files && model.boxes.find((b) => b.box === m.box)?.kind !== "host"
        ? "Waiting"
        : "Sending…"
      : "◷ Held on this device";
  if (s.state === "queued") {
    if (model.agent && !talksTo(model.agent))
      return "◷ Waiting · goes out after an update";
    const held = model.agent && heldFor(model.agent);
    if (held) return held;
    const a = model.agent;
    const state = a?.driver?.state;
    // Or the list doesn't have the run yet that the hub holds it for.
    if (
      state === "starting" ||
      state === "initializing" ||
      (a?.driver?.resume && (m.resumes || a.driver.run !== m.run))
    )
      return "◷ Goes in when the agent is ready";
    const command = commandOf(m.text, model.commands.taken(model, a));
    // With no turn open there's nothing to wait for: it's on its way.
    if (
      state === "live" &&
      !a!.turn &&
      a!.status !== "working" &&
      !endedAsking(a!)
    )
      return "Sending…";
    if (clears(m.text) && command && !command.own) return `◷ ${clearsAfter}`;
    return `◷ ${waiting(model, a, m.rid)}`;
  }
  if (s.state !== "done")
    return model.boxSends.unconfirmed(m) ? "Not confirmed yet" : "Sending…";
  // An acknowledged message can still be dropped on Stop.
  if (s.receipt?.includes("started"))
    return `✓ Taken by the agent ${time(s.at)}`;
  // The harness holds it, for a turn that runs: it goes in where one that the hub holds would.
  const a = model.agent;
  // Of a harness that takes none during a turn nothing is claimed.
  if (!(
    a?.turn &&
    a.driver?.state === "live" &&
    reportOf(model, a.kind)?.midTurn
  ))
    return "◷ Waiting";
  const command = commandOf(m.text, model.commands.taken(model, a));
  if (clears(m.text) && command && !command.own) return `◷ ${clearsAfter}`;
  // A command that gets a turn of its own isn't taken up during another.
  return command?.alone
    ? "◷ Waiting · goes in after this turn"
    : `◷ ${waiting(model, a, m.rid)}`;
}

const clearsAfter = "Waiting · clears after this turn";

/** The user's messages to the box agent on screen that its conversation doesn't show yet, or
 * that need a word. Only this device's own: nobody else's ever stands here. */
export function boxPending(
  model: HubStore,
  m: BoxMessage,
  events: TranscriptEvent[],
) {
  const wrong = trouble(model, m, events);
  const echo = m.state?.promptUid,
    message = `send:${m.rid}`;
  if (echo) carryOpen(model, message, (e) => e.uid === echo);
  // The conversation can show it before the agent says it has started on it.
  if (!wrong && (shows(model, events, m) || clearedAway(model.page, m)))
    return nothing;
  const sends = model.boxSends;
  const a = model.agent!;
  // As it will look once it's in, so that nothing jumps.
  const said = html`<div class="msg-user pending">
    ${saidByUser(model, m.text, message)}${
      m.comments
        ? html`<hub-sent-comments
            .model=${model}
            .comments=${m.comments}
            .machine=${boxMachine(m.box)}
          ></hub-sent-comments>`
        : nothing
    }${
      m.files
        ? html`<hub-sent-files
            waiting
            .model=${model}
            .files=${m.files}
            .at=${m.createdAt}
            .online=${model.online}
          ></hub-sent-files>`
        : nothing
    }
  </div>`;
  // A start that failed is said below, with the way on (box-end.ts): the message only stands.
  if (a.driver?.state === "failed" && !a.driver.resume)
    return html`<article
      class="pending-message"
      data-testid="pending-message"
      data-rid=${m.rid}
    >
      ${said}
    </article>`;
  const cancel = sends.cancellable(model, m);
  return html`<article
    class="pending-message"
    data-testid="pending-message"
    data-rid=${m.rid}
  >
    ${said}
    ${
      wrong
        ? html`<div
            data-testid="send-refusal"
            class=${`msg-meta not-sent ${wrong.fault ? "not-sent--fault" : ""}`}
            role=${wrong.fault ? "alert" : "status"}
          >
            <span>${wrong.why}</span>
            <span aria-hidden="true">·</span>
            ${
              // Not while the agent can't take a message: it comes back when it can.
              boxHold(model, a)
                ? nothing
                : html`<button
                      class="text-button not-sent__again"
                      data-testid="send-again"
                      data-once
                      ?disabled=${!model.online}
                      @click=${() => {
                        if (
                          !wrong.risky ||
                          (window.confirm(
                            "It may already be there. Send again?",
                          ) &&
                            trouble(model, m))
                        )
                          void sends.again(model, m, m.notResumed?.anyway);
                      }}
                    >
                      ${m.notResumed?.anyway ? "Send anyway" : "Send again"}
                    </button>
                    <span aria-hidden="true">·</span>`
            }
            <button
              class="text-button"
              data-once
              @click=${() => sends.edit(model, m)}
            >
              Edit
            </button>
            <span aria-hidden="true">·</span>
            <button
              class="text-button"
              data-once
              @click=${() => sends.dismiss(model, m)}
            >
              Dismiss
            </button>
          </div>`
        : html`<div class="msg-meta">
            ${marked(progress(model, m))}
            ${
              cancel
                ? html`<button
                    class="btn btn-quiet"
                    data-once
                    ?disabled=${cancel === "wait"}
                    @click=${() => sends.takeBack(model, m)}
                  >
                    Cancel
                  </button>`
                : nothing
            }
          </div>`
    }
  </article>`;
}
