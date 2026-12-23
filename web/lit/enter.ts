/** Whether this device is a desk: a mouse or a trackpad, and so a real keyboard. */
export const atDesk = () => matchMedia("(pointer: fine)").matches;

/**
 * Sends on the Enter that means send in a message field. At a desk that is Enter, and
 * Shift+Enter makes a new line. On a phone Enter is the keyboard's new line. Ctrl or
 * Cmd+Enter sends on both. An Enter that only finishes a composed character is none of
 * these, and a held one sends once.
 */
export function enterToSend(e: KeyboardEvent, send: () => void) {
  // 229: Safari ends the composition before the keydown of the Enter that ended it.
  if (e.key !== "Enter" || e.isComposing || e.keyCode === 229) return;
  const plain = !e.shiftKey && !e.altKey && atDesk();
  if (!e.ctrlKey && !e.metaKey && !plain) return;
  e.preventDefault();
  if (!e.repeat) send();
}
