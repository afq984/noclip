import type { Clip, TranscriptEvent } from "../shared/protocol.ts";

// At a desk, Up in the empty message field brings back what was said last, as in a terminal.

/** What the user has said, oldest first, a repeat once: the loaded messages that are all their
 * own, and then those still on their way. */
export function spoken(
  events: readonly TranscriptEvent[],
  waiting: readonly string[],
): Clip[] {
  const found: Clip[] = [];
  const add = (said: Clip) => {
    const last = found.at(-1);
    if (!said.text && !said.more) return;
    if (last && !last.more && !said.more && last.text === said.text) return;
    found.push(said);
  };
  for (const e of events)
    if (e.kind === "user" && e.source === "prompt" && !e.from) add(e);
  for (const text of waiting) add({ text });
  return found;
}

/** What was brought back into a field, while it stands there untouched. */
export type Recalled = {
  /** The draft it went into. */
  draft: string;
  /** How many messages came after it: 0 for the newest. */
  back: number;
  text: string;
};

/**
 * Which message a press of Up or Down asks for, counted back from the newest of `count`, and -1
 * for the empty field. Undefined where the key moves the cursor as ever: in a field with words of
 * its own, and in one whose cursor has been moved.
 */
export function recallStep(
  up: boolean,
  field: { value: string; selectionStart: number; selectionEnd: number },
  was: Recalled | undefined,
  draft: string,
  count: number,
) {
  const end = field.value.length,
    standing =
      was?.draft === draft &&
      was.text === field.value &&
      field.selectionStart === end &&
      field.selectionEnd === end;
  // Down stops at the empty field.
  if (standing)
    return up ? Math.min(was.back + 1, count - 1) : Math.max(was.back - 1, -1);
  return up && !field.value && count ? 0 : undefined;
}
