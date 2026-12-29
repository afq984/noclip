// A phone's keyboard covers the bottom of the page instead of resizing it (ux.md section 10).
// While it is up, the app takes the height and place of what's left, the visual viewport, so that
// what stands at its bottom stays in sight: the field and Send, a card's answer and its button.

/** A shortfall this small is a browser's own bar, not a keyboard. */
const least = 150;

const writing = () =>
  !!document.activeElement?.matches(
    "textarea, input:not([type=radio], [type=checkbox], [type=file])",
  );

let height = 0;
/** `left` once the focus has been out of every field for a while. */
function fit(left = false) {
  const view = window.visualViewport!;
  const root = document.documentElement;
  // A view zoomed by the user is small for another reason. A tap on Send takes the focus before
  // it clicks: the app stays put until the view grows again, or the button moves from under it.
  const up =
    view.scale < 1.01 &&
    root.clientHeight - view.height > least &&
    (writing() || (!left && root.hasAttribute("data-keyboard")));
  root.toggleAttribute("data-keyboard", up);
  if (!up) {
    height = 0;
    root.style.removeProperty("--app-height");
    root.style.removeProperty("--app-top");
    return;
  }
  // The browser pans the view to the caret: the app goes with it.
  root.style.setProperty("--app-top", `${view.offsetTop}px`);
  if (view.height === height) return;
  height = view.height;
  root.style.setProperty("--app-height", `${height}px`);
  // A card with less room may have scrolled its field out of sight.
  requestAnimationFrame(() => {
    const at = document.activeElement;
    // Words that now scroll in their field show where the cursor is, at their end.
    if (
      at instanceof HTMLTextAreaElement &&
      at.selectionEnd === at.value.length
    )
      at.scrollTop = at.scrollHeight;
    // Of a comment the whole card, so that its buttons come too.
    (at?.closest(".comment") ?? at)?.scrollIntoView({ block: "nearest" });
  });
}

if (typeof window !== "undefined" && window.visualViewport) {
  window.visualViewport.addEventListener("resize", () => fit());
  window.visualViewport.addEventListener("scroll", () => fit());
  document.addEventListener("focusin", () => fit());
  // Some versions of iOS keep reporting the small view after the keyboard has gone.
  document.addEventListener("focusout", () => setTimeout(() => fit(true), 500));
}
