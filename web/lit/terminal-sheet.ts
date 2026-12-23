import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import type { Agent } from "../shared/protocol.ts";
import { shownFolder } from "./agent-start.ts";
import {
  messagesWait,
  stoppableAgent,
  unfinishedWork,
  waitingNote,
} from "./agent-stop.ts";
import { boxOf } from "./boxes.ts";
import { closeFirst } from "./elsewhere.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** Whether the agent's conversation can go on in a terminal: the hub names the session of a host
 * agent only where the command below takes it up (api.md §2.9). A box's files are in the box. */
export const forTerminal = (model: HubStore, a: Agent | undefined) =>
  !!a?.session && boxOf(model, a)?.kind === "host";

// Quotes and backslashes stand outside the single quotes, where bash, zsh and fish read a
// backslash before them alike.
const word = (text: string) =>
  /^[\p{L}\p{N}_\-./+,:@%=]+$/u.test(text)
    ? text
    : `'${text.replace(/['\\]/g, "'\\$&'")}'`;

/** What goes on with the session in a terminal, from the folder the agent ran in. */
export function terminalCommand(cwd: string, session: string) {
  const folder = shownFolder(cwd);
  // The `~` stays outside the quotes, or the shell takes it for a name.
  const dir =
    folder === "~"
      ? folder
      : folder.startsWith("~/")
        ? `~/${word(folder.slice(2))}`
        : word(folder);
  return `cd ${dir} && claude --resume ${word(session)}`;
}

/** "Continue in a terminal": the command once the agent has ended, and until then the Stop. Two
 * writers in one session lose messages, so there is no command while the agent may run. */
@customElement("hub-terminal-sheet")
export class HubTerminalSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  /** The agent's box and ID. */
  @property() accessor box = "";
  @property() accessor agent = "";
  @state() private accessor copied = false;
  private run = "";
  private timer: ReturnType<typeof setTimeout> | undefined;
  /** The agent while it has the run it had when the sheet opened: the button never comes to mean
   * another one. */
  private shown() {
    const a = this.model.agents.find(
      (a) => a.box?.box === this.box && a.box.agent === this.agent,
    );
    this.run ||= a?.driver?.run ?? "";
    return a?.driver?.run === this.run && forTerminal(this.model, a)
      ? a
      : undefined;
  }
  protected updated() {
    if (!this.shown()) this.close();
  }
  disconnectedCallback() {
    super.disconnectedCallback();
    clearTimeout(this.timer);
  }
  private async copy(command: string) {
    try {
      await navigator.clipboard.writeText(command);
    } catch {
      // No clipboard, or the browser refuses: selected, it can be copied by hand.
      const range = document.createRange();
      range.selectNodeContents(this.querySelector(".terminal-command code")!);
      getSelection()!.removeAllRanges();
      getSelection()!.addRange(range);
      return;
    }
    this.copied = true;
    clearTimeout(this.timer);
    this.timer = setTimeout(() => (this.copied = false), 2000);
  }
  private command(a: Agent) {
    // Pasted into a terminal, a control character in a folder's name could run something else.
    if (/\p{Cc}/u.test(a.cwd ?? ""))
      return html`<p>noclip can’t write a command for this folder’s name.</p>`;
    const command = terminalCommand(a.cwd ?? "", a.session!);
    // Offline the command stays: with noclip itself down, a terminal is the way on. Another
    // device may have resumed the agent since the list last came.
    return html`${
        this.model.online
          ? nothing
          : html`<p class="terminal-warning">
              noclip isn’t connected, so the agent may be running again. With
              both open, messages get lost.
            </p>`
      }
      <p>Run this on the computer noclip runs on:</p>
      <div class="terminal-command">
        <code>${command}</code>
        <button class="btn btn-quiet" @click=${() => void this.copy(command)}>
          ${this.copied ? "Copied" : "Copy"}
        </button>
      </div>
      <p>
        To come back, end it in the terminal, then press Resume here. Never use
        both at once: messages get lost.
      </p>`;
  }
  /** It still runs, or is on the way there or back. */
  private running(a: Agent) {
    const m = this.model;
    if (a.driver!.state === "stopping" || m.agentStops.underWay(a))
      return html`<p role="status">Stopping…</p>`;
    const trouble = m.agentStops.of(a)?.trouble;
    const warning = closeFirst(a);
    return html`<p>
        Stop the agent
        first${unfinishedWork(a) ? "; its unfinished work ends" : ""}. With both
        open, messages get lost.
      </p>
      ${messagesWait(m, a) ? html`<p>${waitingNote}</p>` : nothing}
      ${trouble ? html`<p role="alert">${trouble.text}</p>` : nothing}
      ${warning ? html`<p class="terminal-warning">${warning}</p>` : nothing}
      ${m.online ? nothing : html`<p>Needs a live connection</p>`}
      <button
        class="btn box-sheet-act"
        data-once
        ?disabled=${!m.online || !stoppableAgent(m, a)}
        @click=${() => {
          m.catchUps.cancel(a.box!);
          void m.agentStops.press(m, a);
        }}
      >
        Stop agent
      </button>`;
  }
  protected render() {
    const a = this.shown();
    if (!a) return nothing;
    const state = a.driver!.state;
    return this.sheet(
      "Continue in a terminal",
      html`<h2 class="box-sheet-title">Continue in a terminal</h2>
        ${
          state === "stopped" || state === "failed"
            ? this.command(a)
            : state === "unconfirmed"
              ? html`<p>
                  noclip can’t tell whether the agent has ended. Stop the host
                  to be sure.
                </p>`
              : this.running(a)
        }`,
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-terminal-sheet": HubTerminalSheet;
  }
}
