// A pointer acts on a question or approval card only by a press that began on the same control,
// usable, with the same card and the same answer: the pointer's form of the Space rule (council
// session 029). A key pressed while a finger or button is down, a card that redraws or scrolls, or
// one that arrives under a resting finger, cancels it. Nor does the second half of a double tap act
// on something else than the first. Keyboard activation and scripts (`detail` 0) start with no
// press and pass.
import type { LitElement } from "lit";

const controls = "button, label.opt, label.opt-pick";
/** Where a tap puts the caret, and on a phone brings the keyboard up. */
const fields = "textarea, input:not([type=radio], [type=checkbox]), .composer";
/** A press this soon and this near the last one, on something else, is a double tap: the keyboard,
 * or a card that grew, has moved something under the finger. Android counts a double tap up to
 * 300 ms from lift to touch, which this covers for a finger that stayed down 200 ms. After a press
 * on a text field or the bare page the wait is twice as long, so that the third tap of a triple
 * tap is still inside it. A finger drifts between two taps and a mouse hardly does, so "near" is
 * much nearer for a mouse. */
const soon = 500;
const near = 32;

/** Each card: what a press on its Send would confirm, and where in it the guard applies. */
const cards = new WeakMap<
  Element,
  { answer: () => string; within: string | undefined }
>();
/** The last pointer press on the page. `control` is what it began on, while a click may still act
 * on it. */
let press:
  | {
      id: number;
      down: boolean;
      control: Element | undefined;
      clicked: boolean;
      answer: () => string;
      said: string;
      x: number;
      y: number;
    }
  | undefined;
/** The last press that could move what is on screen, and whether `press` was the second of two. */
let last: { at: number; x: number; y: number; on: Element | null } | undefined;
let second = false;
/** For a sheet, taps that follow one another in one place are one run, the refused ones included:
 * where and when the last tap was, and what the run's first was on. `held` is whether `press` is
 * a later tap of a run, on something else than the first. */
let run: typeof last;
let held = false;
/** Whether `press` began on a sheet that was still rising. */
let rising = false;

/** How far a pan of the visual viewport has moved the screen from the layout. */
const pan = () => ({
  x: window.visualViewport?.offsetLeft ?? 0,
  y: window.visualViewport?.offsetTop ?? 0,
});
/** Where a control is on screen. */
const spot = (el: Element) => {
  const box = el.getBoundingClientRect();
  return { x: box.x - pan().x, y: box.y - pan().y };
};

/** Voids the press for good once its control has been disabled or has moved, or the card or the
 * answer has changed, even if it all comes back before the release. */
function check() {
  if (!press?.control || press.clicked) return;
  const box = spot(press.control);
  if (
    press.control.matches(":disabled, :has(input:disabled)") ||
    press.answer() !== press.said ||
    Math.abs(box.x - press.x) > 2 ||
    Math.abs(box.y - press.y) > 2
  )
    press.control = undefined;
}

/** Looks each frame while the pointer is down: a scroll or a resize redraws nothing. */
function watch() {
  check();
  if (press?.down && press.control) requestAnimationFrame(watch);
}

function start(event: PointerEvent) {
  const target = event.target as Element;
  // The key pad is one control: its keys are pressed in quick turn, close to their edges.
  const on = target.closest?.(".keypad") ?? target.closest?.(controls) ?? null;
  const at = performance.now();
  const x = event.clientX - pan().x;
  const y = event.clientY - pan().y;
  const reach = event.pointerType === "mouse" ? 8 : near;
  second =
    !!last &&
    at - last.at < (last.on ? soon : 2 * soon) &&
    Math.hypot(x - last.x, y - last.y) < reach &&
    last.on !== on;
  const more =
    !!run && at - run.at < soon && Math.hypot(x - run.x, y - run.y) < reach;
  held = more && run!.on !== on;
  run = { at, x, y, on: more ? run!.on : on };
  rising = !!target
    .closest?.(".sheet-backdrop")
    ?.getAnimations({ subtree: true })
    .some((a) => a instanceof CSSAnimation && a.animationName === "rise");
  // A refused press changes nothing: the wait counts from the last one taken, so a button pressed
  // again and again gets through. A tap on bare page moves nothing, unless it takes the focus from
  // a field and so closes the keyboard.
  if (!second)
    last =
      on || target.closest?.(fields) || document.activeElement?.matches(fields)
        ? { at, x, y, on }
        : undefined;
  let host: Element | null = on;
  while (host && !cards.has(host)) host = host.parentElement;
  const card = host ? cards.get(host) : undefined;
  const control = card && !second ? on! : undefined;
  const answer = card?.answer ?? (() => "");
  const box = control ? spot(control) : undefined;
  press = {
    id: event.pointerId,
    down: true,
    control,
    clicked: false,
    answer,
    said: answer(),
    x: box?.x ?? 0,
    y: box?.y ?? 0,
  };
  watch();
}

