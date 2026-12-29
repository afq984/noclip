import { html, nothing } from "lit";
import { messagesWait, waitingNote } from "./agent-stop.ts";
import { customElement, property, state } from "lit/decorators.js";
import type { Box } from "../shared/protocol.ts";
import type { HubStore } from "./model.ts";
import {
  canDelete,
  boxNote,
  boxOffer,
  boxSheetWhy,
  stopWarning,
} from "./boxes.ts";
import { closeFirst } from "./elsewhere.ts";
import { SheetElement } from "./sheet.ts";

const stateOf = (box: Box) =>
  JSON.stringify([box.phase, box.router, box.reason]);

/** A box's actions (app-boxes-buttons-ux.md §1), and the Stop of a host that's stuck. Stop
 * is only here, so this is its confirmation. */
@customElement("hub-box-sheet")
export class HubBoxSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor box = "";
  @state() private accessor asking = false;
  private was = "";
  /** The box while it is as it was when the sheet opened: Start and Stop never swap in place. */
  private shown() {
    const box = this.model.boxes.find((b) => b.box === this.box);
    if (!box) return;
    this.was ||= stateOf(box);
    const offer = boxOffer(box, !!this.model.boxSupport?.off);
    const remove = canDelete(this.model, box);
    if (this.asking ? remove : (offer || remove) && stateOf(box) === this.was)
      return { box, offer, remove };
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  protected render() {
    const shown = this.shown();
    if (!shown) return nothing;
    const { box, offer, remove } = shown;
    const m = this.model;
    const button = html`<button
      class="btn ${this.asking ? "" : "btn-quiet "}delete-box"
      data-once
      ?disabled=${!m.online}
      @click=${async () => {
        if (this.asking) {
          void m.boxAsks.remove(m, box);
          this.close();
        } else {
          this.asking = true;
          await this.updateComplete;
          this.querySelector<HTMLElement>(".cancel")?.focus();
        }
      }}
    >
      ${this.asking ? "Delete box" : "Delete box…"}
    </button>`;
    if (this.asking) {
      const title = `Delete box ${box.label}?`;
      const agents = m.agents.filter((a) => a.box?.box === box.box);
      const names = agents.map((a) => a.label || a.name).join(", ");
      const warning = stopWarning(box, agents, true);
      return this.sheet(
        title,
        html`<h2 class="box-sheet-title">${title}</h2>
          ${m.boxes.some((b) => b !== box && b.label === box.label) ? html`<p>${names ? "Its agents: " + names : "It has no agents."}</p>` : nothing}
          ${warning ? html`<p>${warning}</p>` : nothing}
          <p>
            Its files, its agents and their conversations are deleted, and the
            logins copied into it. They can't be brought back.
          </p>
          ${agents.some((a) => messagesWait(m, a)) ? html`<p>Messages that haven't gone in are deleted too.</p>` : nothing}
          <p class="muted">Nothing on Host is deleted.</p>
          ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
          <div class="sheet-acts">
            <button class="btn cancel" @click=${() => this.close()}>
              Cancel
            </button>
            ${button}
          </div>`,
      );
    }
    const deletion = remove
      ? html`<div class="sheet-end">${button}</div>`
      : nothing;
    if (!offer)
      return this.sheet(
        `Box ${box.label}`,
        html`<h2 class="box-sheet-title">${box.label} · ${boxNote(box)}</h2>
          ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}${deletion}`,
      );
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
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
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
          ${offer.press === "stop" ? (host ? "Stop host" : "Stop box") : pending ? html`<span class="spinner"></span>Starting…` : "Start"}</button
        >${deletion}`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-box-sheet": HubBoxSheet;
  }
}
