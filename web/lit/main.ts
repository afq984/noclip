import "./style.css";
import { boxPreviewRefused } from "../shared/preview.ts";

// Whether the keyboard is in use, for the ring around what has the focus (style.css).
const root = document.documentElement;
addEventListener(
  "keydown",
  (event: KeyboardEvent) => {
    // Typing in a field moves no focus, and marking the root restyles all that's on screen, a
    // long file with it: the first letter would wait for that.
    const writing =
      (event.target as Element).matches?.(
        "textarea, input:not([type=checkbox], [type=radio])",
      ) &&
      (event.key.length === 1 || event.key === "Backspace");
    if (!writing) root.toggleAttribute("data-keys", true);
  },
  true,
);
addEventListener("pointerdown", () => root.removeAttribute("data-keys"), true);

function notice(title: string, text: string) {
  const empty = document.createElement("div");
  empty.className = "empty";
  const heading = document.createElement("h2");
  heading.textContent = title;
  const message = document.createElement("p");
  message.textContent = text;
  empty.append(heading, message);
  document.querySelector("hub-app")!.replaceWith(empty);
}

// A boxes preview asked for on any other server starts nothing: no app,
// storage, push hand-off or transport.
if (boxPreviewRefused)
  notice(
    "Open this preview on its preview server",
    "This address asks for the boxes preview, which runs only on its own server (node web/scripts/server.mjs --preview). Nothing was started here.",
  );
else if (window.isSecureContext) void import("./app.ts");
else
  notice(
    "Open the hub over HTTPS",
    "This page was loaded over plain HTTP. Pairing, sign-in and notifications only work over a secure connection.",
  );
