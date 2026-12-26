import { LitElement, html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { attachmentName } from "../shared/chat.ts";
import type { TranscriptEvent } from "../shared/protocol.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";

type Presented = NonNullable<
  Extract<TranscriptEvent, { kind: "result" }>["presented"]
>;

/** The newest revision of a change that the app knows of: `known`, or one whose call is in the
 * conversation on screen. */
export function latestRevision(model: HubStore, change: string, known: number) {
  return (model.page?.events ?? []).reduce(
    (n, e) =>
      e.kind === "result" && e.presented?.change === change
        ? Math.max(n, e.presented.revision)
        : n,
    known,
  );
}

/** A change's title as the conversation on screen has it, that revision's if it has that one. */
export function changeTitle(model: HubStore, change: string, revision: number) {
  const shown = (model.page?.events ?? []).flatMap((e) =>
    e.kind === "result" && e.presented?.change === change ? [e.presented] : [],
  );
  return (shown.find((p) => p.revision === revision) ?? shown.at(-1))?.title;
}

/** A presented change, below the step that presented it: a press opens that revision. One that
 * a later revision has followed is a line, and so is a deleted one, which doesn't open. */
@customElement("hub-change-card")
export class HubChangeCard extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor presented!: Presented;
  @property({ attribute: false }) accessor model!: HubStore;
  protected createRenderRoot() {
    return this;
  }

  protected render() {
    const { presented: p, model: m } = this;
    // Only a host's agents present changes, also those of a past conversation.
    const box = m.agent?.box?.box ?? "host";
    const title = attachmentName(p.title);
    const page = html`<span class="change-icon" aria-hidden="true"
      >${icon("diff")}</span
    >`;
    // A grey line: the title is cut where it's long, never what stands behind it.
    const line = (what: string) =>
      html`${page}<span class="change-past-words"
          ><bdi>${title}</bdi><span>${` · ${what}`}</span></span
        >`;
    if (p.deleted || m.deletedChanges.has(`${box}/${p.change}`))
      return html`<p class="change-past">${line("Deleted")}</p>`;
    const latest = latestRevision(m, p.change, p.revision);
    const open =
      m.change?.box === box &&
      m.change.change === p.change &&
      m.change.revision === p.revision;
    const press = () =>
      m.openChange({
        box,
        change: p.change,
        revision: p.revision,
        title: p.title,
        latest,
      });
    const count = `${p.files} file${p.files === 1 ? "" : "s"}`;
    if (latest > p.revision)
      return html`<button
        type="button"
        class="change-past"
        aria-current=${open ? "true" : "false"}
        @click=${press}
      >
        ${line(`Revision ${p.revision}`)}
      </button>`;
    return html`<button
      type="button"
      class="change-card"
      aria-current=${open ? "true" : "false"}
      @click=${press}
    >
      ${page}<span class="change-card-words"
        ><bdi class="change-card-title">${title}</bdi
        ><span class="change-card-meta"
          >${p.revision > 1 ? `Revision ${p.revision} · ` : ""}${count}${
            p.added || p.removed
              ? html` · <span class="add">+${p.added}</span>
                  <span class="del">−${p.removed}</span>`
              : nothing
          }</span
        ></span
      ><span class="chev" aria-hidden="true"></span>
    </button>`;
  }
}
declare global {
  interface HTMLElementTagNameMap {
    "hub-change-card": HubChangeCard;
  }
}
