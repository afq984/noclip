import { html, nothing } from "lit";
import { messagesWait, waitingNote } from "./agent-stop.ts";
import { customElement, property } from "lit/decorators.js";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import { boxNote, boxOffer, boxSheetWhy, stopWarning } from "./boxes.ts";
import { closeFirst } from "./elsewhere.ts";
import { SheetElement } from "./sheet.ts";

const stateOf = (box: Box) =>
  JSON.stringify([box.phase, box.router, box.reason]);

/** A box's one action (app-boxes-buttons-ux.md §1), and the Stop of a host that's stuck. Stop
 * is only here, so this is its confirmation. */
@customElement("hub-box-sheet")
export class HubBoxSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor box = "";
  private was = "";
  /** The box while it is as it was when the sheet opened: Start and Stop never swap in place. */
  private shown() {
    const box = this.model.boxes.find((b) => b.box === this.box);
    if (!box) return;
    this.was ||= stateOf(box);
    const offer = boxOffer(box, !!this.model.boxSupport?.off);
    return offer && stateOf(box) === this.was ? { box, offer } : undefined;
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  protected render() {
    const shown = this.shown();
    if (!shown) return nothing;
    const { box, offer } = shown;
    const m = this.model;
    const pending = m.online ? m.boxAsks.pending(box) : undefined;
    const why = boxSheetWhy(box);
    const host = box.kind === "host";
    return this.sheet(
      host ? "Host" : `Box ${box.label}`,
      html`<h2 class="box-sheet-title">
          ${host ? "Host" : box.label} · ${boxNote(box) || "Running"}
        </h2>
        ${
          offer.press === "stop"
            ? html`<p>
                ${stopWarning(
                  box,
                  m.agents.filter((a) => a.box?.box === box.box),
                )}
              </p>`
            : nothing
        }
        ${
          offer.press === "stop" &&
          m.agents.some((a) => a.box?.box === box.box && messagesWait(m, a))
            ? html`<p>${waitingNote}</p>`
            : nothing
        }
        ${why ? html`<p>${why}</p>` : nothing}
        ${
          offer.press === "stop" &&
          m.agents.some((a) => a.box?.box === box.box && closeFirst(a))
            ? html`<p class="terminal-warning">
                Some agents are also open in a terminal. Close it first, or they
                can forget what they did meanwhile.
              </p>`
            : nothing
        }
        ${m.online ? nothing : html`<p>Needs a live connection</p>`}
        <button
          class="btn box-sheet-act"
          data-once
          ?disabled=${!m.online || pending === "stop" || pending === offer.press}
          @click=${async () => {
            if (offer.press === "stop") m.catchUps.cancelBox(box.box);
            const sent = m.boxAsks.send(m, box, offer.press);
            if (offer.press === "stop") {
              // What opened the sheet goes while the box is stopping: focus the heading.
              this.from = document.querySelector(
                `[data-box="${CSS.escape(box.box)}"] .box-head .group-h`,
              );
              this.close();
            }
            await sent;
            // Said under the box's heading, which the sheet would cover.
            if (
              m.boxAsks.failure(m.boxes.find((b) => b.box === this.box) ?? box)
            )
              this.close();
          }}
        >
          ${offer.press === "stop" ? (host ? "Stop host" : "Stop box") : pending ? html`<span class="spinner"></span>Starting…` : "Start"}
        </button>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-box-sheet": HubBoxSheet;
  }
}
