import { LitElement, html, nothing } from "lit";
import { customElement, property } from "lit/decorators.js";
import { SignalWatcher } from "@lit-labs/signals";
import { isBoxTarget } from "../shared/box-address.ts";
import { attachmentName } from "../shared/chat.ts";
import type { PresentedChange } from "../shared/protocol.ts";
import { icon } from "./icons.ts";
import type { HubStore } from "./model.ts";

/** The box whose changes the cards and comments of a conversation on `machine` are of. One that
 * isn't a box's is on this computer, as Host's agents are. */
export const changeBox = (machine: string) =>
  isBoxTarget(machine) ? machine.slice("box:".length) : "host";

/** The cards of a change in the conversation on screen. */
const cardsOf = (model: HubStore, change: string) =>
  (model.page?.events ?? []).flatMap((e) =>
    e.kind === "result" && e.presented?.change === change ? [e.presented] : [],
  );

/** Whether a change is known to be deleted: it was deleted here, or a card says so. */
export const isDeleted = (model: HubStore, box: string, change: string) =>
  model.deletedChanges.has(`${box}/${change}`) ||
  cardsOf(model, change).some((p) => p.deleted);

/** The newest revision of a change that the app knows of: `known`, or one whose call is in the
 * conversation on screen. */
export function latestRevision(model: HubStore, change: string, known: number) {
  return cardsOf(model, change).reduce(
    (n, p) => Math.max(n, p.revision),
    known,
  );
}

/** " · from <name>" where another agent than `own` presented a revision. */
export function fromAgent(
  model: HubStore,
  box: string,
  own: string | undefined,
  agent: string | undefined,
) {
  if (!own || !agent || agent === own) return nothing;
  const a = model.agents.find(
    (a) => a.box?.box === box && a.box.agent === agent,
  );
  const name = a?.label || a?.name || "another agent";
  return html`<span class="change-from">
    · from <bdi>${attachmentName(name)}</bdi></span
  >`;
}

/** A change's title as the conversation on screen has it, that revision's if it has that one. */
export function changeTitle(model: HubStore, change: string, revision: number) {
  const shown = cardsOf(model, change).flatMap((p) => (p.deleted ? [] : [p]));
  return (shown.find((p) => p.revision === revision) ?? shown.at(-1))?.title;
}

/** A presented change, below the step that presented it: a press opens that revision. One that
 * a later revision has followed is a line, and so is a deleted one, which has only its ID and
 * doesn't open. */
@customElement("hub-change-card")
export class HubChangeCard extends SignalWatcher(LitElement) {
  @property({ attribute: false }) accessor presented!: PresentedChange;
  @property({ attribute: false }) accessor model!: HubStore;
  protected createRenderRoot() {
    return this;
  }

  protected render() {
    const { presented: p, model: m } = this;
    if (!m.boxSupport?.changes) return nothing;
    const box = changeBox(m.machine ?? "");
    const page = html`<span class="change-icon" aria-hidden="true"
      >${icon("diff")}</span
    >`;
    // A grey line: the name is cut where it's long, never what stands behind it.
    const line = (name: string, what: string) =>
      html`${page}<span class="change-past-words"
          ><bdi>${name}</bdi><span>${` · ${what}`}</span></span
        >`;
    if (p.deleted || isDeleted(m, box, p.change))
      return html`<p class="change-past">
        ${line(`Change ${p.change}`, "Deleted")}
      </p>`;
    const title = attachmentName(p.title);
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
        ${line(title, `Revision ${p.revision}`)}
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
