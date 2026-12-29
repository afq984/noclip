import { LitElement, html } from "lit";
import { customElement } from "lit/decorators.js";

// The divider between the conversation and what's open beside it. The widths are counted in
// style.css: the default, or the share of the room that the user set, the room being the window
// without the list. So another window has another width from the same share.

/** What the conversation and what's beside it each keep at least. */
const least = 360;
const paneLeast = 480;

/** Where this device keeps the share. */
const key = "noclip.conversation-share";

/** What storage didn't take: it holds until the page is gone. */
let unkept: { share: number | undefined } | undefined;
/** The share on screen. */
let current: number | undefined;

function saved() {
  if (unkept) return unkept.share;
  try {
    const share = Number(localStorage.getItem(key));
    return share > 0 && share < 1 ? share : undefined;
  } catch {
    return undefined;
  }
}

/** Without a share, the default is kept. */
function save(share: number | undefined) {
  try {
    if (share === undefined) localStorage.removeItem(key);
    else localStorage.setItem(key, String(share));
    unkept = undefined;
  } catch {
    unkept = { share };
  }
}

function show(share: number | undefined) {
  current = share;
  const root = document.documentElement;
  root.toggleAttribute("data-conv-sized", share !== undefined);
  if (share === undefined) root.style.removeProperty("--conv-share");
  else root.style.setProperty("--conv-share", String(share));
}

type Drag = {
  pointer: number;
  /** Where it began, to count from. */
  x: number;
  width: number;
  /** What was on screen then, which Escape goes back to. */
  before: number | undefined;
  /** What the drag has come to, once it has moved. */
  share?: number;
};

@customElement("hub-pane-divider")
export class HubPaneDivider extends LitElement {
  private drag: Drag | undefined;
  /** The share to be shown at the next frame. */
  private next: { share: number | undefined } | undefined;

  protected createRenderRoot() {
    return this;
  }

  connectedCallback() {
    super.connectedCallback();
    this.setAttribute("role", "separator");
    this.setAttribute("aria-orientation", "vertical");
    this.setAttribute("aria-label", "Width of the conversation");
    this.tabIndex = 0;
    show(saved());
    this.addEventListener("pointerdown", this.press);
    this.addEventListener("pointermove", this.move);
    this.addEventListener("pointerup", this.release);
    this.addEventListener("pointercancel", this.cancel);
    this.addEventListener("lostpointercapture", this.cancel);
    this.addEventListener("dblclick", this.reset);
    this.addEventListener("keydown", this.key);
    window.addEventListener("resize", this.resized);
    // Where it stands is known once the page is laid out.
    requestAnimationFrame(this.tell);
  }

  disconnectedCallback() {
    this.cancel();
    window.removeEventListener("resize", this.resized);
    super.disconnectedCallback();
  }

  /** Shows a share at the next frame's start, after that frame's scroll events: the conversation
   * takes a scroll for the reader's, and notes their place in whatever is laid out by then. */
  private later(share: number | undefined) {
    if (!this.next)
      requestAnimationFrame(() => {
        show(this.next!.share);
        this.next = undefined;
        this.tell();
      });
    this.next = { share };
  }

  /** The conversation's width now, or as it's about to be, and the room it shares. */
  private measure() {
    const list =
      document.querySelector(".desktop-agents")?.getBoundingClientRect()
        .width ?? 0;
    const room = document.documentElement.clientWidth - list;
    const share = this.next?.share;
    return {
      width:
        share === undefined
          ? this.getBoundingClientRect().left - list
          : share * room,
      room,
    };
  }

  /** Its value, for what reads the page out. */
  private tell = () => {
    if (!this.isConnected) return;
    const { width, room } = this.measure();
    this.setAttribute("aria-valuemin", String(least));
    this.setAttribute(
      "aria-valuemax",
      String(Math.round(Math.max(least, room - paneLeast))),
    );
    this.setAttribute("aria-valuenow", String(Math.round(width)));
    this.setAttribute("aria-valuetext", `${Math.round(width)} pixels`);
  };

  /** A drag counts from where it began, which a window that changes moves: the list comes or
   * goes. So it ends there, and saves nothing. */
  private resized = () => {
    this.cancel();
    this.tell();
  };

  /** Gives the conversation this width, as far as the limits let it, and says as what share. */
  private widen(width: number) {
    const { room } = this.measure();
    const held = Math.max(least, Math.min(width, room - paneLeast));
    const share = held / room;
    this.later(share);
    return share;
  }

  private press = (event: PointerEvent) => {
    if (event.button !== 0 || this.drag) return;
    // A finger takes the grip alone: beside the line it's on a line number.
    if (
      event.pointerType === "touch" &&
      !(event.target as Element).closest(".pane-grip")
    )
      return;
    // The focus, and what's selected, stay where they are.
    event.preventDefault();
    this.setPointerCapture(event.pointerId);
    this.drag = {
      pointer: event.pointerId,
      x: event.clientX,
      width: this.measure().width,
      before: this.next ? this.next.share : current,
    };
    document.documentElement.toggleAttribute("data-conv-dragging", true);
    window.addEventListener("keydown", this.dragKey, true);
  };

  private move = (event: PointerEvent) => {
    const drag = this.drag;
    if (drag?.pointer !== event.pointerId) return;
    const by = event.clientX - drag.x;
    // A press that doesn't move sets nothing.
    if (by || drag.share !== undefined)
      drag.share = this.widen(drag.width + by);
  };

  private release = (event: PointerEvent) => {
    if (this.drag?.pointer === event.pointerId) this.end(true);
  };

  private cancel = () => this.end(false);

  private end(keep: boolean) {
    const drag = this.drag;
    if (!drag) return;
    this.drag = undefined;
    document.documentElement.toggleAttribute("data-conv-dragging", false);
    window.removeEventListener("keydown", this.dragKey, true);
    if (this.hasPointerCapture(drag.pointer))
      this.releasePointerCapture(drag.pointer);
    if (drag.share === undefined) return;
    if (keep) save(drag.share);
    else this.later(drag.before);
  }

  /** While dragging, Escape is the drag's, wherever the focus is. */
  private dragKey = (event: KeyboardEvent) => {
    if (event.key !== "Escape") return;
    event.preventDefault();
    event.stopImmediatePropagation();
    this.end(false);
  };

  private reset = () => {
    save(undefined);
    this.later(undefined);
  };

  private key = (event: KeyboardEvent) => {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    const { width, room } = this.measure();
    const step = event.shiftKey ? 64 : 16;
    const to = {
      ArrowLeft: width - step,
      ArrowRight: width + step,
      Home: least,
      End: room - paneLeast,
    }[event.key];
    if (to === undefined && event.key !== "Enter") return;
    event.preventDefault();
    // While it's dragged, the pointer alone sets it.
    if (this.drag) return;
    if (to !== undefined) save(this.widen(to));
    else this.reset();
  };

  protected render() {
    return html`<span class="pane-grip"></span>`;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-pane-divider": HubPaneDivider;
  }
}
