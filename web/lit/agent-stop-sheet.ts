import { html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import {
  messagesWait,
  stoppableAgent,
  unfinishedWork,
  waitingNote,
} from "./agent-stop.ts";
import { beforeSendResumes, talksTo } from "./boxes.ts";
import { lostTrack } from "./driver-word.ts";
import { closeFirst } from "./elsewhere.ts";
import { sessionOf } from "./harness.ts";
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
  /** "Stop and resume": it starts again once it has ended. */
  @property({ type: Boolean }) accessor resume = false;
  private run = "";
  /** The agent while it has the run it had when the sheet opened: the button never comes to mean
   * another one. "Stop and resume" goes once there's nothing of a terminal's to catch up on. */
  private shown() {
    const a = this.model.agents.find(
      (a) => a.box?.box === this.box && a.box.agent === this.agent,
    );
    this.run ||= a?.driver?.run ?? "";
    return a &&
      a.driver?.run === this.run &&
      stoppableAgent(this.model, a) &&
      (!this.resume || a.elsewhere?.state === "written")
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
    const working = unfinishedWork(a);
    const talks = talksTo(a);
    const act = this.resume ? "Stop and resume" : "Stop";
    const warning = closeFirst(a);
    return this.sheet(
      this.resume ? act : "Stop agent",
      html`<h2 class="box-sheet-title">${act} this agent?</h2>
        <p class="muted"><bdi>${name}</bdi></p>
        ${
          this.resume
            ? html`<p class="muted">
                  The agent starts again and then knows what was said in the
                  terminal.
                </p>
                ${working ? html`<p>Its unfinished work ends.</p>` : nothing}`
            : html`<p>
                Ends the
                agent${
                  // What one that noclip has lost track of is at, nobody can tell.
                  lostTrack(a) && ready
                    ? ", in the middle of whatever it’s doing"
                    : working
                      ? " and its unfinished work"
                      : ""
                }.
                The conversation
                stays${
                  // With nothing said there's no session to go on with.
                  ready && sessionOf(a) && !beforeSendResumes(m)
                    ? `, and a message resumes it${talks ? "" : " after an update"}`
                    : ""
                }.
              </p>`
        }
        ${
          working && !this.resume && a.turn && !lostTrack(a) && talks
            ? html`<p class="muted">
                To end only the current turn, close this and press Stop.
              </p>`
            : nothing
        }
        ${messagesWait(m, a) ? html`<p>${waitingNote}</p>` : nothing}
        ${warning ? html`<p class="terminal-warning">${warning}</p>` : nothing}
        ${m.online ? nothing : html`<p class="muted">Needs a live connection</p>`}
        <button
          class="btn btn-primary box-sheet-act"
          data-once
          ?disabled=${!m.online}
          @click=${() => {
            if (this.resume) m.catchUps.press(m, a);
            else {
              m.catchUps.cancel(a.box!);
              void m.agentStops.press(m, a);
            }
            this.close();
          }}
        >
          ${this.resume ? "Stop and resume" : "Stop agent"}
        </button>`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-agent-stop-sheet": HubAgentStopSheet;
  }
}
