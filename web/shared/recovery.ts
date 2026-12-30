import type { BoxSendState, Reason } from "./protocol.ts";

export function recoveryText(s: BoxSendState): string {
  if (s.state !== "done") return "Sending…";
  const reasons: Record<Reason, string> = {
    box_unavailable: "the box isn’t taking new work.",
    turn_changed: "that turn already ended.",
    question_gone: "the question is gone.",
    old_box: "the box needs a restart to take files.",
    no_room: "there's no room in the box.",
    copy_failed: "the file couldn't be copied into the box.",
    copy_timeout: "copying the files took too long.",
    file_gone: "a file is no longer on the hub. Attach it again.",
    question_answered: "the question was already answered.",
    run_changed: "the agent was restarted since you wrote this.",
    not_written:
      "it never reached the agent. Send it again if you still want to.",
    takes_no_words: "that command takes no words.",
    skill_gone: "the agent no longer has that skill.",
    model_gone: "the agent didn't take the model you picked. Pick another.",
    agent_gone: "the agent ended.",
    status_unknown: "the agent’s status is unknown.",
    agent_starting: "the agent is still starting.",
    agent_suspended: "noclip lost track of this agent. Stop it first.",
    queue_full: "the agent’s queue is full. Wait for a turn to finish.",
    too_large: "the message is too long. The limit is 16 KB.",
    not_supported: "this agent can’t take it.",
    held_too_long: "the held message expired. Review it and send again.",
    queued_too_long: "the queued message expired. Review it and send again.",
  };
  if (s.reason) return `Not sent: ${reasons[s.reason]}`;
  return s.outcome === "cancelled"
    ? "Not sent: cancelled."
    : s.outcome === "expired"
      ? "Not sent: the message expired."
      : "Not sent: delivery could not be completed.";
}

/** The agent took the message and let it go before starting on it. */
export const boxDropped = ({ receipt = [] }: BoxSendState) =>
  !receipt.includes("started") &&
  /cancelled|refused|discarded/.test(receipt.join());

/**
 * What the app says about a box message that wasn't delivered, or was dropped. A box has no
 * screen to check, and noclip can't look for the prompt later.
 */
export function boxRecoveryText(s: BoxSendState): string {
  if (boxDropped(s))
    return "The agent dropped it before starting on it. Your text is kept.";
  if (s.state !== "done") return "Sending…";
  if (s.outcome === "delivered") return "";
  if (s.outcome === "unknown")
    return "Can’t tell whether it reached the agent. Sending it again could deliver it twice.";
  if (s.outcome === "unconfirmed")
    return "Sent, but the agent never confirmed it. Sending it again could deliver it twice.";
  if (s.outcome === "failed")
    return "Sent, and the agent refused it. Your text is kept.";
  const why = recoveryText(s);
  return s.outcome === "cancelled" ? why : `${why} Your text is kept.`;
}

/** Milliseconds before a message answered "not now" is posted again if nothing changes first. */
export const boxRetryMs = (tries: number) =>
  Math.min(60_000, 5_000 * 2 ** (tries - 1));

/** Why a box agent's conversation isn't open. Apart from readRecoveryText, whose codes
 * sends use too. The host is listed with the boxes, but its user never made one: it goes
 * by "Host", as in the list. */
export function boxReadText(code: string, host = false): string {
  const reasons: Record<string, string> = {
    box_unavailable: `${host ? "Host" : "The box"} can’t be read right now.`,
    box_failed: `The conversation couldn’t be read from ${host ? "Host" : "the box"}.`,
    queue_full: "Too many conversations are being read. Trying again.",
  };
  return reasons[code] ?? readRecoveryText(code);
}

/** Read failures have different recovery copy from sending/input failures. */
export function readRecoveryText(code: string): string {
  const reasons: Record<string, string> = {
    too_large: "This part of the conversation is too large to load.",
    not_found: "This part of the conversation could not be found.",
    rate_limited: "Too many requests. Wait a moment and try again.",
  };
  return reasons[code] ?? `Something went wrong (${code}).`;
}
