/** Choosing the model and effort of a running agent (api.md §2.9, "Models"). The models and the
 * levels, and their words, are the harness's. */
import { html, nothing } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import type { Agent, ModelChoice } from "../shared/protocol.ts";
import { uuid4 } from "../shared/uuid.ts";
import { atDesk } from "./enter.ts";
import type { HubStore } from "./model.ts";
import { SheetElement } from "./sheet.ts";

/** The button in the message field's row that names what runs, and opens the picker. */
export function modelButton(a: Agent, open: () => void) {
  return html`<button
    type="button"
    class="btn btn-quiet model-button"
    data-testid="model-button"
    aria-haspopup="dialog"
    aria-label=${a.effort ? `Model ${a.model}, effort ${a.effort}. Change` : `Model ${a.model}. Change`}
    @click=${open}
  >
    <span class="model-name">${a.model}</span
    >${a.effort ? html`<span class="model-effort">&nbsp;· ${a.effort}</span>` : nothing}
  </button>`;
}

type Change = { model?: string; effort?: string };
const unanswered = "No answer. It may have changed anyway.";

@customElement("hub-model-picker")
export class HubModelPicker extends SheetElement {
  @property({ attribute: false }) accessor model!: HubStore;
  @property() accessor m = "";
  @property() accessor term = "";
  @state() private accessor choices: ModelChoice[] | undefined;
  /** The entry that's marked, and the effort in use. */
  @state() private accessor value: string | undefined;
  @state() private accessor effort: string | undefined;
  /** The list couldn't be had. */
  @state() private accessor failed = false;
  /** The change that was asked for and isn't answered. */
  @state() private accessor pending: Change | undefined;
  @state() private accessor trouble:
    { text: string; again?: Change } | undefined;
  /** The request for the list that is under way. */
  private loading: object | undefined;
  /** Another was wanted meanwhile. */
  private stale = false;
  private away = false;
  /** What the record said when the list was asked for. */
  private seen: string | undefined;

  private get agent() {
    return this.model.agents.find(
      (a) => a.m === this.m && a.term === this.term,
    );
  }
  disconnectedCallback() {
    // At a desk the cursor goes back to what was being typed, however the picker was opened.
    if (atDesk())
      this.from =
        document.querySelector("[data-testid=composer-input]") ?? this.from;
    super.disconnectedCallback();
    // Not while the app is drawing, which may be what takes this away.
    queueMicrotask(() => {
      if (!this.isConnected) this.model.picking.set(undefined);
    });
  }
  protected willUpdate() {
    const a = this.agent;
    if (!this.model.online) {
      this.away = true;
      // What was asked over the lost connection isn't waited for.
      this.loading = undefined;
      return;
    }
    const says = `${a?.model}\n${a?.effort}`;
    // Changed from elsewhere, or found out after no answer: ask what holds.
    const changed = this.seen !== undefined && this.seen !== says;
    if (this.away || this.seen === undefined || (changed && !this.pending)) {
      this.away = false;
      this.seen = says;
      if (changed) this.trouble = undefined;
      void this.load();
    }
  }
  private async load() {
    const box = this.agent?.box;
    if (!box) return;
    if (this.loading) {
      // The answer on its way may be of before what this one is wanted for.
      this.stale = true;
      return;
    }
    const asked = (this.loading = {});
    this.stale = false;
    this.failed = false;
    const reply = await this.model.askRequest({
      t: "agent.models",
      id: this.model.id(),
      box,
    });
    if (this.loading !== asked) return;
    this.loading = undefined;
    if (reply?.t === "ok" && reply.models) {
      this.choices = reply.models;
      this.value = reply.value;
      this.effort = reply.effort;
    } else if (!this.choices) this.failed = true;
    if (this.stale) void this.load();
  }
  private async configure(change: Change) {
    const a = this.agent;
    if (!a?.box || !a.driver?.run || this.pending) return;
    this.pending = change;
    this.trouble = undefined;
    const reply = await this.model.askRequest({
      t: "agent.configure",
      id: this.model.id(),
      key: uuid4(),
      box: a.box,
      run: a.driver.run,
      ...change,
    });
    this.pending = undefined;
    if (reply?.t === "ok") {
      this.value = reply.value;
      this.effort = reply.effort;
    } else if (
      reply?.t !== "err" ||
      reply.code === "outcome_unknown" ||
      reply.code === "internal"
    )
      this.trouble = { text: unanswered, again: change };
    // Only a refusal of the harness's own comes with its words.
    else if (reply.code === "harness_refused")
      this.trouble = { text: reply.msg };
    else {
      this.trouble = { text: "Couldn't change it.", again: change };
      // The list may no longer be what the harness offers.
      if (reply.code === "not_supported") void this.load();
    }
  }
  private row(
    pressed: boolean,
    waiting: boolean,
    change: Change,
    kind: string,
    content: unknown,
  ) {
    return html`<button
      type="button"
      class=${kind}
      aria-pressed=${pressed}
      aria-busy=${waiting}
      ?disabled=${!this.model.online || !!this.pending}
      @click=${() => {
        if (!pressed) void this.configure(change);
      }}
    >
      ${content}${waiting ? html`<span class="spinner" aria-hidden="true"></span>` : nothing}
    </button>`;
  }
  private list(choices: ModelChoice[]) {
    const marked = choices.find((choice) => choice.value === this.value);
    return html`<div class="model-list" role="group" aria-label="Model">
        ${choices.map((choice) =>
          this.row(
            choice === marked,
            this.pending?.model === choice.value,
            { model: choice.value },
            "model-row",
            html`<span class="model-words"
              ><b>${choice.name}</b>${
                choice.description
                  ? html`<small>${choice.description}</small>`
                  : nothing
              }</span
            >`,
          ),
        )}
      </div>
      ${
        marked?.efforts?.length
          ? html`<h3 id="effort-label">Effort</h3>
              <div
                class="effort-list"
                role="group"
                aria-labelledby="effort-label"
              >
                ${marked.efforts.map((level) =>
                  this.row(
                    level === this.effort,
                    this.pending?.effort === level,
                    { effort: level },
                    "effort-choice",
                    level,
                  ),
                )}
              </div>`
          : nothing
      }`;
  }
  render() {
    const a = this.agent,
      online = this.model.online;
    const again = this.trouble?.again;
    return this.sheet(
      "Model",
      html`<h2 class="model-title">Model</h2>
        <div class="model-picker">
          ${
            online
              ? nothing
              : html`<p role="status">
                  Offline. You can change this when you reconnect.
                </p>`
          }
          ${
            this.choices
              ? this.list(this.choices)
              : this.failed
                ? html`<p role="alert">Couldn't load the models.</p>
                    <button
                      type="button"
                      class="btn"
                      ?disabled=${!online}
                      @click=${() => void this.load()}
                    >
                      Retry
                    </button>`
                : online
                  ? html`<span
                      class="spinner"
                      role="status"
                      aria-label="Loading models"
                    ></span>`
                  : nothing
          }
          ${
            this.trouble
              ? html`<p class="model-trouble" role="alert">
                    ${this.trouble.text}
                  </p>
                  ${
                    again
                      ? html`<button
                          type="button"
                          class="btn"
                          ?disabled=${!online}
                          @click=${() => void this.configure(again)}
                        >
                          Retry
                        </button>`
                      : nothing
                  }`
              : nothing
          }
          ${
            a?.turn
              ? html`<p class="model-note">
                  The agent is working. A new model starts with its next step, a
                  new effort after this turn.
                </p>`
              : nothing
          }
        </div>`,
    );
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "hub-model-picker": HubModelPicker;
  }
}
