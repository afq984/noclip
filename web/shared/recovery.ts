import type { BoxSendState, Reason, SendState } from "./protocol.ts";

export function canSendAgain(s: SendState | undefined): boolean {
  return (
    s?.state === "done" &&
    (s.outcome === "unconfirmed" ||
      (s.outcome === "unknown" && s.verification === "not_found"))
  );
}
export function checkingDelivery(s: SendState | undefined): boolean {
  return (
    s?.state === "done" &&
    s.outcome === "unknown" &&
    (s.verification === undefined || s.verification === "pending")
  );
}
export function recoveryText(s: SendState): string {
  if (s.state !== "done") return "Sending…";
  if (s.outcome === "unknown") {
    if (s.kind === "ask")
      return "Can't tell if your answer counted. Check the screen.";
    if (s.kind && s.kind !== "text")
      return "No proof the input went. Check the screen before acting again.";
    if (checkingDelivery(s))
      return "No proof it went. Checking delivery; send again is disabled.";
    if (s.verification === "not_found")
      return "No matching prompt found. It may already be typed. Check the screen before sending again.";
    return "No proof it went. Delivery verification could not finish; send again stays disabled. Check the screen and check delivery again.";
  }
  if (s.reason?.startsWith("answer_")) {
    const explanation = {
      answer_field_busy:
        "the field changed or its full value could not be shown",
      answer_not_focused: "the field could not be focused",
      answer_not_cleared: "the field could not be cleared",
      answer_not_echoed: "the text did not appear exactly",
      answer_not_settled: "the terminal did not settle before the deadline",
      answer_not_visible: "the answer cannot be verified on the terminal",
    }[
      s.reason as
        | "answer_field_busy"
        | "answer_not_focused"
        | "answer_not_cleared"
        | "answer_not_echoed"
        | "answer_not_settled"
        | "answer_not_visible"
    ];
    return `Answer stopped: ${explanation}. No committing Enter was sent. Your text is kept; check Screen.`;
  }
  if (s.outcome === "unconfirmed")
    return "Typed, but not confirmed or submitted. Check the screen before sending again.";
  if (s.reason === "not_supported")
    return "Not sent: use Screen and Keys for this prompt.";
  if (s.reason === "input_busy")
    return "Not sent: text or a field is active at the terminal. Use Screen and Keys; your text is kept.";
  if (s.reason === "verification_pending")
    return "Not sent: delivery of the matching message is still being checked.";
  if (s.reason === "verification_required")
    return "Not sent: check the original message's delivery before an explicit resend.";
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
    dialog_open: "a prompt is open on the agent. Review it before sending.",
    conversation_moved: "a new prompt arrived from another device.",
    session_changed: "a new session started in this pane.",
    agent_gone: "the agent ended.",
    dialog_changed: "the prompt changed. Review the new one.",
    dialog_gone: "the prompt was already answered.",
    screen_changed: "the screen changed. Look again, then press it again.",
    input_busy: "a field is active at the terminal. Check Screen and Keys.",
    status_unknown: "the agent’s status is unknown. Check the screen.",
    agent_starting: "the agent is still starting.",
    agent_suspended: "noclip lost track of this agent. Stop it first.",
    no_session: "the session is not known yet.",
    machine_unreachable: "the hub cannot reach this machine.",
    queue_full: "the agent’s queue is full. Wait for a turn to finish.",
    too_large: "the message is too long. The limit is 16 KB.",
    answer_field_busy:
      "the answer field changed at the terminal. Your text is kept; check Screen.",
    answer_not_focused:
      "the answer field could not be focused. Your text is kept; check Screen.",
    answer_not_cleared:
      "the answer field could not be cleared. Your text is kept; check Screen.",
    answer_not_echoed:
      "the answer text did not appear exactly. Your text is kept; check Screen.",
    answer_not_settled:
      "the terminal did not settle. Your text is kept; check Screen.",
    answer_not_visible:
      "this answer cannot be verified on the terminal. Your text is kept; use Screen.",
    not_supported: "use Screen and Keys for this prompt.",
    held_too_long: "the held message expired. Review it and send again.",
    queued_too_long: "the queued message expired. Review it and send again.",
    not_echoed: "the terminal did not confirm the input. Check the screen.",
    not_submitted:
      "the text was typed but was not submitted. Check the screen.",
    coordinator_lost:
      "the connection to the agent was lost. Check delivery before retrying.",
    hub_restart: "the hub restarted. Check delivery before retrying.",
    timeout: "the agent did not reply in time. Check delivery before retrying.",
    herdr_error: "the terminal could not accept the input. Check the screen.",
    lock_timeout: "the terminal is busy. Try again after checking the screen.",
    timeout_before_typing: "the terminal did not respond before typing began.",
    verification_pending:
      "delivery of the matching message is still being checked.",
    verification_required:
      "check the original message’s delivery before sending again.",
  };
  if (s.reason) return `Not sent: ${reasons[s.reason]}`;
  return s.outcome === "cancelled"
    ? "Not sent: cancelled."
    : s.outcome === "expired"
      ? "Not sent: the message expired."
      : "Not sent: delivery could not be completed. Check the screen.";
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
  // A box agent has no screen or keys to use instead.
  if (s.reason === "not_supported")
    return "Not sent: this agent can’t take it. Your text is kept.";
  const why = recoveryText({ ...s, t: "send.state" });
  return s.outcome === "cancelled" ? why : `${why} Your text is kept.`;
}

/** Milliseconds before a message answered "not now" is posted again if nothing changes first. */
export const boxRetryMs = (tries: number) =>
  Math.min(60_000, 5_000 * 2 ** (tries - 1));

/** Input has no retained composer text. Keep the reason, without message-retention copy. */
export function inputRecoveryText(state: SendState): string {
  const reason = recoveryText({ ...state, kind: "interrupt" })
    .replace(/^Not sent:\s*/, "")
    .replace(/;\s*your text is kept|Your text is kept[.;]\s*/gi, "");
  return reason.charAt(0).toUpperCase() + reason.slice(1);
}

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
    machine_unreachable:
      "The hub cannot reach this machine. Try again when it reconnects.",
    coordinator:
      "The conversation could not be loaded from this machine. Try again.",
    not_found: "This part of the conversation could not be found.",
    rate_limited: "Too many requests. Wait a moment and try again.",
  };
  return reasons[code] ?? `Something went wrong (${code}).`;
}
