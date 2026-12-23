/** Whether this device is a desk: a mouse or a trackpad, and so a real keyboard. */
export const atDesk = () => matchMedia("(pointer: fine)").matches;

/** Fields the cursor has gone to by itself, and until when a plain Enter there sends nothing. */
const fresh = new WeakMap<EventTarget, number>();
const moment = 1000;

/**
 * The cursor has gone to a field by itself, as on opening an agent. The Enter that opened it,
 * pressed again by habit, mustn't send the draft saved there: until another key, a click in the
 * field, or a second.
 */
export function cameByItself(field: HTMLElement) {
  fresh.set(field, performance.now() + moment);
  field.addEventListener("pointerdown", () => fresh.delete(field), {
    once: true,
  });
}

/**
 * Sends on the Enter that means send in a message field. At a desk that is Enter, and
 * Shift+Enter makes a new line. On a phone Enter is the keyboard's new line. Ctrl or
 * Cmd+Enter sends on both. An Enter that only finishes a composed character is none of
 * these, and a held one sends once. Where the cursor has only just come by itself, plain Enter
 * does nothing (cameByItself); Ctrl or Cmd+Enter still sends.
 */
export function enterToSend(e: KeyboardEvent, send: () => void) {
  // 229: Safari ends the composition before the keydown of the Enter that ended it.
  const field = e.target as EventTarget;
  // Any other key, a modifier aside, says the user has seen where they are.
  if (e.key !== "Enter") {
    if (!["Shift", "Control", "Alt", "Meta"].includes(e.key))
      fresh.delete(field);
    return;
  }
  if (e.isComposing || e.keyCode === 229) return;
  const plain = !e.shiftKey && !e.altKey && atDesk();
  if (!e.ctrlKey && !e.metaKey && !plain) return;
  e.preventDefault();
  if (!e.ctrlKey && !e.metaKey && performance.now() < (fresh.get(field) ?? 0))
    return;
  if (!e.repeat) send();
}
