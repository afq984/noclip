import type { Page, TranscriptEvent } from "../shared/protocol.ts";

/** Whether a message is the command /clear, by any of its names: the agent goes on with an
 * empty conversation, and the one before it stays (api.md §2.9, "Conversations"). A name for
 * that one may follow. */
export const clears = (text: string) => /^\/(clear|reset|new)(\s|$)/.test(text);

/** Whether a conversation begins with the command, as the new one does. Further on, one of these
 * names is a command or skill of the user's own, which clears nothing. */
export const beginsCleared = (page: Page | undefined) => {
  const e: TranscriptEvent | undefined = page?.fromStart
    ? page.events[0]
    : undefined;
  return e?.kind === "user" && e.source === "command" && clears(e.text);
};
