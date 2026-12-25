import type { TranscriptEvent } from "../shared/protocol.ts";

/** Whether a message is the command /clear, by any of its names: the agent goes on with an
 * empty conversation, and the one before it stays (api.md §2.9, "Conversations"). A name for
 * that one may follow. */
export const clears = (text: string) => /^\/(clear|reset|new)(\s|$)/.test(text);

/** The command as the new conversation begins with it. */
export const isClear = (e: TranscriptEvent) =>
  e.kind === "user" && e.source === "command" && clears(e.text);
