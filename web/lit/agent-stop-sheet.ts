import { html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { stoppableAgent } from "./agent-stop.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** The confirmation of "Stop agent": what ends and what stays, so that it isn't taken for the Stop
 * of a turn. */
@customElement("hub-agent-stop-sheet")
export class HubAgentStopSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The agent's box and ID. */
  @property() accessor box = "";
  @property() accessor agent = "";
  private run = "";
  /** The agent while it has the run it had when the sheet opened: the button never comes to mean
   * another one. */
  private shown() {
    const a = this.model.agents.find(
      (a) => a.box?.box === this.box && a.box.agent === this.agent,
    );
    this.run ||= a?.driver?.run ?? "";
    return a && a.driver?.run === this.run && stoppableAgent(this.model, a)
      ? a
      : undefined;
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  protected render() {
    const a = this.shown();
    if (!a) return nothing;
    const m = this.model;
    const name = a.label || a.name;
    // Only a ready agent is sure to be resumable.
    const ready = a.driver!.state === "live";
    const working =
      ready &&
      (!!a.turn ||
        a.status === "working" ||
        a.status === "blocked" ||
        !!a.background?.agents ||
        !!a.background?.commands);
    return this.sheet(
      "Stop agent",
      html`<h2 class="box-sheet-title">Stop <bdi>${name}</bdi>?</h2>
        <p>
          Ends the agent${working ? " and its unfinished work" : ""}. The
          conversation stays${ready ? ", and you can resume it" : ""}.
        </p>
        ${
          working && a.turn && !a.driver!.reason
            ? html`<p class="muted">
                To end only the current turn, close this and press Stop.
              </p>`
            : nothing
        }
        ${m.online ? nothing : html`<p>Needs a live connection</p>`}
        <button
          class="btn box-sheet-act"
          data-once
          ?disabled=${!m.online}
          @click=${() => {
            void m.agentStops.press(m, a);
            this.close();
          }}
        >
          Stop agent
        </button>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-agent-stop-sheet": HubAgentStopSheet;
  }
}
