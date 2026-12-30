import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { attachmentName } from "../shared/files.ts";
import type { ChangeSummary, HubMessage } from "../shared/protocol.ts";
import { fileSize } from "./attachments.ts";
import { fromAgent } from "./change-card.ts";
import { commentCount, dropComment, waitingOn } from "./comments.ts";
import type { HubStore } from "./model.ts";
import { dayOrTime } from "./presentation.ts";
import { SheetElement } from "./sheet.ts";

type Listed = Extract<HubMessage, { t: "change.listed" }>;

/** The changes an agent presented, from its conversation's ⋯: the newest first, each to open or
 * to delete. */
@customElement("hub-changes-sheet")
export class HubChangesSheet extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor box = "";
  @property() accessor agent = "";
  @state() private accessor listed: Listed | undefined;
  @state() private accessor failed = "";
  /** The change that "Delete change" would delete. */
  @state() private accessor asked: ChangeSummary | undefined;
  @state() private accessor deleting = false;
  private loading = false;
  /** The deletions told of by others that the list was asked for after. */
  private told: ReadonlySet<string> | undefined;

  // Each welcome brings a fresh offer. The previous hub may even have
  // counted storage differently. Its rows and delete prompts go with it.
  private offer: HubStore["boxSupport"];
  protected override willUpdate() {
    const offer = this.model.boxSupport;
    if (this.offer === offer) return;
    this.offer = offer;
    this.listed = this.asked = undefined;
    this.failed = "";
  }

  protected override updated() {
    // Another connection deleted one: the list, and the room it takes, as they are now.
    if (this.listed && this.told !== this.model.goneElsewhere) void this.load();
    // Without an answer as the hub went away, it's asked again when it's back.
    if (!this.listed && !this.failed && this.model.online) void this.load();
  }

  private async load() {
    if (this.loading || !this.model.online) return;
    const offer = this.offer;
    if (!(this.box === "host" ? offer?.changes : offer?.boxChanges)) {
      this.close();
      return;
    }
    this.loading = true;
    this.told = this.model.goneElsewhere;
    const reply = await this.model.askRequest({
      t: "change.list",
      id: this.model.id(),
      box: this.box,
      agent: this.agent,
    });
    this.loading = false;
    if (offer !== this.model.boxSupport) {
      this.requestUpdate();
      return;
    }
    if (reply?.t === "change.listed") this.listed = reply;
    else if (reply) this.failed = "The changes couldn't be listed.";
  }

  private waiting(change: string) {
    return waitingOn(this.model, this.box, change);
  }

  private show(change: ChangeSummary) {
    const [latest] = change.revisions;
    this.close();
    this.model.openChange({
      box: this.box,
      change: change.change,
      revision: latest!.revision,
      title: latest!.title,
    });
  }

  private async deleteChange({ change }: ChangeSummary) {
    this.deleting = true;
    this.failed = "";
    const reply = await this.model.askRequest({
      t: "change.delete",
      id: this.model.id(),
      box: this.box,
      change,
    });
    this.deleting = false;
    // Gone already is as good.
    if (
      reply?.t === "ok" ||
      (reply?.t === "err" && reply.code === "not_found")
    ) {
      this.asked = undefined;
      // Those not sent go with it. Before it closes: its open field would keep its own.
      for (const { owner, id } of this.waiting(change))
        dropComment(this.model, owner, id);
      this.model.deletedChanges = new Set(this.model.deletedChanges).add(
        `${this.box}/${change}`,
      );
      const open = this.model.change;
      if (open?.box === this.box && open.change === change)
        this.model.closeOver();
      await this.load();
    } else this.failed = "The change couldn't be deleted.";
  }

  private confirm(change: ChangeSummary) {
    // All of them, also where the list had room for the newer ones only.
    const n = change.revisions[0]!.revision,
      unsent = this.waiting(change.change).length;
    return html`<h2>Delete this change?</h2>
      <p class="change-asked">
        <bdi>${attachmentName(change.revisions[0]!.title)}</bdi>
      </p>
      <p>
        ${
          n > 1
            ? `Deletes ${n === 2 ? "both" : `all ${n}`} revisions from noclip. Files on the computer stay as they are, and comments you sent stay in the conversation.`
            : "Deletes it from noclip. Files on the computer stay as they are, and comments you sent stay in the conversation."
        }
      </p>
      ${
        unsent
          ? html`<p>
              ${commentCount(unsent)} you haven't sent
              ${unsent > 1 ? "are" : "is"} deleted too.
            </p>`
          : nothing
      }
      ${this.failed ? html`<p role="alert">${this.failed}</p>` : nothing}
      ${this.model.online ? nothing : html`<p>Needs a live connection</p>`}
      <div class="sheet-acts">
        <button
          type="button"
          class="btn"
          @click=${() => {
            this.asked = undefined;
            this.failed = "";
          }}
        >
          Cancel
        </button>
        <button
          type="button"
          class="btn delete-change"
          data-once
          ?disabled=${!this.model.online || this.deleting}
          @click=${() => void this.deleteChange(change)}
        >
          Delete change
        </button>
      </div>`;
  }

  /** Whether another connection has deleted it, whatever the list says. */
  private gone(change: string) {
    return this.model.goneElsewhere.has(`${this.box}/${change}`);
  }

  private list() {
    const listed = this.listed && {
      ...this.listed,
      changes: this.listed.changes.filter((c) => !this.gone(c.change)),
    };
    return html`<h2>Changes</h2>
      ${
        !listed
          ? this.failed
            ? html`<p role="alert">${this.failed}</p>`
            : this.model.online
              ? html`<p>
                  <span
                    class="spinner"
                    role="status"
                    aria-label="Loading changes"
                  ></span>
                </p>`
              : html`<p role="status">noclip isn't connected.</p>`
          : !listed.changes.length
            ? html`<p class="sheet-none">
                No changes presented. Ask the agent to present its changes, and
                they show here.
              </p>`
            : html`<ul class="change-rows">
                  ${listed.changes.map((change) => {
                    const [latest] = change.revisions;
                    const r = latest!;
                    const unsent = this.waiting(change.change).length;
                    return html`<li>
                      <button
                        type="button"
                        class="change-row"
                        @click=${() => this.show(change)}
                      >
                        <span class="change-title"
                          ><bdi>${attachmentName(r.title)}</bdi></span
                        >
                        <span class="change-meta"
                          >${`Revision ${r.revision}`}${fromAgent(this.model, this.box, this.agent, r.agent)}${` · ${dayOrTime(r.at)} ·`}
                          ${fileSize(change.bytes)}${unsent ? ` · ${commentCount(unsent)} not sent` : ""}</span
                        >
                      </button>
                      <button
                        type="button"
                        class="btn btn-quiet"
                        aria-label=${`Delete ${attachmentName(r.title)}…`}
                        @click=${() => {
                          this.asked = change;
                          this.failed = "";
                        }}
                      >
                        Delete…
                      </button>
                    </li>`;
                  })}
                </ul>
                ${
                  listed.more
                    ? html`<p class="sheet-none">
                        ${listed.more} older not listed.
                      </p>`
                    : nothing
                }`
      }
      ${
        listed?.used
          ? html`<p class="sheet-none change-room">
              ${this.place()}: ${fileSize(listed.used)} of
              ${fileSize(listed.limit)} used
            </p>`
          : nothing
      }`;
  }

  /** Older hubs gave a total for all changes together. */
  private place() {
    if (!this.model.boxSupport?.boxChanges) return "Changes";
    if (this.box === "host") return "Changes from Host";
    const box = this.model.boxes.find((b) => b.box === this.box);
    return box ? `Changes from box ${box.label}` : "Changes";
  }

  protected render() {
    return this.sheet(
      "Changes",
      this.asked && !this.gone(this.asked.change)
        ? this.confirm(this.asked)
        : this.list(),
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-changes-sheet": HubChangesSheet;
  }
}