function end(event: PointerEvent) {
  if (event.pointerId !== press?.id) return;
  press.down = false;
  if (event.type === "pointercancel") {
    press.control = undefined;
    // A scroll, not a tap.
    last = run = undefined;
  }
}

/** Chrome gives a touch on a textarea's resize corner no pointer events, only this one, and the
 * corner it takes for a finger is wide: without this the first tap of a double tap goes unseen. */
function field(event: MouseEvent) {
  if (!(event.target as Element).matches?.("textarea")) return;
  const x = event.clientX - pan().x;
  const y = event.clientY - pan().y;
  last = { at: performance.now(), x, y, on: null };
}

function click(event: MouseEvent) {
  const host = event.currentTarget as Element;
  const control = (event.target as Element).closest?.(controls);
  const within = cards.get(host)?.within;
  if (!event.detail || !control || !host.contains(control)) return;
  if (within && !control.closest(within)) return;
  check();
  const current = press;
  const id = (event as Partial<PointerEvent>).pointerId;
  if (current?.control === control && (id === undefined || id === current.id)) {
    // Judged once. A label then focuses its input, which may scroll, and forwards the click to
    // it; that runs before the timeout, which retires the press.
    current.clicked = true;
    setTimeout(() => (current.control = undefined));
    return;
  }
  event.preventDefault();
  event.stopPropagation();
}

/** A wheel scrolls between two clicks as a swipe does between two taps: they are no pair. */
const scrolled = () => (last = run = undefined);

/** `data-once` marks, outside the cards, what can't be undone: Stop, Send, Cancel. The double tap
 * rule alone holds there, so that a deliberate press counts the first time, also on a button that
 * moves as the transcript grows. A sheet, its backdrop included, holds against the whole run of
 * taps that opened it: a second or third tap would press what has just come under the finger, or
 * close the sheet again, before anything was read. A short pause ends the run, and a press
 * elsewhere counts at once. Nor does a press count that began while the sheet was rising. */
function once(event: MouseEvent) {
  if (!event.detail) return;
  const target = event.target as Element;
  const sheet = !!target.closest?.(".sheet-backdrop");
  if (
    !(second && (sheet || target.closest?.("[data-once]"))) &&
    !((held || rising) && sheet)
  )
    return;
  event.preventDefault();
  event.stopPropagation();
}

if (typeof window !== "undefined") {
  window.addEventListener("pointerdown", start, true);
  window.addEventListener("pointerup", end, true);
  window.addEventListener("pointercancel", end, true);
  window.addEventListener("mousedown", field, true);
  window.addEventListener("wheel", scrolled, { capture: true, passive: true });
  window.addEventListener("click", once, true);
}

/** Guards the clicks on `host`'s controls, or on those inside `within`. `answer` says what a press
 * on its Send would confirm. */
export function guardPresses(
  host: LitElement,
  answer: () => string,
  within?: string,
) {
  host.addController({
    hostConnected: () => {
      cards.set(host, { answer, within });
      host.addEventListener("click", click, true);
    },
    hostDisconnected: () => host.removeEventListener("click", click, true),
    hostUpdated: check,
  });
}
