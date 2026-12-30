import type { ReactiveController, ReactiveControllerHost } from "lit";

// What a view that stands over the screen, or at a desk beside the conversation, does with the
// keys: a file, a presented change.

/** Escape for such a view. In the view, or with the focus nowhere, it's taken before anything
 * else; beside it, what has the focus gets it first. */
export class PaneEscape implements ReactiveController {
  constructor(
    private host: ReactiveControllerHost & HTMLElement,
    /** Whether there is a view to close. */
    private open: () => boolean,
    /** Closes what lies on top. */
    private escape: () => void,
  ) {
    host.addController(this);
  }
  hostConnected() {
    window.addEventListener("keydown", this.inside, true);
    window.addEventListener("keydown", this.beside);
  }
  hostDisconnected() {
    window.removeEventListener("keydown", this.inside, true);
    window.removeEventListener("keydown", this.beside);
  }

  private inside = (event: KeyboardEvent) => {
    const at = event.target as Node;
    if (at === document.body || this.host.contains(at)) this.key(event);
  };

  private beside = (event: KeyboardEvent) => {
    const at = event.target as Node;
    if (at === document.body || this.host.contains(at)) return;
    if (!event.defaultPrevented && !event.isComposing && !event.repeat)
      this.key(event);
  };

  private key(event: KeyboardEvent) {
    if (event.key !== "Escape" || !this.open()) return;
    // A drag of the divider is what Escape ends (pane-divider.ts).
    if (document.documentElement.hasAttribute("data-conv-dragging")) return;
    // A sheet or a picture opened beside the view lies over it, and the words of a search go
    // first.
    const at = event.target;
    if (
      document.querySelector(".sheet-backdrop, hub-media-viewer .viewer") ||
      (at instanceof HTMLInputElement && at.type === "search" && at.value)
    )
      return;
    event.preventDefault();
    event.stopPropagation();
    this.escape();
  }
}

/** Where the view is the whole screen, Tab goes round in it. */
export function keepTab(event: KeyboardEvent, within: HTMLElement) {
  if (event.key !== "Tab") return;
  const focusable = within.querySelectorAll<HTMLElement>(
    "button:not(:disabled), a[href], textarea, [data-gutter][tabindex='0']",
  );
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  if (event.shiftKey && document.activeElement === first) {
    event.preventDefault();
    last?.focus();
  } else if (!event.shiftKey && document.activeElement === last) {
    event.preventDefault();
    first?.focus();
  }
}
