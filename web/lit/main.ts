import "./style.css";

if (window.isSecureContext) {
  void import("./app.ts");
} else {
  const empty = document.createElement("div");
  empty.className = "empty";
  const heading = document.createElement("h2");
  heading.textContent = "Open the hub over HTTPS";
  const message = document.createElement("p");
  message.textContent =
    "This page was loaded over plain HTTP. Pairing, sign-in and notifications only work over a secure connection.";
  empty.append(heading, message);
  document.querySelector("hub-app")!.replaceWith(empty);
}
