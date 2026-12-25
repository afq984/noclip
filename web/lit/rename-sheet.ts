/** Renaming an agent that noclip started (api.md §2.9, agent.rename). */
import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { encodedBytes } from "../shared/box-budget.ts";
import { cleanName } from "./agent-start.ts";
import { folderName, type HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

const refusals = {
  box_unavailable: "Its box isn't available, so it can't be renamed now.",
  not_found: "This agent isn't there anymore.",
  bad_request: "This name can't be used.",
};
type Trouble = keyof typeof refusals | "unanswered";
const breaks = /[\r\n\u2028\u2029]+/g;

@customElement("hub-rename-sheet")
export class HubRenameSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor m = "";
  @property() accessor term = "";
  /** What's in the line. Nothing that happens elsewhere changes it. */
  @state() private accessor typed = "";
  @state() private accessor pending = false;
  /** What became of the last try. */
  @state() private accessor trouble: Trouble | undefined;
  /** The agent's name when the sheet opened. */
  private opened: string | undefined;

  private get agent() {
    return this.model.agents.find(
      (a) => a.m === this.m && a.term === this.term,
    );
  }
  protected willUpdate() {
    const a = this.agent;
    if (a && this.opened === undefined) this.opened = this.typed = a.name;
  }
  protected firstUpdated() {
    const line = this.querySelector("input")!;
    line.addEventListener("paste", this.paste);
    line.focus();
    line.select();
  }
  disconnectedCallback() {
    // The row that opened this went with its sheet.
    this.from = document.querySelector("button[aria-label=More]");
    super.disconnectedCallback();
  }

  private type(text: string) {
    this.typed = text;
    this.trouble = undefined;
  }
  /** A pasted line break is a space; the line itself would only drop it. */
  private paste = (event: ClipboardEvent) => {
    const text = event.clipboardData?.getData("text/plain") ?? "";
    const line = event.target as HTMLInputElement;
    if (line.readOnly || text.search(breaks) < 0) return;
    event.preventDefault();
    line.setRangeText(
      text.replace(breaks, " "),
      line.selectionStart!,
      line.selectionEnd!,
      "end",
    );
    this.type(line.value);
  };
  private async save() {
    const a = this.agent,
      name = cleanName(this.typed);
    if (!a?.box || this.pending || !this.model.online || tooLong(name)) return;
    // Nothing to change: no name to take away, or the one that's there. One that came from
    // elsewhere meanwhile is the user's only once it's saved.
    if (name ? name === a.name && a.name === this.opened : !a.renamed)
      return this.close();
    this.pending = true;
    this.trouble = undefined;
    const reply = await this.model.askRequest({
      t: "agent.rename",
      id: this.model.id(),
      box: a.box,
      name,
    });
    this.pending = false;
    // Closed meanwhile: a sheet opened since is not this answer's to close.
    if (!this.isConnected) return;
    if (reply?.t === "ok") return this.close();
    this.trouble =
      reply?.t === "err" && reply.code in refusals
        ? (reply.code as Trouble)
        : "unanswered";
  }

  /** What stands below the line: the first of these that's so. */
  private words(name: string) {
    const a = this.agent,
      trouble = this.trouble;
    if (!this.model.online)
      return "Offline. You can rename it when you reconnect.";
    if (trouble === "unanswered")
      return "No answer. It may have been renamed anyway.";
    if (tooLong(name)) return "This name is too long.";
    if (!a) return refusals.not_found;
    // While it's being saved, the new name is this one's own.
    if (!this.pending && a.name !== this.opened)
      return `It's now called ${a.name}.`;
    if (trouble) return refusals[trouble];
    if (!name) return `Without a name, it's called ${earlier(a)} again.`;
    return "";
  }

  protected render() {
    const a = this.agent,
      name = cleanName(this.typed);
    return this.sheet(
      "Rename agent",
      html`<h2>Rename agent</h2>
        <form
          class="new-box-form rename-form"
          @submit=${(event: Event) => {
            event.preventDefault();
            void this.save();
          }}
        >
          <input
            aria-label="Name"
            aria-describedby="rename-words"
            autocomplete="off"
            enterkeyhint="done"
            placeholder=${a ? earlier(a) : ""}
            .value=${this.typed}
            ?readonly=${this.pending}
            @input=${(event: Event) =>
              this.type((event.target as HTMLInputElement).value)}
          />
          <p class="muted" id="rename-words" role="status">
            ${this.words(name)}
          </p>
          <button
            class="btn btn-primary box-sheet-act"
            aria-busy=${this.pending}
            ?disabled=${!a || !this.model.online || tooLong(name)}
          >
            ${this.pending ? html`<span class="spinner" aria-hidden="true"></span>` : nothing}Save
          </button>
        </form>`,
    );
  }
}

const tooLong = (name: string) => encodedBytes(name) - 2 > 64;
/** What an agent is called without the name it was given since it started. */
const earlier = (a: Parameters<typeof folderName>[0]) =>
  a.renamed ? a.renamed.was || folderName(a) : a.name;
