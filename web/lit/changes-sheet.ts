import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { boxMachine } from "../shared/box-address.ts";
import { attachmentName } from "../shared/chat.ts";
import type { ChangeSummary, HubMessage } from "../shared/protocol.ts";
import { fileSize } from "./attachments.ts";
import { commentCount, commentsOf, dropComment } from "./comments.ts";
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

  protected override firstUpdated() {
    super.firstUpdated();
    void this.load();
  }

  protected override updated() {
    // Without an answer as the hub went away, it's asked again when it's back.
    if (!this.listed && !this.failed && this.model.online) void this.load();
  }

  private async load() {
    if (this.loading) return;
    this.loading = true;
    const reply = await this.model.chat.request({
      t: "change.list",
      id: this.model.id(),
      box: this.box,
      agent: this.agent,
    });
    this.loading = false;
    if (reply?.t === "change.listed") this.listed = reply;
    else if (reply) this.failed = "The changes couldn't be listed.";
  }

  /** Whose comments on the changes wait for a message. */
  private get owner() {
    return { m: boxMachine(this.box), term: this.agent };
  }
  private waiting(change: string) {
    return commentsOf(this.model, this.owner).filter(
      (c) => c.change?.id === change,
    );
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
    const reply = await this.model.chat.request({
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
      for (const c of this.waiting(change))
        dropComment(this.model, this.owner, c.id);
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
    const n = change.revisions.length,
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

  private list() {
    const listed = this.listed;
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
            ? html`<p class="sheet-none">No changes presented.</p>`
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
                          >Revision ${r.revision} · ${dayOrTime(r.at)} ·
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
        listed?.changes.length
          ? html`<p class="sheet-none change-room">
              ${fileSize(listed.used)} of ${fileSize(listed.limit)} used
            </p>`
          : nothing
      }`;
  }

  protected render() {
    return this.sheet(
      "Changes",
      this.asked ? this.confirm(this.asked) : this.list(),
    );
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-changes-sheet": HubChangesSheet;
  }
}
