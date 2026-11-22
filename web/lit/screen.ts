import { LitElement, html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import type { HubStore } from "./model.ts";
import { ref } from "lit/directives/ref.js";
import type { Style } from "../shared/protocol.ts";
import { icon } from "./icons.ts";
import { time } from "./presentation.ts";
import "./age.ts";
const colors = [
  "--text",
  "--danger",
  "--ok",
  "--attention-text",
  "--accent-text",
  "--accent-text",
  "--accent-text",
  "--text",
  "--text-muted",
  "--danger",
  "--ok",
  "--attention-text",
  "--accent-text",
  "--accent-text",
  "--accent-text",
  "--text",
];
function terminalColor(color: number | string | undefined) {
  if (typeof color === "number" && color >= 16) return "var(--text)";
  if (typeof color === "string") return "var(--text)";
  if (color === undefined) return undefined;
  return `var(${colors[color % colors.length]})`;
}
function applyRunStyle(element: Element | undefined, style: Style | undefined) {
  if (!(element instanceof HTMLElement)) return;
  const s = style ?? {};
  Object.assign(element.style, {
    color: s.r
      ? "var(--accent-text)"
      : s.d
        ? "var(--text-muted)"
        : (terminalColor(s.fg) ?? ""),
    backgroundColor: s.r
      ? "var(--bg-selected)"
      : s.bg === undefined
        ? ""
        : "var(--bg-subtle)",
    fontWeight: s.r || s.b ? "600" : "",
    fontStyle: s.i ? "italic" : "",
    textDecoration: [s.u ? "underline" : "", s.s ? "line-through" : ""]
      .filter(Boolean)
      .join(" "),
  });
}

const maxZoom = 5;
const zoomClass = (level: number) => `terminal--zoom-${level}`;

@customElement("hub-screen")
export class HubScreen extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor model!: HubStore;
  @property({ type: Boolean }) accessor keysOpen = false;
  @property({ attribute: false }) accessor toggleKeys = () => {};
  @state() accessor zoom = 1;
  protected createRenderRoot() {
    return this;
  }
  private initialFit = false;
  private fit() {
    const terminal = this.querySelector<HTMLElement>(".terminal"),
      pane = this.querySelector<HTMLElement>(".terminal-scroll");
    if (!terminal || !pane || !this.model.frame) return;
    const width =
      pane.clientWidth -
      parseFloat(getComputedStyle(pane).paddingLeft) -
      parseFloat(getComputedStyle(pane).paddingRight);
    // Measure the rendered runs, including wide characters and bold/inverse glyphs.
    const original = zoomClass(this.zoom);
    let measuring = original;
    let selected = 0;
    for (let index = maxZoom; index >= 0; index--) {
      const candidate = zoomClass(index);
      terminal.classList.replace(measuring, candidate);
      measuring = candidate;
      if (terminal.getBoundingClientRect().width <= width + 0.5) {
        selected = index;
        break;
      }
    }
    terminal.classList.replace(measuring, original);
    this.zoom = selected;
  }
  protected updated() {
    if (!this.initialFit && this.model.frame) {
      this.initialFit = true;
      if (matchMedia("(min-width: 900px)").matches) this.fit();
    }
  }
  protected render() {
    const m = this.model,
      frame = m.frame;
    return html`<div class="screen-pane screen-view">
      <div class="terminal-scroll">
        <div
          class=${`terminal ${zoomClass(this.zoom)}`}
          data-testid="screen"
          data-hash=${frame?.hash ?? ""}
        >
          ${frame ? frame.lines.map((line) => html`<div class="terminal-line">${line.map(([text, index]) => html`<span data-testid="screen-run" ${ref((element) => applyRunStyle(element, frame.styles[index]))}>${text}</span>`)}</div>`) : html`<p>Fetching screen…</p>`}
        </div>
      </div>
      <div class="screen-foot">
        <small
          >${frame ? html`rev ${frame.rev} · ${m.online ? html`<hub-age .since=${frame.asOf} .now=${m.now}></hub-age>` : `as of ${time(frame.asOf)}`}` : "Waiting for frame"}</small
        ><button
          class="btn"
          aria-label="Smaller terminal text"
          @click=${() => {
            this.zoom = Math.max(0, this.zoom - 1);
          }}
        >
          −</button
        ><button
          class="btn"
          aria-label="Larger terminal text"
          @click=${() => {
            this.zoom = Math.min(maxZoom, this.zoom + 1);
          }}
        >
          +</button
        ><button
          class="btn"
          @click=${() => {
            this.fit();
          }}
        >
          Fit</button
        ><button
          class="btn"
          aria-label="Refresh screen"
          ?disabled=${!m.online}
          @click=${() => {
            const a = m.agent!;
            m.send({ t: "screen.refresh", id: m.id(), m: a.m, term: a.term });
          }}
        >
          ${icon("refresh")}</button
        ><button
          class="btn keys-btn"
          data-testid="screen-keys"
          aria-pressed=${this.keysOpen}
          aria-controls="keypad"
          ?disabled=${!m.online}
          @click=${this.toggleKeys}
        >
          Keys
        </button>
      </div>
    </div>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-screen": HubScreen;
  }
}
